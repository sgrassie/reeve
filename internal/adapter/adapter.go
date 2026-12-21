package adapter

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// MCPToolTimeoutSec is how long a CLI is told to wait for one reeve MCP tool
// call. It must exceed the longest call reeve can make: fleet_wait blocks for
// up to 1,800 s, and a local reasoning model may take minutes over one
// model_complete. CLI defaults are far shorter (Codex 60 s, Antigravity 180 s).
const MCPToolTimeoutSec = 1900

type HealthStatus struct {
	AgentID      string   `json:"agent_id"`
	Pool         string   `json:"pool"`
	Installed    bool     `json:"installed"`
	Binary       string   `json:"binary"`
	Error        string   `json:"error,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	ModelChoices []string `json:"model_choices,omitempty"`
}

type UsageDelta struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	ThinkingTokens   int64 `json:"thinking_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
}

func (u *UsageDelta) Add(other UsageDelta) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.ThinkingTokens += other.ThinkingTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
}

type RateLimitSignal struct {
	WindowKind     string
	UtilizationPct *float64
	ResetsAt       *time.Time
	Source         string
	RawMetaJSON    string
}

type StreamEvent struct {
	Kind string `json:"kind"` // text | thought | tool_call | tool_result | usage | status | error | rate_limit | model
	Text string `json:"text,omitempty"`
	// Model is the model the CLI reports it resolved to (kind "model").
	Model     string           `json:"model,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
	ToolArgs  string           `json:"tool_args,omitempty"`
	Usage     *UsageDelta      `json:"usage,omitempty"`
	RateLimit *RateLimitSignal `json:"rate_limit,omitempty"`
}

type RunRequest struct {
	RunID            string
	Role             string
	Prompt           string
	WorkDir          string
	Model            string
	SafetyTier       string
	ResumeExternalID string
	MCPURL           string
	MCPToken         string
	SystemAppend     string
	ExtraArgs        []string
	Env              map[string]string
	EnsureExclude    func(ctx context.Context, worktreePath, relPath string) error
	// MergeNeedsApproval reports whether workspace_merge queues a pending
	// merge for the user (require_merge_approval) and does not merge directly.
	MergeNeedsApproval bool
	// ProjectCoordinator is set for a project coordinator's orchestrator
	// run, which also gets the project_* tools.
	ProjectCoordinator bool
	// OnProcessStart is called once after the subprocess starts; may be nil.
	OnProcessStart func(pid int)
}

type RunResult struct {
	ExternalID string
	// Model is the model the CLI reported, when it reports one.
	Model       string
	FinalOutput string
	Usage       UsageDelta
	RateLimits  []RateLimitSignal

	// permissionDenials collects tool calls a headless CLI refused, for the
	// adapter to report once the run ends.
	permissionDenials []permissionDenial
}

type AgentAdapter interface {
	ID() string
	Pool() string
	Health(ctx context.Context) HealthStatus
	Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error)
}

// ModelLister is an optional capability for adapters whose CLI can list its
// available models non-interactively. Listing runs in its own process group so
// a timeout or cancellation terminates the whole subprocess tree.
type ModelLister interface {
	ListModels(ctx context.Context) ([]string, error)
}

// resolveBinary resolves an agent binary through PATH before discovery runs it.
func resolveBinary(binary string) (string, error) {
	if strings.TrimSpace(binary) == "" {
		return "", fmt.Errorf("binary not configured")
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", fmt.Errorf("%s not found in PATH: %w", binary, err)
	}
	return path, nil
}

// runCapturedCommand runs a short listing command and returns its stdout. It
// reuses runJSONLCommand for process-group cancellation and stderr diagnostics.
func runCapturedCommand(ctx context.Context, binary string, args []string, extraEnv map[string]string) (string, error) {
	var lines []string
	_, err := runJSONLCommand(ctx, binary, args, "", extraEnv, func(line string) {
		lines = append(lines, line)
	}, nil)
	if err != nil {
		return "", err
	}
	return strings.Join(lines, "\n"), nil
}

// DedupeModels trims model IDs and drops blanks and repeats, keeping the first
// occurrence. It returns nil when nothing is left.
func DedupeModels(models []string) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, raw := range models {
		model := strings.TrimSpace(raw)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		out = append(out, model)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func checkBinaryHealth(agentID, pool, binary string) HealthStatus {
	path, err := exec.LookPath(binary)
	if err != nil {
		return HealthStatus{
			AgentID:   agentID,
			Pool:      pool,
			Installed: false,
			Binary:    binary,
			Error:     "binary not found in PATH",
		}
	}
	return HealthStatus{
		AgentID:   agentID,
		Pool:      pool,
		Installed: true,
		Binary:    path,
	}
}

// runJSONLCommand executes a CLI binary in its own process group so cancelling ctx
// terminates the entire subprocess tree cleanly, streaming stdout lines to onLine
// and collecting stderr for diagnostics and rate-limit parsing.
func runJSONLCommand(
	ctx context.Context,
	binary string,
	args []string,
	workDir string,
	extraEnv map[string]string,
	onLine func(line string),
	onStart func(pid int),
) (stderrText string, err error) {
	cmd := exec.Command(binary, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = childEnv(extraEnv)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start %s: %w", binary, err)
	}

	if onStart != nil {
		onStart(cmd.Process.Pid)
	}

	// Terminate the entire process group if ctx is cancelled. Guard signalling
	// with killMu and wait for killerDone before returning so no signal fires
	// after cmd.Wait() has reaped the leader PID (and freed it for reuse).
	var killMu sync.Mutex
	exited := false
	done := make(chan struct{})
	killerDone := make(chan struct{})
	killGroup := func(sig syscall.Signal) {
		killMu.Lock()
		defer killMu.Unlock()
		if !exited && cmd.Process != nil && cmd.Process.Pid > 1 {
			_ = syscall.Kill(-cmd.Process.Pid, sig)
		}
	}
	go func() {
		defer close(killerDone)
		select {
		case <-ctx.Done():
			select {
			case <-done:
				return
			default:
			}
			killGroup(syscall.SIGTERM)
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				killGroup(syscall.SIGKILL)
			}
		case <-done:
		}
	}()

	var stderrBuf strings.Builder
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&stderrBuf, io.LimitReader(stderr, 256*1024))
		// Drain remaining stderr so a verbose child cannot block on a full pipe.
		_, _ = io.Copy(io.Discard, stderr)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && onLine != nil {
			onLine(line)
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil {
		// Drain remaining stdout so the child cannot block before exiting.
		_, _ = io.Copy(io.Discard, stdout)
	}
	<-stderrDone
	waitErr := cmd.Wait()
	killMu.Lock()
	exited = true
	killMu.Unlock()
	close(done)
	<-killerDone

	stderrText = strings.TrimSpace(stderrBuf.String())
	if ctx.Err() != nil {
		return stderrText, ctx.Err()
	}
	if waitErr != nil {
		if stderrText != "" {
			return stderrText, fmt.Errorf("%s failed: %w: %s", binary, waitErr, stderrText)
		}
		return stderrText, fmt.Errorf("%s failed: %w", binary, waitErr)
	}
	if scanErr != nil {
		return stderrText, fmt.Errorf("read %s stdout: %w", binary, scanErr)
	}
	return stderrText, nil
}

var (
	relDurationRe = regexp.MustCompile(`(?i)(?:resets?\s+in|try\s+again\s+in|wait)\s+((?:\d+\s*h(?:ours?|rs?)?\s*)?(?:\d+\s*m(?:in(?:utes?)?)?\s*)?(?:\d+\s*s(?:ec(?:onds?)?)?)?)`)
	durUnitRe     = regexp.MustCompile(`(?i)(\d+)\s*(h(?:ours?|rs?)?|m(?:in(?:utes?)?)?|s(?:ec(?:onds?)?)?)`)
	rfc3339Re     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
)

const maxParsedResetDuration = 30 * 24 * time.Hour

// ParseRateLimitHint extracts a reset timestamp from provider error or stderr text when present.
func ParseRateLimitHint(text string, now time.Time) *RateLimitSignal {
	low := strings.ToLower(text)
	if !strings.Contains(low, "limit") && !strings.Contains(low, "quota") && !strings.Contains(low, "reset") && !strings.Contains(low, "429") {
		return nil
	}
	for _, ts := range rfc3339Re.FindAllString(text, -1) {
		if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil && parsed.After(now) {
			return &RateLimitSignal{
				WindowKind: "5h",
				ResetsAt:   &parsed,
				Source:     "rate_limit_snapped",
			}
		}
	}
	for _, m := range relDurationRe.FindAllStringSubmatch(text, -1) {
		span := strings.TrimSpace(m[1])
		if span == "" {
			continue
		}
		var d time.Duration
		overflow := false
		for _, u := range durUnitRe.FindAllStringSubmatch(span, -1) {
			n, err := strconv.ParseInt(u[1], 10, 64)
			if err != nil || n < 0 {
				overflow = true
				break
			}
			var mult time.Duration
			switch strings.ToLower(u[2][:1]) {
			case "h":
				mult = time.Hour
			case "m":
				mult = time.Minute
			case "s":
				mult = time.Second
			}
			if n > int64(maxParsedResetDuration/mult) {
				overflow = true
				break
			}
			add := time.Duration(n) * mult
			if d > maxParsedResetDuration-add {
				overflow = true
				break
			}
			d += add
		}
		if !overflow && d > 0 {
			resets := now.Add(d)
			return &RateLimitSignal{
				WindowKind: "5h",
				ResetsAt:   &resets,
				Source:     "rate_limit_snapped",
			}
		}
	}
	return nil
}
