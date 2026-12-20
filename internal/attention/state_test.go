package attention

import (
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func TestSessionState(t *testing.T) {
	resolved := session("s1", "p1", "claude")
	resolved.Resolved = true

	cases := []struct {
		name   string
		in     Inputs
		expect State
	}{
		{
			name:   "no runs is idle",
			in:     Inputs{Sessions: []*store.Session{session("s1", "p1", "claude")}},
			expect: StateIdle,
		},
		{
			name: "finished turn is idle",
			in: Inputs{
				Sessions: []*store.Session{session("s1", "p1", "claude")},
				Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(1))},
			},
			expect: StateIdle,
		},
		{
			name: "running orchestrator is working",
			in: Inputs{
				Sessions: []*store.Session{session("s1", "p1", "claude")},
				Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunRunning, 0, nil)},
			},
			expect: StateWorking,
		},
		{
			name: "queued worker is working",
			in: Inputs{
				Sessions: []*store.Session{session("s1", "p1", "claude")},
				Runs: []*store.Run{
					orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(1)),
					workerRun("w1", "s1", "r1", store.RunQueued, 1, nil),
				},
			},
			expect: StateWorking,
		},
		{
			name: "pending merge is ready for review",
			in: Inputs{
				Sessions:      []*store.Session{session("s1", "p1", "claude")},
				Runs:          []*store.Run{orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(1))},
				PendingMerges: []*store.PendingMerge{{ID: "m1", ProjectID: "p1", RunID: "r1", Status: "pending"}},
			},
			expect: StateReadyForReview,
		},
		{
			name: "failed turn is waiting on you",
			in: Inputs{
				Sessions: []*store.Session{session("s1", "p1", "claude")},
				Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunFailed, 0, ended(1))},
			},
			expect: StateWaitingOnYou,
		},
		{
			name: "rate limit is waiting on you",
			in: Inputs{
				Sessions:     []*store.Session{session("s1", "p1", "claude")},
				AgentPools:   map[string]string{"claude": "claude-sub"},
				BlockedPools: map[string]bool{"claude-sub": true},
			},
			expect: StateWaitingOnYou,
		},
		{
			name: "waiting on you beats ready for review and working",
			in: Inputs{
				Sessions: []*store.Session{session("s1", "p1", "claude")},
				Runs: []*store.Run{
					orchestratorRun("r1", "s1", store.RunFailed, 0, ended(1)),
					workerRun("w1", "s1", "r1", store.RunRunning, 0, nil),
				},
				PendingMerges: []*store.PendingMerge{{ID: "m1", ProjectID: "p1", RunID: "w1", Status: "pending"}},
			},
			expect: StateWaitingOnYou,
		},
		{
			name: "ready for review beats working",
			in: Inputs{
				Sessions: []*store.Session{session("s1", "p1", "claude")},
				Runs: []*store.Run{
					orchestratorRun("r1", "s1", store.RunRunning, 0, nil),
					workerRun("w1", "s1", "r1", store.RunCompleted, 0, ended(1)),
				},
				PendingMerges: []*store.PendingMerge{{ID: "m1", ProjectID: "p1", RunID: "w1", Status: "pending"}},
			},
			expect: StateReadyForReview,
		},
		{
			name: "resolved quiet session is resolved",
			in: Inputs{
				Sessions: []*store.Session{resolved},
				Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunCompleted, 0, ended(1))},
			},
			expect: StateResolved,
		},
		{
			name: "resolved session that runs again is working",
			in: Inputs{
				Sessions: []*store.Session{resolved},
				Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunRunning, 0, nil)},
			},
			expect: StateWorking,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Derive(tc.in).Sessions["s1"].State; got != tc.expect {
				t.Fatalf("state = %q, want %q", got, tc.expect)
			}
		})
	}
}

func TestProjectsCarryNoState(t *testing.T) {
	snap := Derive(Inputs{Sessions: []*store.Session{session("s1", "p1", "claude")}})
	if got := snap.Projects["p1"].State; got != "" {
		t.Fatalf("project state = %q, want empty", got)
	}
}

func TestSnapshotsDifferWhenOnlyStateChanges(t *testing.T) {
	idle := Derive(Inputs{Sessions: []*store.Session{session("s1", "p1", "claude")}})
	working := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunRunning, 0, nil)},
	})
	if idle.Equal(working) {
		t.Fatal("snapshots with different states compare equal")
	}
}

func TestOpenDecisionPutsTheSessionWaitingOnYou(t *testing.T) {
	snap := Derive(Inputs{
		Sessions: []*store.Session{session("s1", "p1", "claude")},
		Runs:     []*store.Run{orchestratorRun("r1", "s1", store.RunRunning, 0, nil)},
		// A decision from a session that is not listed is ignored.
		OpenDecisions: map[string]int{"s1": 1, "gone": 2},
	})
	got := snap.Sessions["s1"]
	if got.State != StateWaitingOnYou || !got.NeedsAttention || len(got.Reasons) != 1 || got.Reasons[0] != DecisionOpen {
		t.Fatalf("session = %+v", got)
	}
	if p := snap.Projects["p1"]; len(p.Reasons) != 1 || p.Reasons[0] != DecisionOpen {
		t.Fatalf("project = %+v", p)
	}
	if _, ok := snap.Sessions["gone"]; ok {
		t.Fatal("unknown session listed")
	}
}
