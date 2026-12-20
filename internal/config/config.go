package config

import (
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	PlanSub5h7d   = "sub_5h_7d"
	PlanSubShared = "sub_shared"
	PlanLocal     = "local"
	PlanAPI       = "api"

	SafetyReadOnly     = "read_only"
	SafetyWorktreeAuto = "worktree_auto"
	SafetyFull         = "full"

	ModelKindOpenAI      = "openai"
	ModelKindLlamaServer = "llama_server"
)

type Config struct {
	Daemon DaemonConfig           `toml:"daemon"`
	TUI    TUIConfig              `toml:"tui"`
	Notify NotifyConfig           `toml:"notify"`
	GitHub GitHubConfig           `toml:"github"`
	Pools  map[string]PoolConfig  `toml:"pools"`
	Agents map[string]AgentConfig `toml:"agents"`
	Models map[string]ModelConfig `toml:"models"`
	// Templates are named, reusable delegations ([templates.<name>]).
	Templates map[string]TemplateConfig `toml:"templates"`
}

type DaemonConfig struct {
	Listen       string `toml:"listen"`
	DBPath       string `toml:"db_path"`
	WorktreeRoot string `toml:"worktree_root"`
	// OutputsRoot holds each project's outputs folder. Global config only.
	OutputsRoot          string `toml:"outputs_root"`
	DefaultOrchestrator  string `toml:"default_orchestrator"`
	RequireMergeApproval *bool  `toml:"require_merge_approval"`
	// APITokenPath overrides where the daemon API token is stored
	// (default: daemon.token next to db_path).
	APITokenPath string `toml:"api_token_path"`
	// DevCORS allows cross-origin requests from http://localhost:* and
	// http://127.0.0.1:* origins. Only enable it for local frontend development.
	DevCORS bool `toml:"dev_cors"`
	// MaxConcurrentRuns caps how many agent subprocesses may run at once
	// (0 means the default of 4).
	MaxConcurrentRuns int `toml:"max_concurrent_runs"`
	// EventRetentionDays prunes run events, usage events and quota snapshots
	// older than this many days (0 means the default of 30; negative disables pruning).
	EventRetentionDays int `toml:"event_retention_days"`
}

func (d DaemonConfig) MergeApprovalRequired() bool {
	if d.RequireMergeApproval == nil {
		return true
	}
	return *d.RequireMergeApproval
}

type PoolConfig struct {
	DisplayName string `toml:"display_name"`
	Provider    string `toml:"provider"`
	PlanType    string `toml:"plan_type"`
	SoftLimit5h int64  `toml:"soft_limit_5h"`
	SoftLimit7d int64  `toml:"soft_limit_7d"`
}

type AgentConfig struct {
	Binary         string              `toml:"binary"`
	Pool           string              `toml:"pool"`
	DefaultModel   string              `toml:"default_model"`
	ModelChoices   []string            `toml:"model_choices"`
	ModelStrengths map[string][]string `toml:"model_strengths"`
	DefaultSafety  string              `toml:"default_safety"`
	ExtraArgs      []string            `toml:"extra_args"`
	Env            map[string]string   `toml:"env"`
	// DisableModelDiscovery stops the daemon asking the agent's CLI for its
	// available models. Discovery is on by default where the CLI supports it.
	DisableModelDiscovery bool `toml:"disable_model_discovery"`
}

type ModelConfig struct {
	BaseURL    string `toml:"base_url"`
	APIKeyEnv  string `toml:"api_key_env"`
	Model      string `toml:"model"`
	Pool       string `toml:"pool"`
	Kind       string `toml:"kind"`
	TimeoutSec int    `toml:"timeout_sec"`
	// ContextTokens is the model's context window (0 means take n_ctx from
	// the llama-server probe when one is available).
	ContextTokens int `toml:"context_tokens"`
	// MaxParallel caps concurrent worker runs on this model (0 means 1 for
	// llama_server and unlimited otherwise).
	MaxParallel int `toml:"max_parallel"`
	// WorkerAgent and WorkerModel declare that the CLI agent WorkerAgent can
	// drive this model as a full worker when given the model string
	// WorkerModel. Such runs are attributed to this model's pool.
	WorkerAgent string `toml:"worker_agent"`
	WorkerModel string `toml:"worker_model"`
	// WorkerStrengths lists the task kinds the worker is preferred for.
	WorkerStrengths []string `toml:"worker_strengths"`
}

