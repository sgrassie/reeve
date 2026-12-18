package quota

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

type ProbeResult struct {
	PoolID   string         `json:"pool_id"`
	Provider string         `json:"provider"`
	Updated  bool           `json:"updated"`
	Meta     map[string]any `json:"meta,omitempty"`
	Error    string         `json:"error,omitempty"`
}

type LocalModelProber interface {
	ProbeLlamaServer(ctx context.Context, modelAlias string) (map[string]any, error)
}

type Prober struct {
	cfg         *config.Config
	engine      *Engine
	modelProber LocalModelProber
	codexDir    string
	claudeDir   string
	agyRunner   func(ctx context.Context, binary string) ([]byte, error)
	nowFunc     func() time.Time
}

func NewProber(cfg *config.Config, engine *Engine, modelProber LocalModelProber) *Prober {
	home, _ := os.UserHomeDir()
	return &Prober{
		cfg:         cfg,
		engine:      engine,
		modelProber: modelProber,
		codexDir:    filepath.Join(home, ".codex", "sessions"),
		claudeDir:   filepath.Join(home, ".claude", "projects"),
		agyRunner:   runAgyUsageJSON,
		nowFunc:     func() time.Time { return time.Now().UTC() },
	}
}

// WithAgyRunner overrides how `agy usage --json` is executed (for deterministic unit tests).
func (p *Prober) WithAgyRunner(fn func(ctx context.Context, binary string) ([]byte, error)) *Prober {
	p.agyRunner = fn
	return p
}

// WithDirs overrides the local CLI session log directories (primarily for deterministic tests).
func (p *Prober) WithDirs(codexDir, claudeDir string) *Prober {
	if codexDir != "" {
		p.codexDir = codexDir
	}
	if claudeDir != "" {
		p.claudeDir = claudeDir
	}
	return p
}

// ProbeAll runs all applicable local CLI session log probes and llama-server probes.
func (p *Prober) ProbeAll(ctx context.Context) []ProbeResult {
	var results []ProbeResult

	for poolID, pc := range p.cfg.Pools {
		switch {
		case pc.Provider == "openai" && pc.PlanType == config.PlanSub5h7d:
			res := p.probeCodexPool(ctx, poolID)
			results = append(results, res)
		case pc.Provider == "anthropic" && pc.PlanType == config.PlanSub5h7d:
			res := p.probeClaudePool(ctx, poolID)
			results = append(results, res)
		case pc.Provider == "google" && pc.PlanType == config.PlanSub5h7d:
			res := p.probeAgyPool(ctx, poolID)
			results = append(results, res)
		}
	}

	if p.modelProber != nil {
		for alias, mc := range p.cfg.Models {
			if mc.Kind != config.ModelKindLlamaServer {
				continue
			}
			meta, err := p.modelProber.ProbeLlamaServer(ctx, alias)
			pr := ProbeResult{
				PoolID:   mc.Pool,
				Provider: "llama.cpp:" + alias,
				Meta:     meta,
			}
			if err != nil {
				pr.Error = err.Error()
			} else {
				pr.Updated = true
			}
			results = append(results, pr)
		}
	}

	return results
}

type codexRateBucket struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes int      `json:"window_minutes"`
	ResetsAt      int64    `json:"resets_at"`
}

type codexRateLimits struct {
	LimitID   string           `json:"limit_id"`
	PlanType  string           `json:"plan_type"`
	Primary   *codexRateBucket `json:"primary"`
	Secondary *codexRateBucket `json:"secondary"`
}

