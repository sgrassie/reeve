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
	"syscall"
	"time"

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
}

func NewClient(cfg *config.Config, qe *quota.Engine) *Client {
	return &Client{
		cfg:   cfg,
		quota: qe,
		http: &http.Client{
			// Rely on per-request context deadlines so timeout_sec > 180 is honoured.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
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
}

type ModelInfo struct {
	Alias   string `json:"alias"`
	Model   string `json:"model"`
	BaseURL string `json:"base_url"`
	Pool    string `json:"pool"`
	Kind    string `json:"kind"`
}

func (c *Client) ListModels() []ModelInfo {
	out := make([]ModelInfo, 0, len(c.cfg.Models))
	for alias, mc := range c.cfg.Models {
		out = append(out, ModelInfo{
			Alias:   alias,
			Model:   mc.Model,
			BaseURL: mc.BaseURL,
			Pool:    mc.Pool,
			Kind:    mc.Kind,
		})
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
	if len(req.ContextFiles) > 0 {
		if req.WorkspacePath == "" {
			return nil, fmt.Errorf("workspace path is required for context files")
		}
		attached, err := readContextFiles(req.WorkspacePath, req.ContextFiles)
		if err != nil {
			return nil, err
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
	}, nil
}

// ProbeLlamaServer polls llama-server's /props and /slots endpoints and records a local_probe snapshot.
func (c *Client) ProbeLlamaServer(ctx context.Context, modelAlias string) (map[string]any, error) {
	mc, ok := c.cfg.Models[modelAlias]
	if !ok {
		return nil, fmt.Errorf("unknown model alias %q", modelAlias)
	}
	rootURL := strings.TrimSuffix(strings.TrimRight(mc.BaseURL, "/"), "/v1")
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	meta := map[string]any{"base_url": rootURL}
	var utilPct *float64
	var slotsErr, propsErr error
	anyOK := false

	if slotsRaw, err := fetchJSON(probeCtx, c.http, rootURL+"/slots"); err == nil {
		anyOK = true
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
		}
	} else {
		slotsErr = err
	}

	if propsRaw, err := fetchJSON(probeCtx, c.http, rootURL+"/props"); err == nil {
		anyOK = true
		var props map[string]any
		if json.Unmarshal(propsRaw, &props) == nil {
			if modelPath, ok := props["model_path"]; ok {
				meta["model_path"] = modelPath
			}
			if totalSlots, ok := props["total_slots"]; ok {
				meta["total_slots"] = totalSlots
			}
		}
	} else {
		propsErr = err
	}

	if !anyOK {
		return nil, fmt.Errorf("probe llama-server %q: slots=%v; props=%v", modelAlias, slotsErr, propsErr)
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

func readContextFiles(workspacePath string, relPaths []string) (string, error) {
	root, err := os.OpenRoot(workspacePath)
	if err != nil {
		return "", fmt.Errorf("open context workspace: %w", err)
	}
	defer root.Close()
	const runConfigPath = ".agents/mcp_config.json"

	seen := make(map[string]struct{}, len(relPaths))
	totalBytes := 0
	count := 0
	var b strings.Builder
	for _, rel := range relPaths {
		cleaned := filepath.Clean(rel)
		if !filepath.IsLocal(cleaned) {
			return "", fmt.Errorf("context file %q escapes workspace", rel)
		}
		if strings.EqualFold(filepath.ToSlash(cleaned), runConfigPath) {
			return "", fmt.Errorf("context file %q contains MCP credentials", rel)
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		count++
		if count > maxContextFiles {
			return "", fmt.Errorf("too many context files (max %d)", maxContextFiles)
		}
		remaining := maxContextTotalBytes - totalBytes
		if remaining <= 0 {
			return "", fmt.Errorf("context files exceed total %d byte budget", maxContextTotalBytes)
		}
		data, err := readContextFile(root, cleaned, runConfigPath)
		if err != nil {
			return "", fmt.Errorf("read context file %q: %w", rel, err)
		}
		if len(data) > maxContextFileBytes {
			data = append(data[:maxContextFileBytes], []byte("\n... [truncated]")...)
		}
		if len(data) > remaining {
			data = append(data[:remaining], []byte("\n... [truncated]")...)
		}
		totalBytes += len(data)
		fmt.Fprintf(&b, "### File: %s\n```\n%s\n```\n\n", cleaned, string(data))
	}
	return b.String(), nil
}

func readContextFile(root *os.Root, path, runConfigPath string) ([]byte, error) {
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
	return io.ReadAll(io.LimitReader(file, maxContextFileBytes+1))
}