// DefaultWorkerStrengths applies to a declared worker with no worker_strengths.
var DefaultWorkerStrengths = []string{"implementation", "testing", "documentation", "refactoring", "review", "general"}

// Parallel reports how many worker runs may use the model at once; 0 means unlimited.
func (m ModelConfig) Parallel() int {
	switch {
	case m.MaxParallel > 0:
		return m.MaxParallel
	case m.Kind == ModelKindLlamaServer:
		return 1
	default:
		return 0
	}
}

// WorkerModel finds the model entry that declares agentID running model as
// its worker. With several matches the lowest alias wins.
func (c *Config) WorkerModel(agentID, model string) (string, ModelConfig, bool) {
	if agentID == "" || model == "" {
		return "", ModelConfig{}, false
	}
	for _, alias := range slices.Sorted(maps.Keys(c.Models)) {
		mc := c.Models[alias]
		if mc.WorkerAgent == agentID && mc.WorkerModel == model {
			return alias, mc, true
		}
	}
	return "", ModelConfig{}, false
}

// LocalModel picks the model that briefs present as the free local model:
// the first alias on a local-plan pool that declares a worker, else the
// first alias on a local-plan pool.
func (c *Config) LocalModel() (string, ModelConfig, bool) {
	fallback := ""
	for _, alias := range slices.Sorted(maps.Keys(c.Models)) {
		mc := c.Models[alias]
		if c.Pools[mc.Pool].PlanType != PlanLocal {
			continue
		}
		if mc.WorkerAgent != "" {
			return alias, mc, true
		}
		if fallback == "" {
			fallback = alias
		}
	}
	if fallback == "" {
		return "", ModelConfig{}, false
	}
	return fallback, c.Models[fallback], true
}

func boolPtr(v bool) *bool { return &v }

// Default returns a ready-to-use configuration with sensible defaults for all
// supported CLI agents and a local llama.cpp pool.
// TUI notification modes for sessions that need attention.
const (
	TUINotifyOff  = "off"
	TUINotifyBell = "bell" // terminal bell (BEL)
	TUINotifyOSC9 = "osc9" // OSC 9 desktop notification (iTerm2, WezTerm, kitty, Windows Terminal…)
)

// TUIConfig holds terminal UI preferences. It is read from the global
// config only.
type TUIConfig struct {
	// Notify is how the TUI signals that another session needs attention:
	// off (default), bell or osc9.
	Notify string `toml:"notify"`
}

// NotifyConfig says how the daemon tells the user that a session needs them
// or is ready for review, when no Reeve UI may be open. It is read from the
// global config only, because it runs a command and sends network requests.
type NotifyConfig struct {
	// OS shows a desktop notification (osascript on macOS, notify-send on Linux).
	OS bool `toml:"os"`
	// Command runs with the notification as JSON on stdin. A leading ~/ is
	// expanded; the value is not passed through a shell.
	Command string `toml:"command"`
	// Webhook receives the notification as a JSON POST. It must be https,
	// or http to a loopback address.
	Webhook string `toml:"webhook"`
}

// GitHubConfig configures the pull request watcher, which runs gh on the
// daemon host. Like [notify] it is read from the global config only, never
// from a repository's .reeve/config.toml. Watching itself is turned on per
// project.
type GitHubConfig struct {
	// GH is the gh executable; a leading ~/ is expanded.
	GH string `toml:"gh"`
	// Poll is how often watched pull requests are checked, at least 30s.
	Poll string `toml:"poll_interval"`
}

const (
	defaultGitHubPoll = 2 * time.Minute
	minGitHubPoll     = 30 * time.Second
)

// PollInterval is Poll parsed, or the 2-minute default.
func (g GitHubConfig) PollInterval() time.Duration {
	if d, err := time.ParseDuration(g.Poll); err == nil && d > 0 {
		return d
	}
	return defaultGitHubPoll
}

// Enabled reports whether any notification channel is on.
func (n NotifyConfig) Enabled() bool { return n.OS || n.Command != "" || n.Webhook != "" }

