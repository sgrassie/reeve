package coordinator

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/notify"
	"github.com/stuart/reeve/internal/store"
)

// Attention derives which sessions and projects need the user now.
func (c *Coordinator) Attention(ctx context.Context) (attention.Snapshot, error) {
	in := attention.Inputs{
		DraftMemory:  map[string]int{},
		AgentPools:   map[string]string{},
		BlockedPools: map[string]bool{},
	}
	projects, err := c.store.ListProjects(ctx)
	if err != nil {
		return attention.Snapshot{}, err
	}
	for _, p := range projects {
		sessions, err := c.store.ListSessions(ctx, p.ID)
		if err != nil {
			return attention.Snapshot{}, err
		}
		in.Sessions = append(in.Sessions, sessions...)
		for _, s := range sessions {
			runs, err := c.store.ListRunMetaBySession(ctx, s.ID)
			if err != nil {
				return attention.Snapshot{}, err
			}
			in.Runs = append(in.Runs, runs...)
		}
		drafts, err := c.store.ListMemory(ctx, p.ID, "", "", store.MemoryStatusDraft, 1)
		if err != nil {
			return attention.Snapshot{}, err
		}
		in.DraftMemory[p.ID] = len(drafts)
	}
	open, err := c.store.ListDecisions(ctx, store.DecisionFilter{Status: store.DecisionOpen})
	if err != nil {
		return attention.Snapshot{}, err
	}
	in.OpenDecisions = map[string]int{}
	for _, d := range open {
		in.OpenDecisions[d.SessionID]++
	}
	if in.ReadyPRs, err = c.store.ReadyPRSessions(ctx); err != nil {
		return attention.Snapshot{}, err
	}
	if in.PendingMerges, err = c.store.ListPendingMerges(ctx, "", "pending"); err != nil {
		return attention.Snapshot{}, err
	}
	for id, ac := range c.cfg.Agents {
		in.AgentPools[id] = ac.Pool
	}
	statuses, err := c.quota.Summary(ctx)
	if err != nil {
		return attention.Snapshot{}, err
	}
	for _, st := range statuses {
		if _, exhausted, _ := routingQuotaPressure(st.Pool.ID, c.cfg.Pools[st.Pool.ID], st); exhausted {
			in.BlockedPools[st.Pool.ID] = true
		}
	}
	return attention.Derive(in), nil
}

// defaultAttentionRefresh is the periodic recompute interval used when the
// caller passes a non-positive one, so time-based changes (quota windows
// resetting) are still picked up.
const defaultAttentionRefresh = 30 * time.Second

// attentionTrigger reports whether an event can change attention state.
func attentionTrigger(eventType string) bool {
	return eventType == "run.status" || eventType == "quota.updated" || eventType == "workspace.merged" ||
		strings.HasPrefix(eventType, "merge.") || strings.HasPrefix(eventType, "memory.") || strings.HasPrefix(eventType, "session.") || strings.HasPrefix(eventType, "decision.") || strings.HasPrefix(eventType, "pr.") || strings.HasPrefix(eventType, "project.")
}

// StartAttentionWatcher recomputes attention after relevant events (waiting
// debounce for a burst to settle) and every refresh, and publishes
// "attention.changed" with the full snapshot whenever it changes. It stops
// when ctx is cancelled.
func (c *Coordinator) StartAttentionWatcher(ctx context.Context, debounce, refresh time.Duration) {
	if refresh <= 0 {
		refresh = defaultAttentionRefresh
	}
	if debounce < 0 {
		debounce = 0
	}
	subID, ch := c.bus.Subscribe(256)
	go func() {
		defer c.bus.Unsubscribe(subID)
		var last attention.Snapshot
		haveLast := false
		recompute := func() {
			snap, err := c.Attention(ctx)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("derive attention", "err", err)
				}
				return
			}
			if haveLast && snap.Equal(last) {
				return
			}
			// The first snapshot is the state at startup, not news.
			if haveLast {
				c.notifyTransitions(ctx, notify.Transitions(last, snap))
			}
			last, haveLast = snap, true
			c.bus.Publish("attention.changed", "", snap)
		}
		recompute()

		ticker := time.NewTicker(refresh)
		defer ticker.Stop()
		var pending <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case env, open := <-ch:
				if !open {
					return
				}
				if pending == nil && attentionTrigger(env.Type) {
					pending = time.After(debounce)
				}
			case <-pending:
				pending = nil
				recompute()
			case <-ticker.C:
				recompute()
			}
		}
	}()
}

// SetNotifier sets where the attention watcher sends notifications; nil
// turns them off.
func (c *Coordinator) SetNotifier(n notify.Notifier) {
	c.mu.Lock()
	c.notifier = n
	c.mu.Unlock()
}

// notifyTransitions names each session and sends its notification in the
// background, so a slow command or webhook never holds up the watcher.
func (c *Coordinator) notifyTransitions(ctx context.Context, evs []notify.Event) {
	c.mu.RLock()
	n := c.notifier
	c.mu.RUnlock()
	if n == nil || len(evs) == 0 {
		return
	}
	for i := range evs {
		if sess, err := c.store.GetSession(ctx, evs[i].SessionID); err == nil {
			evs[i].Title, evs[i].ProjectID = sess.Title, sess.ProjectID
		}
	}
	go func() {
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		for _, e := range evs {
			if err := n.Notify(sendCtx, e); err != nil {
				slog.Warn("send notification", "session", e.SessionID, "err", err)
			}
		}
	}()
}
