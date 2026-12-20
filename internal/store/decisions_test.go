package store

import (
	"context"
	"errors"
	"testing"
)

func validDecision(projectID, sessionID string) *Decision {
	return &Decision{
		ProjectID: projectID,
		SessionID: sessionID,
		RunID:     "run_x",
		Role:      RoleOrchestrator,
		Question:  "Which database?",
		Options: []DecisionOption{
			{Label: "SQLite", Consequence: "Keep one static binary."},
			{Label: "Postgres", Consequence: "Needs a server."},
		},
		Recommended: 0,
		Reversible:  true,
	}
}

func TestDecisionValidate(t *testing.T) {
	cases := map[string]func(d *Decision){
		"empty question":        func(d *Decision) { d.Question = "  " },
		"one option":            func(d *Decision) { d.Options = d.Options[:1] },
		"five options":          func(d *Decision) { d.Options = append(d.Options, d.Options[0], d.Options[1], d.Options[0]) },
		"blank label":           func(d *Decision) { d.Options[1].Label = "" },
		"recommended too large": func(d *Decision) { d.Recommended = 2 },
		"recommended negative":  func(d *Decision) { d.Recommended = -1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			d := validDecision("p", "s")
			mutate(d)
			if err := d.Validate(); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
	if err := validDecision("p", "s").Validate(); err != nil {
		t.Fatalf("valid decision: %v", err)
	}
}

func TestDecisionLifecycle(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	proj, _ := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	sess, _ := s.CreateSession(ctx, proj.ID, "chat", "claude", "")

	d, err := s.CreateDecision(ctx, validDecision(proj.ID, sess.ID))
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == "" || d.Status != DecisionOpen || d.Chosen != nil || d.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", d)
	}

	open, err := s.ListDecisions(ctx, DecisionFilter{ProjectID: proj.ID, Status: DecisionOpen})
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].ID != d.ID || len(open[0].Options) != 2 || open[0].Options[1].Label != "Postgres" || !open[0].Reversible {
		t.Fatalf("open = %+v", open)
	}

	if _, err := s.AnswerDecision(ctx, d.ID, 2); err == nil {
		t.Fatal("answer with an out-of-range option should fail")
	}
	answered, err := s.AnswerDecision(ctx, d.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if answered.Status != DecisionAnswered || answered.Chosen == nil || *answered.Chosen != 1 || answered.AnsweredAt == nil || answered.DeliveredAt != nil {
		t.Fatalf("answered = %+v", answered)
	}
	if _, err := s.AnswerDecision(ctx, d.ID, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("second answer err = %v, want ErrConflict", err)
	}
	if _, err := s.AnswerDecision(ctx, "dec_missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing err = %v, want ErrNotFound", err)
	}

	pending, err := s.ListDecisions(ctx, DecisionFilter{SessionID: sess.ID, Undelivered: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != d.ID {
		t.Fatalf("undelivered = %+v", pending)
	}
	if err := s.MarkDecisionsDelivered(ctx, []string{d.ID}); err != nil {
		t.Fatal(err)
	}
	if pending, _ := s.ListDecisions(ctx, DecisionFilter{SessionID: sess.ID, Undelivered: true}); len(pending) != 0 {
		t.Fatalf("still undelivered = %+v", pending)
	}
	if open, _ := s.ListDecisions(ctx, DecisionFilter{ProjectID: proj.ID, Status: DecisionOpen}); len(open) != 0 {
		t.Fatalf("still open = %+v", open)
	}
}