func Default() *Config {
	return &Config{
		TUI:    TUIConfig{Notify: TUINotifyOff},
		GitHub: GitHubConfig{GH: "gh"},
		Daemon: DaemonConfig{
			Listen:               "127.0.0.1:7420",
			DBPath:               "~/.local/share/reeve/reeve.db",
			WorktreeRoot:         "~/.local/share/reeve/worktrees",
			OutputsRoot:          "~/.local/share/reeve/outputs",
			DefaultOrchestrator:  "claude",
			RequireMergeApproval: boolPtr(true),
		},
		Pools: map[string]PoolConfig{
			"claude-sub": {
				DisplayName: "Claude Subscription",
				Provider:    "anthropic",
				PlanType:    PlanSub5h7d,
			},
			"codex-sub": {
				DisplayName: "ChatGPT / Codex",
				Provider:    "openai",
				PlanType:    PlanSub5h7d,
			},
			"opencode-sub": {
				DisplayName: "OpenCode",
				Provider:    "opencode",
				PlanType:    PlanAPI,
			},
			"agy-sub": {
				DisplayName: "Antigravity (AI Pro)",
				Provider:    "google",
				PlanType:    PlanSub5h7d,
			},
			"local-llama": {
				DisplayName: "Local llama.cpp",
				Provider:    "llama.cpp",
				PlanType:    PlanLocal,
			},
		},
		Agents: map[string]AgentConfig{
			"claude": {
				Binary:        "claude",
				Pool:          "claude-sub",
				ModelChoices:  []string{"claude-fable-5-2"},
				DefaultSafety: SafetyWorktreeAuto,
			},
			"opencode": {
				Binary:        "opencode",
				Pool:          "opencode-sub",
				DefaultSafety: SafetyWorktreeAuto,
			},
			"codex": {
				Binary:        "codex",
				Pool:          "codex-sub",
				ModelChoices:  []string{"gpt-6.3-astra"},
				DefaultSafety: SafetyWorktreeAuto,
			},
			"agy": {
				Binary:        "agy",
				Pool:          "agy-sub",
				DefaultSafety: SafetyWorktreeAuto,
			},
		},
		Models: map[string]ModelConfig{
			"local-llama": {
				BaseURL:    "http://127.0.0.1:8080/v1",
				Model:      "local",
				Pool:       "local-llama",
				Kind:       ModelKindLlamaServer,
				TimeoutSec: 300,
			},
		},
	}
}

// GlobalConfigPath returns ~/.config/reeve/config.toml.
func GlobalConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "config.toml"
	}
	return filepath.Join(home, ".config", "reeve", "config.toml")
}

