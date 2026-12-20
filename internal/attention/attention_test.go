package attention

import (
	"slices"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/store"
)

var t0 = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
func ended(min int) *time.Time {
	t := at(min)
	return &t
}

func session(id, project, agent string) *store.Session {
	return &store.Session{ID: id, ProjectID: project, OrchestratorAgent: agent}
}

func orchestratorRun(id, sessionID, status string, start int, end *time.Time) *store.Run {
	return &store.Run{ID: id, SessionID: sessionID, Role: store.RoleOrchestrator, Status: status, StartedAt: at(start), EndedAt: end}
}

func workerRun(id, sessionID, parent, status string, start int, end *time.Time) *store.Run {
	return &store.Run{ID: id, SessionID: sessionID, ParentRunID: parent, Role: store.RoleWorker, Status: status, StartedAt: at(start), EndedAt: end}
}

func reasons(s Status) []Reason { return s.Reasons }

func TestQuietSessionsNeedNoAttention(t *testing.T) {
	snap := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(1))},
	})
	if got := snap.Sessions["s1"]; got.NeedsAttention || len(got.Reasons) != 0 {
		t.Fatalf("session = %+v", got)
	}
	if got := snap.Projects["p1"]; got.NeedsAttention || got.Reasons == nil {
		t.Fatalf("project = %+v (reasons must be [] not nil)", got)
	}
}

func TestPendingMergeFlagsTheSessionWhoseRunQueuedIt(t *testing.T) {
	snap := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude"), session("s2", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(2)),
			workerRun("w1", "s1", "r1", store.RunCompleted, 1, ended(2)),
		},
		PendingMerges: []*store.PendingMerge{
			{ID: "m1", ProjectID: "p1", RunID: "w1", Status: "pending"},
			{ID: "m2", ProjectID: "p1", Status: "pending"},
		},
	})
	if got := reasons(snap.Sessions["s1"]); !slices.Equal(got, []Reason{PendingMerge}) {
		t.Fatalf("s1 reasons = %v", got)
	}
	if snap.Sessions["s2"].NeedsAttention {
		t.Fatalf("s2 = %+v", snap.Sessions["s2"])
	}
	// A merge with no known run still flags its project.
	if got := reasons(snap.Projects["p1"]); !slices.Equal(got, []Reason{PendingMerge}) || !snap.Projects["p1"].NeedsAttention {
		t.Fatalf("project = %+v", snap.Projects["p1"])
	}
}

func TestFailedLatestTurnFlagsUntilTheNextPrompt(t *testing.T) {
	failed := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunFailed, 0, ended(1))},
	})
	if got := reasons(failed.Sessions["s1"]); !slices.Equal(got, []Reason{RunFailed}) {
		t.Fatalf("failed turn reasons = %v", got)
	}

	retried := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunFailed, 0, ended(1)),
			orchestratorRun("r2", "s1", store.RunRunning, 2, nil),
		},
	})
	if retried.Sessions["s1"].NeedsAttention {
		t.Fatalf("a new prompt should clear the failure: %+v", retried.Sessions["s1"])
	}
}

func TestWorkerFailingAfterItsTurnEndedFlagsTheSession(t *testing.T) {
	// The orchestrator already returned, so nobody has seen this failure.
	late := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(2)),
			workerRun("w1", "s1", "r1", store.RunFailed, 1, ended(5)),
		},
	})
	if got := reasons(late.Sessions["s1"]); !slices.Equal(got, []Reason{RunFailed}) {
		t.Fatalf("late worker failure reasons = %v", got)
	}

	// A failure the orchestrator saw within its turn is its to report.
	handled := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(5)),
			workerRun("w1", "s1", "r1", store.RunFailed, 1, ended(2)),
		},
	})
	if handled.Sessions["s1"].NeedsAttention {
		t.Fatalf("handled failure = %+v", handled.Sessions["s1"])
	}
}

func TestBlockedPoolFlagsSessionsWhoseOrchestratorUsesIt(t *testing.T) {
	snap := Derive(Inputs{
		Sessions:     []*store.Session{session("s1", "p1", "claude"), session("s2", "p1", "codex")},
		AgentPools:   map[string]string{"claude": "claude-sub", "codex": "codex-sub"},
		BlockedPools: map[string]bool{"claude-sub": true},
	})
	if got := reasons(snap.Sessions["s1"]); !slices.Equal(got, []Reason{RateLimited}) {
		t.Fatalf("s1 reasons = %v", got)
	}
	if snap.Sessions["s2"].NeedsAttention {
		t.Fatalf("s2 = %+v", snap.Sessions["s2"])
	}
}

func TestDraftMemoryFlagsTheProjectOnly(t *testing.T) {
	snap := Derive(Inputs{
		Sessions:    []*store.Session{session("s1", "p1", "claude")},
		DraftMemory: map[string]int{"p1": 2, "p2": 0},
	})
	if snap.Sessions["s1"].NeedsAttention {
		t.Fatalf("session = %+v", snap.Sessions["s1"])
	}
	if got := reasons(snap.Projects["p1"]); !slices.Equal(got, []Reason{DraftMemory}) {
		t.Fatalf("p1 reasons = %v", got)
	}
	if _, ok := snap.Projects["p2"]; ok {
		t.Fatalf("p2 has no sessions or reasons and should be absent: %+v", snap.Projects)
	}
}

