package coordinator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

var ErrEmptyRecommendationPrompt = errors.New("recommendation requires a prompt")

type Recommendation struct {
	TaskKind   string                    `json:"task_kind"`
	Candidates []RecommendationCandidate `json:"candidates"`
}

type RecommendationCandidate struct {
	AgentID string   `json:"agent_id"`
	Model   string   `json:"model"`
	Pool    string   `json:"pool"`
	Blocked bool     `json:"blocked"`
	Reasons []string `json:"reasons"`
}

type recommendationOption struct {
	candidate      RecommendationCandidate
	score          float64
	projectDefault bool
	agentDefault   bool
}

type routingKey struct{ agent, model string }
type routingRecord struct{ completed, total int }

// RecommendFleetAgent exposes project-scoped routing through the MCP control plane.
func (c *Coordinator) RecommendFleetAgent(ctx context.Context, projectID, prompt string) (any, error) {
	return c.RecommendAgent(ctx, projectID, prompt)
}

// RecommendAgent ranks installed CLI options from local configuration, quota
// records and project run outcomes. It leaves session and run state untouched.
func (c *Coordinator) RecommendAgent(ctx context.Context, projectID, prompt string) (Recommendation, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return Recommendation{}, ErrEmptyRecommendationPrompt
	}
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return Recommendation{}, err
	}
	result := Recommendation{TaskKind: classifyRoutingTask(prompt), Candidates: []RecommendationCandidate{}}

	c.mu.RLock()
	adapters := make([]adapter.AgentAdapter, 0, len(c.adapters))
	for _, a := range c.adapters {
		adapters = append(adapters, a)
	}
	c.mu.RUnlock()

	var options []recommendationOption
	for _, a := range adapters {
		settings, configured := c.cfg.Agents[a.ID()]
		if !configured || !a.Health(ctx).Installed {
			continue
		}
		models := []string{strings.TrimSpace(settings.DefaultModel)}
		for _, model := range settings.ModelChoices {
			model = strings.TrimSpace(model)
			if model != "" && !slices.Contains(models, model) {
				models = append(models, model)
			}
		}
		for index, model := range models {
			option := recommendationOption{candidate: RecommendationCandidate{AgentID: a.ID(), Model: model, Pool: a.Pool()}}
			if a.ID() == project.DefaultOrchestrator {
				option.projectDefault = true
				option.candidate.Reasons = append(option.candidate.Reasons, "Project default agent")
			}
			if index == 0 {
				option.agentDefault = true
				if model == "" {
					option.candidate.Reasons = append(option.candidate.Reasons, "Agent CLI default model")
				} else {
					option.candidate.Reasons = append(option.candidate.Reasons, "Configured agent default model")
				}
			}
			if slices.Contains(settings.ModelStrengths[model], result.TaskKind) {
				option.score += 30
				option.candidate.Reasons = append(option.candidate.Reasons, "Configured strength for "+result.TaskKind)
			}
			options = append(options, option)
		}
	}
	if len(options) == 0 {
		return result, nil
	}

	pools := make(map[string]quota.PoolStatus)
	if c.quota != nil {
		statuses, err := c.quota.Summary(ctx)
		if err != nil {
			return Recommendation{}, err
		}
		for _, status := range statuses {
			pools[status.Pool.ID] = status
		}
	}
	outcomes, err := c.store.RecentRoutingOutcomes(ctx, project.ID, time.Now().UTC().Add(-30*24*time.Hour), 200)
	if err != nil {
		return Recommendation{}, err
	}
	history := make(map[routingKey]routingRecord)
	for _, outcome := range outcomes {
		if classifyRoutingTask(outcome.Prompt) != result.TaskKind {
			continue
		}
		key := routingKey{outcome.AgentID, outcome.Model}
		record := history[key]
		record.total++
		if outcome.Status == store.RunCompleted {
			record.completed++
		}
		history[key] = record
	}

	for i := range options {
		option := &options[i]
		record := history[routingKey{option.candidate.AgentID, option.candidate.Model}]
		if record.total > 0 {
			// Start with a neutral prior worth two completions and two failures.
			option.score += 40 * (float64(record.completed+2)/float64(record.total+4) - 0.5)
			option.candidate.Reasons = append(option.candidate.Reasons, fmt.Sprintf(
				"Project history: %d of %d similar runs completed", record.completed, record.total))
		}
		penalty, exhausted, reason := routingQuotaPressure(option.candidate.Pool, c.cfg.Pools[option.candidate.Pool], pools[option.candidate.Pool])
		option.score -= penalty
		option.candidate.Blocked = exhausted
		option.candidate.Reasons = append(option.candidate.Reasons, reason)
	}
	slices.SortFunc(options, compareRoutingOptions)
	for _, option := range options {
		result.Candidates = append(result.Candidates, option.candidate)
	}
	return result, nil
}