// Load reads defaults, overlays the global config if present, and overlays safe
// per-project settings from <projectRoot>/.reeve/config.toml if projectRoot is
// non-empty and the file exists. Executable, network, safety, and daemon fields
// in repo-local configs are ignored so cloning an untrusted repository cannot
// execute commands, weaken safety defaults, or redirect model traffic.
func Load(projectRoot string) (*Config, error) {
	cfg, err := LoadFiles(GlobalConfigPath())
	if err != nil {
		return nil, err
	}
	if projectRoot != "" {
		if err := overlayProjectFile(cfg, projectConfigPath(projectRoot)); err != nil {
			return nil, err
		}
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		// Report a broken project template at load time, as before.
		if _, err := cfg.TemplatesForProject(projectRoot); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// ProjectMergeApproval reads daemon.require_merge_approval from
// <projectRoot>/.reeve/config.toml if present. It returns (value, true) when
// the project config explicitly defines the setting.
func ProjectMergeApproval(projectRoot string) (bool, bool) {
	if projectRoot == "" {
		return false, false
	}
	data, err := os.ReadFile(projectConfigPath(projectRoot))
	if err != nil {
		return false, false
	}
	var layer Config
	if _, err := toml.Decode(string(data), &layer); err != nil {
		return false, false
	}
	if layer.Daemon.RequireMergeApproval == nil {
		return false, false
	}
	return *layer.Daemon.RequireMergeApproval, true
}

func projectConfigPath(projectRoot string) string {
	if projectRoot == "" {
		return ""
	}
	return filepath.Join(projectRoot, ".reeve", "config.toml")
}

// LoadFiles layers the given TOML file paths on top of Default(). Missing files are skipped.
func LoadFiles(paths ...string) (*Config, error) {
	cfg := Default()
	for _, p := range paths {
		if p == "" {
			continue
		}
		if err := overlayFile(cfg, p); err != nil {
			return nil, err
		}
	}
	cfg.Daemon.DBPath = expandHome(cfg.Daemon.DBPath)
	cfg.Daemon.WorktreeRoot = expandHome(cfg.Daemon.WorktreeRoot)
	cfg.Daemon.OutputsRoot = expandHome(cfg.Daemon.OutputsRoot)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func overlayFile(dst *Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read config %s: %w", path, err)
	}
	var layer Config
	metadata, err := toml.Decode(string(data), &layer)
	if err != nil {
		return fmt.Errorf("decode config %s: %w", path, err)
	}
	mergeConfig(dst, &layer, metadata)
	return nil
}

func overlayProjectFile(dst *Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read config %s: %w", path, err)
	}
	var layer Config
	metadata, err := toml.Decode(string(data), &layer)
	if err != nil {
		return fmt.Errorf("decode config %s: %w", path, err)
	}
	mergeProjectConfig(dst, &layer, metadata)
	return nil
}

// mergeProjectConfig applies only non-privileged overrides from a repo-local
// .reeve/config.toml. Fields that control binaries, arguments, environment
// variables, safety tiers, daemon paths/listeners, or model endpoints/secrets
// are ignored. require_merge_approval may only tighten (enable) approval.
//
// Templates are not merged here: Config.Templates stays global-only, and each
// project's templates are resolved with TemplatesForProject, so the repository
// a daemon starts in cannot leak its templates into other projects.
func mergeProjectConfig(dst, src *Config, metadata toml.MetaData) {
	if src.Daemon.DefaultOrchestrator != "" {
		if _, ok := dst.Agents[src.Daemon.DefaultOrchestrator]; ok {
			dst.Daemon.DefaultOrchestrator = src.Daemon.DefaultOrchestrator
		}
	}
	if src.Daemon.RequireMergeApproval != nil && *src.Daemon.RequireMergeApproval {
		dst.Daemon.RequireMergeApproval = boolPtr(true)
	}
	for k, v := range src.Pools {
		existing, ok := dst.Pools[k]
		if !ok {
			continue
		}
		if metadata.IsDefined("pools", k, "soft_limit_5h") && v.SoftLimit5h >= 0 {
			existing.SoftLimit5h = v.SoftLimit5h
		}
		if metadata.IsDefined("pools", k, "soft_limit_7d") && v.SoftLimit7d >= 0 {
			existing.SoftLimit7d = v.SoftLimit7d
		}
		dst.Pools[k] = existing
	}
	for k, v := range src.Agents {
		existing, ok := dst.Agents[k]
		if !ok {
			continue
		}
		if metadata.IsDefined("agents", k, "default_model") {
			existing.DefaultModel = strings.TrimSpace(v.DefaultModel)
		}
		if metadata.IsDefined("agents", k, "model_choices") {
			existing.ModelChoices = append([]string(nil), v.ModelChoices...)
		}
		if metadata.IsDefined("agents", k, "disable_model_discovery") {
			existing.DisableModelDiscovery = v.DisableModelDiscovery
		}
		for model, strengths := range v.ModelStrengths {
			if existing.ModelStrengths == nil {
				existing.ModelStrengths = make(map[string][]string)
			}
			existing.ModelStrengths[model] = append([]string(nil), strengths...)
		}
		dst.Agents[k] = existing
	}
}

func mergeConfig(dst, src *Config, metadata toml.MetaData) {
	for name, t := range src.Templates {
		if dst.Templates == nil {
			dst.Templates = map[string]TemplateConfig{}
		}
		dst.Templates[name] = t
	}
	if src.TUI.Notify != "" {
		dst.TUI.Notify = src.TUI.Notify
	}
	if src.Notify.Enabled() {
		dst.Notify = src.Notify
	}
	if src.GitHub.GH != "" {
		dst.GitHub.GH = src.GitHub.GH
	}
	if src.GitHub.Poll != "" {
		dst.GitHub.Poll = src.GitHub.Poll
	}
	if src.Daemon.Listen != "" {
		dst.Daemon.Listen = src.Daemon.Listen
	}
	if src.Daemon.DBPath != "" {
		dst.Daemon.DBPath = src.Daemon.DBPath
	}
	if src.Daemon.WorktreeRoot != "" {
		dst.Daemon.WorktreeRoot = src.Daemon.WorktreeRoot
	}
	if src.Daemon.OutputsRoot != "" {
		dst.Daemon.OutputsRoot = src.Daemon.OutputsRoot
	}
	if src.Daemon.DefaultOrchestrator != "" {
		dst.Daemon.DefaultOrchestrator = src.Daemon.DefaultOrchestrator
	}
	if src.Daemon.RequireMergeApproval != nil {
		dst.Daemon.RequireMergeApproval = boolPtr(*src.Daemon.RequireMergeApproval)
	}
	if src.Daemon.APITokenPath != "" {
		dst.Daemon.APITokenPath = src.Daemon.APITokenPath
	}
	if metadata.IsDefined("daemon", "dev_cors") {
		dst.Daemon.DevCORS = src.Daemon.DevCORS
	}
	if src.Daemon.MaxConcurrentRuns != 0 {
		dst.Daemon.MaxConcurrentRuns = src.Daemon.MaxConcurrentRuns
	}
	if src.Daemon.EventRetentionDays != 0 {
		dst.Daemon.EventRetentionDays = src.Daemon.EventRetentionDays
	}
	for k, v := range src.Pools {
		existing := dst.Pools[k]
		if v.DisplayName != "" {
			existing.DisplayName = v.DisplayName
		}
		if v.Provider != "" {
			existing.Provider = v.Provider
		}
		if v.PlanType != "" {
			existing.PlanType = v.PlanType
		}
		if metadata.IsDefined("pools", k, "soft_limit_5h") && v.SoftLimit5h >= 0 {
			existing.SoftLimit5h = v.SoftLimit5h
		}
		if metadata.IsDefined("pools", k, "soft_limit_7d") && v.SoftLimit7d >= 0 {
			existing.SoftLimit7d = v.SoftLimit7d
		}
		dst.Pools[k] = existing
	}
	for k, v := range src.Agents {
		existing := dst.Agents[k]
		if v.Binary != "" {
			existing.Binary = v.Binary
		}
		if v.Pool != "" {
			existing.Pool = v.Pool
		}
		if metadata.IsDefined("agents", k, "default_model") {
			existing.DefaultModel = strings.TrimSpace(v.DefaultModel)
		}
		if metadata.IsDefined("agents", k, "model_choices") {
			existing.ModelChoices = append([]string(nil), v.ModelChoices...)
		}
		if metadata.IsDefined("agents", k, "disable_model_discovery") {
			existing.DisableModelDiscovery = v.DisableModelDiscovery
		}
		for model, strengths := range v.ModelStrengths {
			if existing.ModelStrengths == nil {
				existing.ModelStrengths = make(map[string][]string)
			}
			existing.ModelStrengths[model] = append([]string(nil), strengths...)
		}
		if v.DefaultSafety != "" {
			existing.DefaultSafety = v.DefaultSafety
		}
		if metadata.IsDefined("agents", k, "extra_args") {
			existing.ExtraArgs = append([]string(nil), v.ExtraArgs...)
		}
		if len(v.Env) > 0 {
			if existing.Env == nil {
				existing.Env = make(map[string]string, len(v.Env))
			}
			for ek, ev := range v.Env {
				existing.Env[ek] = ev
			}
		}
		dst.Agents[k] = existing
	}
	for k, v := range src.Models {
		existing := dst.Models[k]
		if v.BaseURL != "" {
			existing.BaseURL = v.BaseURL
		}
		if v.APIKeyEnv != "" {
			existing.APIKeyEnv = v.APIKeyEnv
		}
		if v.Model != "" {
			existing.Model = v.Model
		}
		if v.Pool != "" {
			existing.Pool = v.Pool
		}
		if v.Kind != "" {
			existing.Kind = v.Kind
		}
		if v.TimeoutSec > 0 {
			existing.TimeoutSec = v.TimeoutSec
		}
		// A key that is present applies even when empty or zero, so a project
		// can switch off a worker declared in the global configuration.
		if metadata.IsDefined("models", k, "context_tokens") {
			existing.ContextTokens = v.ContextTokens
		}
		if metadata.IsDefined("models", k, "max_parallel") {
			existing.MaxParallel = v.MaxParallel
		}
		if metadata.IsDefined("models", k, "worker_agent") {
			existing.WorkerAgent = strings.TrimSpace(v.WorkerAgent)
		}
		if metadata.IsDefined("models", k, "worker_model") {
			existing.WorkerModel = strings.TrimSpace(v.WorkerModel)
		}
		if metadata.IsDefined("models", k, "worker_strengths") {
			existing.WorkerStrengths = append([]string(nil), v.WorkerStrengths...)
		}
		dst.Models[k] = existing
	}
}

func (c *Config) Validate() error {
	if c.Daemon.Listen == "" {
		return fmt.Errorf("daemon.listen must not be empty")
	}
	if c.Daemon.DBPath == "" {
		return fmt.Errorf("daemon.db_path must not be empty")
	}
	if err := c.validateTemplates(c.Templates); err != nil {
		return err
	}
	if c.GitHub.Poll != "" {
		d, err := time.ParseDuration(c.GitHub.Poll)
		if err != nil || d < minGitHubPoll {
			return fmt.Errorf("github.poll_interval must be a duration of at least %s, not %q", minGitHubPoll, c.GitHub.Poll)
		}
	}
	if err := validateWebhook(c.Notify.Webhook); err != nil {
		return err
	}
	switch c.TUI.Notify {
	case "", TUINotifyOff, TUINotifyBell, TUINotifyOSC9:
	default:
		return fmt.Errorf("tui.notify must be off, bell or osc9, not %q", c.TUI.Notify)
	}
	if c.Daemon.MaxConcurrentRuns < 0 {
		return fmt.Errorf("daemon.max_concurrent_runs must not be negative")
	}
	for id, p := range c.Pools {
		switch p.PlanType {
		case PlanSub5h7d, PlanSubShared, PlanLocal, PlanAPI:
		default:
			return fmt.Errorf("pool %q has invalid plan_type %q", id, p.PlanType)
		}
	}
	for id, a := range c.Agents {
		if a.Pool != "" {
			if _, ok := c.Pools[a.Pool]; !ok {
				return fmt.Errorf("agent %q references unknown pool %q", id, a.Pool)
			}
		}
		if a.DefaultSafety != "" {
			switch a.DefaultSafety {
			case SafetyReadOnly, SafetyWorktreeAuto, SafetyFull:
			default:
				return fmt.Errorf("agent %q has invalid default_safety %q", id, a.DefaultSafety)
			}
		}
	}
	for id, m := range c.Models {
		if m.Pool != "" {
			if _, ok := c.Pools[m.Pool]; !ok {
				return fmt.Errorf("model %q references unknown pool %q", id, m.Pool)
			}
		}
		if m.Kind == "" {
			m.Kind = ModelKindOpenAI
			c.Models[id] = m
		}
		switch m.Kind {
		case ModelKindOpenAI, ModelKindLlamaServer:
		default:
			return fmt.Errorf("model %q has invalid kind %q", id, m.Kind)
		}
		if m.BaseURL != "" {
			u, err := url.Parse(m.BaseURL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("model %q has invalid base_url %q (must be http or https URL with host)", id, m.BaseURL)
			}
		}
		if m.TimeoutSec <= 0 {
			// A local reasoning model spends minutes on a large prompt.
			m.TimeoutSec = 120
			if m.Kind == ModelKindLlamaServer {
				m.TimeoutSec = 300
			}
		}
		if m.ContextTokens < 0 {
			return fmt.Errorf("model %q has negative context_tokens", id)
		}
		if m.MaxParallel < 0 {
			return fmt.Errorf("model %q has negative max_parallel", id)
		}
		switch {
		case m.WorkerAgent != "" && m.WorkerModel == "":
			return fmt.Errorf("model %q sets worker_agent without worker_model", id)
		case m.WorkerAgent == "" && m.WorkerModel != "":
			return fmt.Errorf("model %q sets worker_model without worker_agent", id)
		case m.WorkerAgent != "":
			if _, ok := c.Agents[m.WorkerAgent]; !ok {
				return fmt.Errorf("model %q references unknown worker_agent %q", id, m.WorkerAgent)
			}
			if len(m.WorkerStrengths) == 0 {
				m.WorkerStrengths = slices.Clone(DefaultWorkerStrengths)
			}
		}
		c.Models[id] = m
	}
	return nil
}

func expandHome(p string) string {
	if p == "" || !strings.HasPrefix(p, "~") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// validateWebhook allows https, or plain http only to a loopback host.
func validateWebhook(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("notify.webhook %q is not a URL", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("notify.webhook must use https unless it points at a loopback address, not %q", raw)
	default:
		return fmt.Errorf("notify.webhook must be an https URL, not %q", raw)
	}
}