// probeCodexPool inspects the most recent Codex session JSONL logs for authoritative
// primary (5h) and secondary (7d) used_percent and resets_at timestamps.
func (p *Prober) probeCodexPool(ctx context.Context, poolID string) ProbeResult {
	res := ProbeResult{PoolID: poolID, Provider: "codex_sessions"}
	files := recentJSONLFiles(p.codexDir, 25, 7*24*time.Hour, p.nowFunc())
	if len(files) == 0 {
		return res
	}

	var latestTime time.Time
	var latestRL *codexRateLimits

	for _, fpath := range files {
		if ctx.Err() != nil {
			break
		}
		scanJSONL(fpath, func(line []byte) {
			if !bytes.Contains(line, []byte("rate_limits")) {
				return
			}
			var row struct {
				Timestamp  string           `json:"timestamp"`
				RateLimits *codexRateLimits `json:"rate_limits"`
				Payload    struct {
					Type       string           `json:"type"`
					RateLimits *codexRateLimits `json:"rate_limits"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &row) != nil {
				return
			}
			rl := row.Payload.RateLimits
			if rl == nil {
				rl = row.RateLimits
			}
			if rl == nil || (rl.Primary == nil && rl.Secondary == nil) {
				return
			}
			ts, err := time.Parse(time.RFC3339Nano, row.Timestamp)
			if err != nil {
				return
			}
			if latestRL == nil || ts.After(latestTime) {
				latestTime = ts
				latestRL = rl
			}
		})
	}

	if latestRL == nil {
		return res
	}

	metaMap := map[string]any{
		"plan_type":   latestRL.PlanType,
		"limit_id":    latestRL.LimitID,
		"observed_at": latestTime.Format(time.RFC3339),
	}
	rawMeta, _ := json.Marshal(metaMap)

	existing, _ := p.engine.store.LatestQuotaSnapshots(ctx, poolID)
	recorded := false
	recordBucket := func(winKind string, b *codexRateBucket) {
		if b == nil {
			return
		}
		if prev, ok := existing[winKind]; ok && !latestTime.After(prev.ObservedAt) {
			return
		}
		var resets *time.Time
		if b.ResetsAt > 0 {
			t := time.Unix(b.ResetsAt, 0).UTC()
			resets = &t
		}
		if err := p.engine.RecordSnapshot(ctx, store.QuotaSnapshot{
			PoolID:         poolID,
			WindowKind:     winKind,
			UtilizationPct: b.UsedPercent,
			ResetsAt:       resets,
			Source:         SourceCLILive,
			RawMetaJSON:    string(rawMeta),
			ObservedAt:     latestTime,
		}); err != nil {
			res.Error = err.Error()
			return
		}
		recorded = true
	}

	recordBucket("5h", latestRL.Primary)
	recordBucket("7d", latestRL.Secondary)

	if recorded {
		res.Updated = true
	}
	res.Meta = metaMap
	if latestRL.Primary != nil && latestRL.Primary.UsedPercent != nil {
		res.Meta["primary_used_pct"] = *latestRL.Primary.UsedPercent
	}
	if latestRL.Secondary != nil && latestRL.Secondary.UsedPercent != nil {
		res.Meta["secondary_used_pct"] = *latestRL.Secondary.UsedPercent
	}
	return res
}

// probeClaudePool scans recent Claude Code session JSONL logs (~/.claude/projects)
// to compute rolling 5h/7d token usage across all local Claude Code sessions (deduplicated
// by message ID) and extract any observed rate-limit reset timestamps.
func (p *Prober) probeClaudePool(ctx context.Context, poolID string) ProbeResult {
	res := ProbeResult{PoolID: poolID, Provider: "claude_sessions"}
	now := p.nowFunc()
	files := recentJSONLFiles(p.claudeDir, 40, 7*24*time.Hour, now)
	if len(files) == 0 {
		return res
	}

	cutoff5h := now.Add(-5 * time.Hour)
	cutoff7d := now.Add(-7 * 24 * time.Hour)

	seenMsg := make(map[string]struct{})
	var tok5h, tok7d int64
	var cacheRead5h, cacheRead7d int64
	var msgCount5h, msgCount7d int64
	var latestModel string
	var latestTS time.Time

	for _, fpath := range files {
		if ctx.Err() != nil {
			break
		}
		scanJSONL(fpath, func(line []byte) {
			if !bytes.Contains(line, []byte(`"usage"`)) {
				return
			}
			var row struct {
				Timestamp string `json:"timestamp"`
				Message   struct {
					ID    string `json:"id"`
					Model string `json:"model"`
					Usage struct {
						InputTokens              int64 `json:"input_tokens"`
						OutputTokens             int64 `json:"output_tokens"`
						CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
						CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &row) != nil {
				return
			}
			if row.Message.ID != "" {
				if _, dup := seenMsg[row.Message.ID]; dup {
					return
				}
				seenMsg[row.Message.ID] = struct{}{}
			}
			u := row.Message.Usage
			billed := u.InputTokens + u.OutputTokens
			if billed == 0 && u.CacheReadInputTokens == 0 && u.CacheCreationInputTokens == 0 {
				return
			}
			ts, err := time.Parse(time.RFC3339Nano, row.Timestamp)
			if err != nil {
				return
			}
			if ts.Before(cutoff7d) {
				return
			}
			tok7d += billed
			cacheRead7d += u.CacheReadInputTokens
			msgCount7d++
			if ts.After(cutoff5h) {
				tok5h += billed
				cacheRead5h += u.CacheReadInputTokens
				msgCount5h++
			}
			if ts.After(latestTS) {
				latestTS = ts
				latestModel = row.Message.Model
			}
		})
	}

	if msgCount7d == 0 {
		return res
	}

	meta5h := map[string]any{
		"cli_tokens_5h":     tok5h,
		"cli_cache_read_5h": cacheRead5h,
		"cli_messages_5h":   msgCount5h,
		"latest_model":      latestModel,
	}
	meta7d := map[string]any{
		"cli_tokens_7d":     tok7d,
		"cli_cache_read_7d": cacheRead7d,
		"cli_messages_7d":   msgCount7d,
		"latest_model":      latestModel,
	}
	raw5h, _ := json.Marshal(meta5h)
	raw7d, _ := json.Marshal(meta7d)

	// Preserve existing snapped/manual reset timestamps and their provenance
	// so live token totals do not relabel manual/snapped timers as cli_live.
	existing, _ := p.engine.store.LatestQuotaSnapshots(ctx, poolID)
	var reset5h, reset7d *time.Time
	var src5h, src7d string
	if s, ok := existing["5h"]; ok && s.ResetsAt != nil && s.ResetsAt.After(now) {
		reset5h = s.ResetsAt
		src5h = s.Source
		meta5h["resets_source"] = s.Source
	}
	if s, ok := existing["7d"]; ok && s.ResetsAt != nil && s.ResetsAt.After(now) {
		reset7d = s.ResetsAt
		src7d = s.Source
		meta7d["resets_source"] = s.Source
	}
	raw5h, _ = json.Marshal(meta5h)
	raw7d, _ = json.Marshal(meta7d)
	if src5h == "" {
		src5h = SourceCLILive
	}
	if src7d == "" {
		src7d = SourceCLILive
	}

	if err := p.engine.RecordSnapshot(ctx, store.QuotaSnapshot{
		PoolID:      poolID,
		WindowKind:  "5h",
		ResetsAt:    reset5h,
		Source:      src5h,
		RawMetaJSON: string(raw5h),
		ObservedAt:  now,
	}); err != nil {
		res.Error = err.Error()
		return res
	}
	if err := p.engine.RecordSnapshot(ctx, store.QuotaSnapshot{
		PoolID:      poolID,
		WindowKind:  "7d",
		ResetsAt:    reset7d,
		Source:      src7d,
		RawMetaJSON: string(raw7d),
		ObservedAt:  now,
	}); err != nil {
		res.Error = err.Error()
		return res
	}

	res.Updated = true
	res.Meta = map[string]any{
		"cli_tokens_5h":   tok5h,
		"cli_tokens_7d":   tok7d,
		"cli_messages_5h": msgCount5h,
		"cli_messages_7d": msgCount7d,
		"latest_model":    latestModel,
	}
	return res
}

type agyUsageBucket struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
}

type agyUsageGroup struct {
	Name    string           `json:"name"`
	Buckets []agyUsageBucket `json:"buckets"`
}

type agyUsagePayload struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []agyUsageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type cappedStdoutBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *cappedStdoutBuffer) Write(p []byte) (int, error) {
	if rem := c.limit - c.buf.Len(); rem > 0 {
		if len(p) > rem {
			c.buf.Write(p[:rem])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func runAgyUsageJSON(ctx context.Context, binary string) ([]byte, error) {
	if _, err := exec.LookPath(binary); err != nil {
		return nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binary, "usage", "--json")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 1 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	stdout := &cappedStdoutBuffer{limit: 1 << 20}
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.buf.Bytes(), nil
}

// probeAgyPool runs `agy usage --json` and records authoritative 5h and weekly (7d)
// quota utilisation and reset timestamps for personal Google AI Pro/Ultra plans.
func (p *Prober) probeAgyPool(ctx context.Context, poolID string) ProbeResult {
	res := ProbeResult{PoolID: poolID, Provider: "agy_usage"}
	if p.agyRunner == nil {
		return res
	}
	binary := "agy"
	if ac, ok := p.cfg.Agents["agy"]; ok && ac.Binary != "" {
		binary = ac.Binary
	}

	raw, err := p.agyRunner(ctx, binary)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	var parsed agyUsagePayload
	if err := json.Unmarshal(bytes.TrimSpace(raw), &parsed); err != nil {
		res.Error = err.Error()
		return res
	}

	now := p.nowFunc()
	// Prefer the primary "Gemini Models" group for the agy-sub pool.
	var targetGroup *agyUsageGroup
	for i := range parsed.Command.Data.Groups {
		g := &parsed.Command.Data.Groups[i]
		if strings.Contains(strings.ToLower(g.Name), "gemini") {
			targetGroup = g
			break
		}
	}
	if targetGroup == nil && len(parsed.Command.Data.Groups) > 0 {
		targetGroup = &parsed.Command.Data.Groups[0]
	}
	if targetGroup == nil {
		return res
	}

	metaMap := map[string]any{"group": targetGroup.Name}
	updatedAny := false
	for _, b := range targetGroup.Buckets {
		winKind := ""
		switch strings.ToLower(b.Window) {
		case "5h":
			winKind = "5h"
		case "weekly", "7d":
			winKind = "7d"
		default:
			continue
		}
		var usedPct *float64
		if b.RemainingFraction != nil {
			used := (1.0 - *b.RemainingFraction) * 100.0
			if used < 0 {
				used = 0
			}
			if used > 100 {
				used = 100
			}
			usedPct = &used
			metaMap[winKind+"_used_pct"] = used
		}
		var resetsAt *time.Time
		if b.ResetTime != "" {
			if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
				resetsAt = &t
			}
		}
		rawMeta, _ := json.Marshal(map[string]any{
			"group":     targetGroup.Name,
			"bucket_id": b.ID,
		})
		if err := p.engine.RecordSnapshot(ctx, store.QuotaSnapshot{
			PoolID:         poolID,
			WindowKind:     winKind,
			UtilizationPct: usedPct,
			ResetsAt:       resetsAt,
			Source:         SourceCLILive,
			RawMetaJSON:    string(rawMeta),
			ObservedAt:     now,
		}); err != nil {
			res.Error = err.Error()
		}
		updatedAny = true
	}

	res.Updated = updatedAny
	res.Meta = metaMap
	return res
}

type fileEntry struct {
	path    string
	modTime time.Time
}

func recentJSONLFiles(root string, maxFiles int, maxAge time.Duration, now time.Time) []string {
	if root == "" {
		return nil
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil
	}
	cutoff := now.Add(-maxAge)
	var files []fileEntry
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.ModTime().Before(cutoff) {
			return nil
		}
		files = append(files, fileEntry{path: path, modTime: fi.ModTime()})
		return nil
	})
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.After(files[j].modTime)
	})
	if len(files) > maxFiles {
		files = files[:maxFiles]
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.path
	}
	return out
}

func scanJSONL(path string, fn func(line []byte)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) > 0 {
			fn(line)
		}
	}
	if err := sc.Err(); err != nil {
		slog.Warn("quota probe jsonl scan error", "path", path, "err", err)
	}
}
