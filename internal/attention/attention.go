// Package attention derives which sessions and projects need the user, from
// state the daemon already keeps. Derive is pure so it can be tested without a
// database.
package attention

import (
	"slices"
	"time"

	"github.com/stuart/reeve/internal/store"
)

// Reason says why a session or project needs attention.
type Reason string

const (
	// PendingMerge: a merge is queued for the user's approval.
	PendingMerge Reason = "pending_merge"
	// RunFailed: the latest turn failed, or a worker it started failed
	// after the turn had ended, so no agent has reported it.
	RunFailed Reason = "run_failed"
	// RateLimited: the orchestrator's quota pool is rate limited or used up.
	RateLimited Reason = "rate_limited"
	// DraftMemory: worker memory entries wait for promotion (projects only).
	DraftMemory Reason = "draft_memory"
	// DecisionOpen: an agent asked the user a question that has no answer yet.
	DecisionOpen Reason = "decision_open"
	// PRReady: a watched pull request's checks all passed.
	PRReady Reason = "pr_ready"
)

// order fixes the order reasons are listed in.
var order = []Reason{DecisionOpen, PendingMerge, PRReady, RunFailed, RateLimited, DraftMemory}

// State is the overview bucket a session sits in. Projects carry no state.
type State string

const (
	// StateWaitingOnYou: the session cannot move on without the user.
	StateWaitingOnYou State = "waiting_on_you"
	// StateReadyForReview: work is finished and waits for the user's review.
	StateReadyForReview State = "ready_for_review"
	// StateWorking: an orchestrator or worker run is queued or running.
	StateWorking State = "working"
	// StateResolved: the user marked the session as needing nothing more.
	StateResolved State = "resolved"
	// StateSnoozed: the user put the session aside until a time; it needs
	// nothing until then, whatever its reasons.
	StateSnoozed State = "snoozed"
	// StateIdle: none of the above.
	StateIdle State = "idle"
)

// Status is the attention state of one session or project.
type Status struct {
	NeedsAttention bool     `json:"needs_attention"`
	Reasons        []Reason `json:"reasons"`
	// State is set for sessions only.
	State State `json:"state,omitempty"`
}

// Snapshot is the attention state of every session and project, keyed by ID.
type Snapshot struct {
	Sessions map[string]Status `json:"sessions"`
	Projects map[string]Status `json:"projects"`
}

// Equal reports whether two snapshots flag the same reasons.
func (s Snapshot) Equal(o Snapshot) bool {
	return equalStatuses(s.Sessions, o.Sessions) && equalStatuses(s.Projects, o.Projects)
}

func equalStatuses(a, b map[string]Status) bool {
	if len(a) != len(b) {
		return false
	}
	for id, st := range a {
		other, ok := b[id]
		if !ok || st.State != other.State || !slices.Equal(st.Reasons, other.Reasons) {
			return false
		}
	}
	return true
}

// Inputs is the state attention is derived from.
type Inputs struct {
	Sessions      []*store.Session
	Runs          []*store.Run
	PendingMerges []*store.PendingMerge
	// DraftMemory counts draft memory entries per project ID.
	DraftMemory map[string]int
	// AgentPools maps an orchestrator agent ID to its quota pool.
	AgentPools map[string]string
	// BlockedPools holds the pools that are rate limited or exhausted.
	BlockedPools map[string]bool
	// OpenDecisions counts unanswered decisions per session ID.
	OpenDecisions map[string]int
	// ReadyPRs holds the session IDs whose watched pull request is green.
	ReadyPRs map[string]bool
	// Now decides which snoozes have ended; zero means time.Now().
	Now time.Time
}