func TestProjectCombinesSessionReasonsInStableOrder(t *testing.T) {
	snap := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude"), session("s2", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunFailed, 0, ended(1)),
			orchestratorRun("r2", "s2", store.RunCompleted, 0, ended(1)),
			workerRun("w2", "s2", "r2", store.RunCompleted, 0, ended(1)),
		},
		PendingMerges: []*store.PendingMerge{{ID: "m", ProjectID: "p1", RunID: "w2", Status: "pending"}},
		DraftMemory:   map[string]int{"p1": 1},
		AgentPools:    map[string]string{"claude": "claude-sub"},
		BlockedPools:  map[string]bool{"claude-sub": true},
	})
	want := []Reason{PendingMerge, RunFailed, RateLimited, DraftMemory}
	if got := reasons(snap.Projects["p1"]); !slices.Equal(got, want) {
		t.Fatalf("project reasons = %v, want %v", got, want)
	}
	if got := reasons(snap.Sessions["s1"]); !slices.Equal(got, []Reason{RunFailed, RateLimited}) {
		t.Fatalf("s1 reasons = %v", got)
	}
}

func TestSnapshotEqual(t *testing.T) {
	a := Derive(Inputs{Sessions: []*store.Session{session("s1", "p1", "claude")}, DraftMemory: map[string]int{"p1": 1}})
	b := Derive(Inputs{Sessions: []*store.Session{session("s1", "p1", "claude")}, DraftMemory: map[string]int{"p1": 3}})
	c := Derive(Inputs{Sessions: []*store.Session{session("s1", "p1", "claude")}})
	if !a.Equal(b) || a.Equal(c) {
		t.Fatal("Equal should compare reasons only")
	}
}

func TestLatestTurnTieBreaksOnTheLaterRun(t *testing.T) {
	// Runs come ordered by start time, so with identical timestamps the
	// later entry is the later turn.
	recovered := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunFailed, 0, ended(1)),
			orchestratorRun("r2", "s1", store.RunCompleted, 0, ended(1)),
		},
	})
	if recovered.Sessions["s1"].NeedsAttention {
		t.Fatalf("recovered = %+v", recovered.Sessions["s1"])
	}
	failed := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs: []*store.Run{
			orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(1)),
			orchestratorRun("r2", "s1", store.RunFailed, 0, ended(1)),
		},
	})
	if got := reasons(failed.Sessions["s1"]); !slices.Equal(got, []Reason{RunFailed}) {
		t.Fatalf("failed reasons = %v", got)
	}
}

func TestResolvedMergesAreIgnored(t *testing.T) {
	snap := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		PendingMerges: []*store.PendingMerge{
			{ID: "m1", ProjectID: "p1", Status: "approved"},
			{ID: "m2", ProjectID: "p1", Status: "rejected"},
		},
	})
	if snap.Projects["p1"].NeedsAttention {
		t.Fatalf("project = %+v", snap.Projects["p1"])
	}
	// An empty status is treated as pending.
	snap = Derive(Inputs{PendingMerges: []*store.PendingMerge{{ID: "m3", ProjectID: "p1"}}})
	if !snap.Projects["p1"].NeedsAttention {
		t.Fatalf("project = %+v", snap.Projects["p1"])
	}
}

func TestGreenPullRequestMakesTheSessionReadyForReview(t *testing.T) {
	in := Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude"), session("s2", "p1", "claude")},
		ReadyPRs: map[string]bool{"s1": true, "unknown": true},
	}
	snap := Derive(in)
	got := snap.Sessions["s1"]
	if !got.NeedsAttention || !slices.Equal(got.Reasons, []Reason{PRReady}) || got.State != StateReadyForReview {
		t.Fatalf("s1 = %+v", got)
	}
	if snap.Sessions["s2"].NeedsAttention {
		t.Fatalf("s2 = %+v", snap.Sessions["s2"])
	}
	// A failure still comes first.
	in.OpenDecisions = map[string]int{"s1": 1}
	if got := Derive(in).Sessions["s1"]; got.State != StateWaitingOnYou {
		t.Fatalf("with a decision open: %+v", got)
	}
}

func TestSnoozedSessionsNeedNothingUntilTheSnoozeEnds(t *testing.T) {
	until := at(60)
	s1 := session("s1", "p1", "claude")
	s1.SnoozedUntil = &until
	in := Inputs{
		Now:           at(30),
		Sessions:      []*store.Session{s1},
		OpenDecisions: map[string]int{"s1": 1},
	}
	snap := Derive(in)
	if got := snap.Sessions["s1"]; got.NeedsAttention || got.State != StateSnoozed || !slices.Equal(got.Reasons, []Reason{DecisionOpen}) {
		t.Fatalf("snoozed session = %+v", got)
	}
	if got := snap.Projects["p1"]; got.NeedsAttention {
		t.Fatalf("project flagged by a snoozed session: %+v", got)
	}
	in.Now = at(61)
	if got := Derive(in).Sessions["s1"]; !got.NeedsAttention || got.State != StateWaitingOnYou {
		t.Fatalf("after the snooze = %+v", got)
	}
}