func compareRoutingOptions(a, b recommendationOption) int {
	switch {
	case a.candidate.Blocked != b.candidate.Blocked:
		if a.candidate.Blocked {
			return 1
		}
		return -1
	case a.score > b.score:
		return -1
	case a.score < b.score:
		return 1
	case a.projectDefault != b.projectDefault:
		if a.projectDefault {
			return -1
		}
		return 1
	case a.candidate.AgentID != b.candidate.AgentID:
		return strings.Compare(a.candidate.AgentID, b.candidate.AgentID)
	case a.agentDefault != b.agentDefault:
		if a.agentDefault {
			return -1
		}
		return 1
	default:
		return strings.Compare(a.candidate.Model, b.candidate.Model)
	}
}

func routingQuotaPressure(poolID string, settings config.PoolConfig, status quota.PoolStatus) (penalty float64, exhausted bool, reason string) {
	windowKinds := []string{"5h", "7d"}
	switch settings.PlanType {
	case config.PlanSubShared:
		windowKinds = []string{"shared"}
	case config.PlanLocal:
		windowKinds = []string{"local"}
	case config.PlanAPI:
		windowKinds = []string{"24h"}
	}
	var strongest quota.WindowStatus
	var utilization float64
	now := time.Now()
	for _, kind := range windowKinds {
		window := status.Windows[kind]
		if window.Source == quota.SourceRateLimitSnapped && window.ResetsAt != nil && window.ResetsAt.After(now) {
			return 30, true, fmt.Sprintf("%s pool rate limit active (%s)", kind, window.Source)
		}
		if window.UtilizationPct == nil || math.IsNaN(*window.UtilizationPct) || math.IsInf(*window.UtilizationPct, 0) || *window.UtilizationPct < 0 {
			continue
		}
		if *window.UtilizationPct >= 100 && settings.PlanType != config.PlanLocal &&
			(window.UtilizationSource == quota.SourceCLILive || window.UtilizationSource == quota.SourceRateLimitSnapped || window.UtilizationSource == quota.SourceManual) {
			return 30, true, fmt.Sprintf("%s pool exhausted (%s)", kind, window.UtilizationSource)
		}
		if strongest.WindowKind == "" || *window.UtilizationPct > utilization {
			strongest, utilization = window, *window.UtilizationPct
		}
	}
	if strongest.WindowKind == "" {
		switch {
		case poolID == "":
			return 0, false, "No quota pool configured"
		case settings.PlanType == config.PlanSubShared:
			return 0, false, "Shared pool utilisation unavailable"
		default:
			return 0, false, "Pool utilisation unavailable"
		}
	}

	penalty = math.Max(0, math.Min(utilization, 100)-60) * 0.75
	source := strongest.UtilizationSource
	if source == "" {
		source = "unknown"
	}
	if source == quota.SourceEstimated || source == "unknown" {
		penalty *= 0.75
	}
	return penalty, false, fmt.Sprintf("%s pool usage %.0f%% (%s)", strongest.WindowKind, utilization, source)
}

var routingTaskSignals = []struct {
	kind  string
	terms *regexp.Regexp
}{
	{"architecture", regexp.MustCompile(`\b(architect(ure|ural)?|system design|design (a|the) system|trade-offs?|design proposal)\b`)},
	{"debugging", regexp.MustCompile(`\b(debug(ging)?|bugs?|crash(ed|es|ing)?|root cause|stack traces?|panics?|fix (a |the )?(fail(ing|ure)|error|broken|regressions?))\b`)},
	{"review", regexp.MustCompile(`\b(review(s|ing)?|audit(s|ing)?|pull request|code quality)\b`)},
	{"refactoring", regexp.MustCompile(`\b(refactor(s|ing)?|restructure|reorganise|reorganize|consolidate|simplify)\b`)},
	{"documentation", regexp.MustCompile(`\b(document(ation|ing)?|readme|changelog|release notes|user guides?|tutorials?|runbooks?)\b`)},
	{"testing", regexp.MustCompile(`\b(tests?|testing|test coverage|test suites?|test cases?|benchmarks?|assertions?)\b`)},
	{"frontend", regexp.MustCompile(`\b(frontend|front-end|user interface|web ui|css|layout|styling|responsive|accessibility|vue|react)\b`)},
	{"implementation", regexp.MustCompile(`\b(implement(s|ation|ing)?|build|add|create|develop|feature|integrate|support)\b`)},
}

func classifyRoutingTask(prompt string) string {
	// Bound work on pasted prompts and use the same horizon for historical runs.
	const maxPromptRunes = 4096
	n := 0
	for index := range prompt {
		if n == maxPromptRunes {
			prompt = prompt[:index]
			break
		}
		n++
	}
	prompt = strings.ToLower(prompt)
	// Specific signals outrank broad verbs such as "add" or "implement".
	for _, signal := range routingTaskSignals {
		if signal.terms.MatchString(prompt) {
			return signal.kind
		}
	}
	return "general"
}