// Derive computes the attention snapshot.
func Derive(in Inputs) Snapshot {
	sessionReasons := map[string]map[Reason]bool{}
	projectReasons := map[string]map[Reason]bool{}
	add := func(m map[string]map[Reason]bool, id string, r Reason) {
		if m[id] == nil {
			m[id] = map[Reason]bool{}
		}
		m[id][r] = true
	}

	sessionProject := map[string]string{}
	for _, s := range in.Sessions {
		sessionProject[s.ID] = s.ProjectID
		sessionReasons[s.ID] = map[Reason]bool{}
		if projectReasons[s.ProjectID] == nil {
			projectReasons[s.ProjectID] = map[Reason]bool{}
		}
		if pool := in.AgentPools[s.OrchestratorAgent]; pool != "" && in.BlockedPools[pool] {
			add(sessionReasons, s.ID, RateLimited)
		}
	}

	runSession := map[string]string{}
	runsBySession := map[string][]*store.Run{}
	for _, r := range in.Runs {
		runSession[r.ID] = r.SessionID
		runsBySession[r.SessionID] = append(runsBySession[r.SessionID], r)
	}
	for sessionID, runs := range runsBySession {
		if _, known := sessionProject[sessionID]; known && latestTurnFailed(runs) {
			add(sessionReasons, sessionID, RunFailed)
		}
	}

	for _, m := range in.PendingMerges {
		if m.Status != "" && m.Status != "pending" {
			continue
		}
		if sid, ok := runSession[m.RunID]; ok && m.RunID != "" {
			if _, known := sessionProject[sid]; known {
				add(sessionReasons, sid, PendingMerge)
				continue
			}
		}
		add(projectReasons, m.ProjectID, PendingMerge)
	}

	for sessionID, n := range in.OpenDecisions {
		if _, known := sessionProject[sessionID]; known && n > 0 {
			add(sessionReasons, sessionID, DecisionOpen)
		}
	}

	for sessionID, ready := range in.ReadyPRs {
		if _, known := sessionProject[sessionID]; known && ready {
			add(sessionReasons, sessionID, PRReady)
		}
	}

	for projectID, n := range in.DraftMemory {
		if n > 0 {
			add(projectReasons, projectID, DraftMemory)
		}
	}

	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	snoozed := map[string]bool{}
	for _, s := range in.Sessions {
		if s.SnoozedUntil != nil && now.Before(*s.SnoozedUntil) {
			snoozed[s.ID] = true
		}
	}

	for sid, rs := range sessionReasons {
		if snoozed[sid] {
			continue
		}
		for r := range rs {
			add(projectReasons, sessionProject[sid], r)
		}
	}

	sessions := toStatuses(sessionReasons)
	for _, sess := range in.Sessions {
		st := sessions[sess.ID]
		st.State = sessionState(st.Reasons, active(runsBySession[sess.ID]), sess.Resolved)
		if snoozed[sess.ID] {
			st.State, st.NeedsAttention = StateSnoozed, false
		}
		sessions[sess.ID] = st
	}
	return Snapshot{Sessions: sessions, Projects: toStatuses(projectReasons)}
}

// sessionState picks the overview bucket. The first match wins, so the user
// sees what needs them before what merely moves.
func sessionState(reasons []Reason, working, resolved bool) State {
	switch {
	case slices.Contains(reasons, DecisionOpen) || slices.Contains(reasons, RunFailed) || slices.Contains(reasons, RateLimited):
		return StateWaitingOnYou
	case slices.Contains(reasons, PendingMerge) || slices.Contains(reasons, PRReady):
		return StateReadyForReview
	case working:
		return StateWorking
	case resolved:
		return StateResolved
	default:
		return StateIdle
	}
}

// active reports whether any of the runs is queued or running.
func active(runs []*store.Run) bool {
	return slices.ContainsFunc(runs, func(r *store.Run) bool {
		return r.Status == store.RunQueued || r.Status == store.RunRunning
	})
}

// latestTurnFailed reports whether the session's latest orchestrator turn
// failed, or a worker it started failed after the turn ended.
func latestTurnFailed(runs []*store.Run) bool {
	var latest *store.Run
	for _, r := range runs {
		if r.Role == store.RoleOrchestrator && (latest == nil || !r.StartedAt.Before(latest.StartedAt)) {
			latest = r
		}
	}
	if latest == nil {
		return false
	}
	if latest.Status == store.RunFailed {
		return true
	}
	if latest.EndedAt == nil {
		return false
	}
	for _, r := range runs {
		if r.ParentRunID == latest.ID && r.Status == store.RunFailed && r.EndedAt != nil && r.EndedAt.After(*latest.EndedAt) {
			return true
		}
	}
	return false
}

func toStatuses(m map[string]map[Reason]bool) map[string]Status {
	out := make(map[string]Status, len(m))
	for id, rs := range m {
		reasons := []Reason{}
		for _, r := range order {
			if rs[r] {
				reasons = append(reasons, r)
			}
		}
		out[id] = Status{NeedsAttention: len(reasons) > 0, Reasons: reasons}
	}
	return out
}
