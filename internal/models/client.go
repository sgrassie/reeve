package models

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

const (
	maxContextFileBytes  = 32 * 1024
	maxContextTotalBytes = 128 * 1024
	maxContextFiles      = 16
	maxModelErrorBytes   = 2048
)

type Client struct {
	cfg   *config.Config
	quota *quota.Engine
	http  *http.Client

	mu     sync.RWMutex
	probes map[string]ProbeState
}

// ProbeState is the outcome of the most recent llama-server probe of a model.
type ProbeState struct {
	Reachable   bool
	NCtx        int
	ActiveSlots int
	TotalSlots  int
	At          time.Time
}

// ProbeState returns the last probe result for alias, if one has run.
func (c *Client) ProbeState(alias string) (ProbeState, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st, ok := c.probes[alias]
	return st, ok
}

// ContextTokens is the model's context window: the configured value, else
// the n_ctx seen by the last probe, else 0 when unknown.
func (c *Client) ContextTokens(alias string) int {
	if n := c.cfg.Models[alias].ContextTokens; n > 0 {
		return n
	}
	st, _ := c.ProbeState(alias)
	return st.NCtx
}

// Healthy reports whether a llama-server model answers /health within one
// second. Other kinds have no such endpoint and are assumed healthy.
func (c *Client) Healthy(ctx context.Context, alias string) bool {
	mc, ok := c.cfg.Models[alias]
	if !ok {
		return false
	}
	if mc.Kind != config.ModelKindLlamaServer {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err := fetchJSON(ctx, c.http, llamaRootURL(mc)+"/health")
	return err == nil
}

func llamaRootURL(mc config.ModelConfig) string {
	return strings.TrimSuffix(strings.TrimRight(mc.BaseURL, "/"), "/v1")
}

func NewClient(cfg *config.Config, qe *quota.Engine) *Client {
	return &Client{
		cfg:   cfg,
		quota: qe,
		// No client-wide timeout: each call is bounded by its model's
		// timeout_sec, which may be minutes for a local reasoning model.
		http: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		probes: make(map[string]ProbeState),
	}
}

func (c *Client) WithHTTPClient(hc *http.Client) *Client {
	if hc != nil {
		c.http = hc
	}
	return c
}

type CompleteRequest struct {
	ModelAlias    string
	System        string
	Prompt        string
	ContextFiles  []string
	WorkspacePath string
	MaxTokens     int
	JSONMode      bool
	ProjectID     string
	RunID         string
}

type CompleteResponse struct {
	RunID        string `json:"run_id,omitempty"`
	ModelAlias   string `json:"model_alias"`
	Model        string `json:"model"`
	Content      string `json:"content"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	DurationMS   int64  `json:"duration_ms"`
	// TruncatedFiles were cut to fit the model's context; OmittedFiles did
	// not fit at all.
	TruncatedFiles []string `json:"truncated_files,omitempty"`
	OmittedFiles   []string `json:"omitted_files,omitempty"`
}

type ModelInfo struct {
	Alias   string `json:"alias"`
	Model   string `json:"model"`
	BaseURL string `json:"base_url"`
	Pool    string `json:"pool"`
	Kind    string `json:"kind"`
	// ContextTokens is 0 when the context window is unknown.
	ContextTokens int `json:"context_tokens"`
	// Free marks a model on a local-plan pool: its tokens cost nothing.
	Free        bool   `json:"free"`
	MaxParallel int    `json:"max_parallel"`
	WorkerAgent string `json:"worker_agent,omitempty"`
	WorkerModel string `json:"worker_model,omitempty"`
	// Reachable is set once a probe has run.
	Reachable *bool `json:"reachable,omitempty"`
}

func (c *Client) ListModels() []ModelInfo {
	out := make([]ModelInfo, 0, len(c.cfg.Models))
	for alias, mc := range c.cfg.Models {
		info := ModelInfo{
			Alias:         alias,
			Model:         mc.Model,
			BaseURL:       mc.BaseURL,
			Pool:          mc.Pool,
			Kind:          mc.Kind,
			ContextTokens: c.ContextTokens(alias),
			Free:          c.cfg.Pools[mc.Pool].PlanType == config.PlanLocal,
			MaxParallel:   mc.Parallel(),
			WorkerAgent:   mc.WorkerAgent,
			WorkerModel:   mc.WorkerModel,
		}
		if st, ok := c.ProbeState(alias); ok {
			info.Reachable = &st.Reachable
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b ModelInfo) int { return strings.Compare(a.Alias, b.Alias) })
	return out
}

func (c *Client) Complete(ctx context.Context, req CompleteRequest) (*CompleteResponse, error) {
	mc, ok := c.cfg.Models[req.ModelAlias]
	if !ok {
		return nil, fmt.Errorf("unknown model alias %q", req.ModelAlias)
	}
	userContent := req.Prompt
	var truncated, omitted []string
	if len(req.ContextFiles) > 0 {
		if req.WorkspacePath == "" {
			return nil, fmt.Errorf("workspace path is required for context files")
		}
		// Leave 40% of the window for the prompt, reasoning and the answer,
		// at a conservative 3 bytes per token.
		budget := c.ContextTokens(req.ModelAlias) * 3 * 60 / 100
		var attached string
		var err error
		attached, truncated, omitted, err = readContextFiles(req.WorkspacePath, req.ContextFiles, budget)
		if err != nil {
			return nil, err
		}
		if len(omitted) == len(req.ContextFiles) {
			// Nothing could be attached: answering the bare prompt would
			// spend model time on a reply about files the model never saw.
			return nil, fmt.Errorf("no context file could be sent to model %q: not text: %s", req.ModelAlias, strings.Join(omitted, ", "))
		}
		if attached != "" {
			userContent = attached + "\n\n" + req.Prompt
		}
	}

	messages := make([]map[string]string, 0, 2)
	if strings.TrimSpace(req.System) != "" {
		messages = append(messages, map[string]string{"role": "system", "content": req.System})
	}
	messages = append(messages, map[string]string{"role": "user", "content": userContent})

	body := map[string]any{
		"model":    mc.Model,
		"messages": messages,
		"stream":   false,
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if req.JSONMode {
		body["response_format"] = map[string]string{"type": "json_object"}
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal chat request: %w", err)
	}

	endpoint := strings.TrimRight(mc.BaseURL, "/") + "/chat/completions"
	timeout := time.Duration(mc.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if mc.APIKeyEnv != "" {
		if key := os.Getenv(mc.APIKeyEnv); key != "" {
			httpReq.Header.Set("Authorization", "Bearer "+key)
		}
	}

	start := time.Now()
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("model %q request failed: %w", req.ModelAlias, err)
	}
	defer resp.Body.Close()
	durMS := time.Since(start).Milliseconds()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read model response: %w", err)
	}
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > maxModelErrorBytes {
			msg = msg[:maxModelErrorBytes] + "... [truncated]"
		}
		return nil, fmt.Errorf("model %q returned HTTP %d: %s", req.ModelAlias, resp.StatusCode, msg)
	}

	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode model response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("model %q returned no choices", req.ModelAlias)
	}

	modelName := parsed.Model
	if modelName == "" {
		modelName = mc.Model
	}
	if c.quota != nil && mc.Pool != "" {
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := c.quota.RecordUsage(qctx, store.UsageEvent{
			PoolID:       mc.Pool,
			AgentID:      "model:" + req.ModelAlias,
			Model:        modelName,
			ProjectID:    req.ProjectID,
			RunID:        req.RunID,
			InputTokens:  parsed.Usage.PromptTokens,
			OutputTokens: parsed.Usage.CompletionTokens,
			DurationMS:   durMS,
		})
		qcancel()
		if err != nil {
			slog.Warn("record model usage", "model", req.ModelAlias, "pool", mc.Pool, "err", err)
		}
	}

	return &CompleteResponse{
		RunID:        req.RunID,
		ModelAlias:   req.ModelAlias,
		Model:        modelName,
		Content:      parsed.Choices[0].Message.Content,
		InputTokens:  parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
		DurationMS:   durMS,

		TruncatedFiles: truncated,
		OmittedFiles:   omitted,
	}, nil
}

// ProbeLlamaServer polls llama-server's /props and /slots endpoints and records a local_probe snapshot.
func (c *Client) ProbeLlamaServer(ctx context.Context, modelAlias string) (map[string]any, error) {
	mc, ok := c.cfg.Models[modelAlias]
	if !ok {
		return nil, fmt.Errorf("unknown model alias %q", modelAlias)
	}
	rootURL := llamaRootURL(mc)
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	meta := map[string]any{"base_url": rootURL}
	var utilPct *float64
	state := ProbeState{At: time.Now().UTC()}

	slotsRaw, slotsErr := fetchJSON(probeCtx, c.http, rootURL+"/slots")
	if slotsErr == nil {
		var slots []struct {
			ID        int  `json:"id"`
			IsProcess bool `json:"is_processing"`
			NCtx      int  `json:"n_ctx"`
		}
		if json.Unmarshal(slotsRaw, &slots) == nil && len(slots) > 0 {
			active := 0
			nCtx := 0
			for _, sl := range slots {
				if sl.IsProcess {
					active++
				}
				if sl.NCtx > nCtx {
					nCtx = sl.NCtx
				}
			}
			pct := float64(active) / float64(len(slots)) * 100.0
			utilPct = &pct
			meta["active_slots"] = active
			meta["total_slots"] = len(slots)
			meta["n_ctx"] = nCtx
			state.ActiveSlots, state.TotalSlots, state.NCtx = active, len(slots), nCtx
		}
	}

	propsRaw, propsErr := fetchJSON(probeCtx, c.http, rootURL+"/props")
	state.Reachable = slotsErr == nil || propsErr == nil
	c.mu.Lock()
	c.probes[modelAlias] = state
	c.mu.Unlock()
	if !state.Reachable {
		return meta, fmt.Errorf("llama-server for model %q unreachable: slots=%w; props=%w", modelAlias, slotsErr, propsErr)
	}
	if propsErr == nil {
		var props map[string]any
		if json.Unmarshal(propsRaw, &props) == nil {
			if modelPath, ok := props["model_path"]; ok {
				meta["model_path"] = modelPath
			}
			if totalSlots, ok := props["total_slots"]; ok {
				meta["total_slots"] = totalSlots
			}
		}
	}

	rawMeta, _ := json.Marshal(meta)
	if c.quota != nil && mc.Pool != "" {
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := c.quota.RecordSnapshot(qctx, store.QuotaSnapshot{
			PoolID:         mc.Pool,
			WindowKind:     "local",
			UtilizationPct: utilPct,
			Source:         quota.SourceLocalProbe,
			RawMetaJSON:    string(rawMeta),
			ObservedAt:     time.Now().UTC(),
		})
		qcancel()
		if err != nil {
			slog.Warn("record llama-server probe snapshot", "model", modelAlias, "pool", mc.Pool, "err", err)
		}
	}
	return meta, nil
}

func fetchJSON(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// readContextFiles renders the named workspace files for a prompt. With a
// positive budgetBytes the files share that many bytes, in order: the file
// that crosses the budget is cut and later ones are omitted. With no budget
// (context size unknown) each file is cut at maxContextFileBytes.
func readContextFiles(workspacePath string, relPaths []string, budgetBytes int) (text string, truncated, omitted []string, err error) {
	root, err := os.OpenRoot(workspacePath)
	if err != nil {
		return "", nil, nil, fmt.Errorf("open context workspace: %w", err)
	}
	defer root.Close()
	const runConfigPath = ".agents/mcp_config.json"

	seen := make(map[string]struct{}, len(relPaths))
	totalBytes := 0
	var b strings.Builder
	remaining := budgetBytes
	for _, rel := range relPaths {
		cleaned := filepath.Clean(rel)
		if !filepath.IsLocal(cleaned) {
			return "", nil, nil, fmt.Errorf("context file %q escapes workspace", rel)
		}
		if strings.EqualFold(filepath.ToSlash(cleaned), runConfigPath) {
			return "", nil, nil, fmt.Errorf("context file %q contains MCP credentials", rel)
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		if len(seen) > maxContextFiles {
			return "", nil, nil, fmt.Errorf("too many context files (max %d)", maxContextFiles)
		}
		limit := remaining
		if budgetBytes <= 0 {
			// Context size unknown: cap each file, and all of them together.
			if totalBytes >= maxContextTotalBytes {
				return "", nil, nil, fmt.Errorf("context files exceed total %d byte budget", maxContextTotalBytes)
			}
			limit = min(maxContextFileBytes, maxContextTotalBytes-totalBytes)
		}
		// Read even when nothing fits, so a bad path is still reported.
		data, err := readContextFile(root, cleaned, runConfigPath, max(limit, 0))
		if err != nil {
			return "", nil, nil, fmt.Errorf("read context file %q: %w", rel, err)
		}
		if (budgetBytes > 0 && remaining <= 0) || !isText(data) {
			// Binary content is no use to the model, and every invalid byte
			// triples in size once JSON-encoded, which would break the budget.
			omitted = append(omitted, cleaned)
			continue
		}
		if len(data) > limit {
			data = append(data[:limit], []byte("\n... [truncated]")...)
			truncated = append(truncated, cleaned)
		}
		remaining -= min(len(data), limit)
		totalBytes += min(len(data), limit)
		fmt.Fprintf(&b, "### File: %s\n```\n%s\n```\n\n", cleaned, string(data))
	}
	return b.String(), truncated, omitted, nil
}

// isText reports whether data looks like UTF-8 text. Up to three trailing
// bytes are ignored, because a read limit may cut a multi-byte character.
func isText(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	for cut := 0; cut <= min(3, len(data)); cut++ {
		if utf8.Valid(data[:len(data)-cut]) {
			return true
		}
	}
	return false
}

// readContextFile returns at most limit+1 bytes, so the caller can tell a
// file that fits from one that was cut.
func readContextFile(root *os.Root, path, runConfigPath string, limit int) ([]byte, error) {
	// Opening a named pipe must not block a model request.
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	if runConfig, err := root.Stat(runConfigPath); err == nil && os.SameFile(info, runConfig) {
		return nil, fmt.Errorf("file contains MCP credentials")
	}
	return io.ReadAll(io.LimitReader(file, int64(limit)+1))
}
