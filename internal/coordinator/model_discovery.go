package coordinator

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/adapter"
)

const (
	defaultModelDiscoveryTTL     = 10 * time.Minute
	defaultModelDiscoveryTimeout = 10 * time.Second
)

type modelDiscoveryCache struct {
	// models is the last successful list. It is kept when a refresh fails.
	models      []string
	lastAttempt time.Time
	refreshing  bool
}

// mergeModelChoices puts configured choices first in config order, then
// discovered models, trimming blanks and removing duplicates.
func mergeModelChoices(configured, discovered []string) []string {
	out := make([]string, 0, len(configured)+len(discovered))
	seen := make(map[string]struct{}, len(configured)+len(discovered))
	for _, group := range [][]string{configured, discovered} {
		for _, raw := range group {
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
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// discoveredModelChoices returns the cached live list for agent and starts a
// background refresh when the cache is cold or stale. It never waits for the
// listing command to finish.
func (c *Coordinator) discoveredModelChoices(agentID string, lister adapter.ModelLister) []string {
	now := time.Now()
	c.modelDiscoveryMu.Lock()
	defer c.modelDiscoveryMu.Unlock()
	if c.modelDiscovery == nil {
		c.modelDiscovery = make(map[string]*modelDiscoveryCache)
	}
	entry := c.modelDiscovery[agentID]
	if entry == nil {
		entry = &modelDiscoveryCache{}
		c.modelDiscovery[agentID] = entry
	}
	if !entry.refreshing && (entry.lastAttempt.IsZero() || now.Sub(entry.lastAttempt) >= c.discoveryTTL()) {
		entry.refreshing = true
		if !c.modelDiscoveryClosed {
			c.discoveries.Add(1)
			go c.refreshModelChoices(agentID, lister)
		} else {
			entry.refreshing = false
		}
	}
	if len(entry.models) == 0 {
		return nil
	}
	return append([]string(nil), entry.models...)
}

func (c *Coordinator) discoveryTTL() time.Duration {
	if c.modelDiscoveryTTL > 0 {
		return c.modelDiscoveryTTL
	}
	return defaultModelDiscoveryTTL
}

func (c *Coordinator) discoveryTimeout() time.Duration {
	if c.modelDiscoveryTimeout > 0 {
		return c.modelDiscoveryTimeout
	}
	return defaultModelDiscoveryTimeout
}

func (c *Coordinator) refreshModelChoices(agentID string, lister adapter.ModelLister) {
	defer c.discoveries.Done()
	ctx, cancel := context.WithTimeout(c.baseCtx, c.discoveryTimeout())
	defer cancel()
	models, err := lister.ListModels(ctx)
	if err != nil {
		if c.baseCtx.Err() == nil {
			slog.Warn("model discovery failed", "agent", agentID, "err", err)
		}
	}
	c.modelDiscoveryMu.Lock()
	entry := c.modelDiscovery[agentID]
	if entry != nil {
		entry.refreshing = false
		entry.lastAttempt = time.Now()
		if err == nil {
			entry.models = mergeModelChoices(nil, models)
		}
	}
	c.modelDiscoveryMu.Unlock()
}
