package coordinator

import (
	"context"
	"log/slog"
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
	all := make([]string, 0, len(configured)+len(discovered))
	all = append(all, configured...)
	return adapter.DedupeModels(append(all, discovered...))
}

// agentModelChoices returns the picker choices for an agent: its configured
// choices, then any discovered models. It starts a background refresh when
// the agent's discovery cache is cold or stale.
func (c *Coordinator) agentModelChoices(a adapter.AgentAdapter, status adapter.HealthStatus) []string {
	settings := c.cfg.Agents[a.ID()]
	var discovered []string
	if status.Installed && !settings.DisableModelDiscovery {
		if lister, ok := a.(adapter.ModelLister); ok {
			discovered = c.discoveredModelChoices(a.ID(), lister)
		}
	}
	return mergeModelChoices(settings.ModelChoices, discovered)
}

// WarmModelDiscovery starts a background listing for every installed agent
// that supports discovery, so the first picker after start-up has its models.
// It does not wait for the listings to finish.
func (c *Coordinator) WarmModelDiscovery(ctx context.Context) {
	for _, a := range c.adapterList() {
		c.agentModelChoices(a, a.Health(ctx))
	}
}

// discoveredModelChoices returns the cached live list for agent and starts a
// background refresh when the cache is cold or stale. It never waits for the
// listing command to finish.
func (c *Coordinator) discoveredModelChoices(agentID string, lister adapter.ModelLister) []string {
	now := time.Now()
	c.modelDiscoveryMu.Lock()
	defer c.modelDiscoveryMu.Unlock()
	entry := c.modelDiscovery[agentID]
	if entry == nil {
		entry = &modelDiscoveryCache{}
		c.modelDiscovery[agentID] = entry
	}
	stale := entry.lastAttempt.IsZero() || now.Sub(entry.lastAttempt) >= c.modelDiscoveryTTL
	if stale && !entry.refreshing && !c.modelDiscoveryClosed {
		entry.refreshing = true
		c.discoveries.Add(1)
		go c.refreshModelChoices(agentID, lister)
	}
	if len(entry.models) == 0 {
		return nil
	}
	return append([]string(nil), entry.models...)
}

func (c *Coordinator) refreshModelChoices(agentID string, lister adapter.ModelLister) {
	defer c.discoveries.Done()
	ctx, cancel := context.WithTimeout(c.baseCtx, c.modelDiscoveryTimeout)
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
			entry.models = adapter.DedupeModels(models)
		}
	}
	c.modelDiscoveryMu.Unlock()
}
