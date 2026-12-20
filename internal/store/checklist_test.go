package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestChecklistValidate(t *testing.T) {
	ok := func() *Checklist {
		return &Checklist{SessionID: "s", Title: "Fix login", Steps: []ChecklistStep{
			{Text: "Reproduce", Status: StepDone}, {Text: "Fix", Status: StepActive}, {Text: "Test", Status: StepPending},
		}}
	}
	if err := ok().Validate(); err != nil {
		t.Fatalf("valid checklist: %v", err)
	}
	cases := map[string]func(c *Checklist){
		"no steps":       func(c *Checklist) { c.Steps = nil },
		"blank step":     func(c *Checklist) { c.Steps[0].Text = " " },
		"unknown status": func(c *Checklist) { c.Steps[1].Status = "skipped" },
		"too many steps": func(c *Checklist) {
			for len(c.Steps) <= MaxChecklistSteps {
				c.Steps = append(c.Steps, ChecklistStep{Text: "more", Status: StepPending})
			}
		},
		"long title": func(c *Checklist) { c.Title = strings.Repeat("x", 201) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := ok()
			mutate(c)
			if err := c.Validate(); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestChecklistProgress(t *testing.T) {
	c := &Checklist{Steps: []ChecklistStep{
		{Text: "a", Status: StepDone}, {Text: "b", Status: StepActive}, {Text: "c", Status: StepPending},
	}}
	done, total := c.Progress()
	if done != 1 || total != 3 {
		t.Fatalf("progress = %d/%d", done, total)
	}
	if got := c.Current(); got != "b" {
		t.Fatalf("current = %q", got)
	}
	if got := (&Checklist{Steps: []ChecklistStep{{Text: "a", Status: StepDone}}}).Current(); got != "" {
		t.Fatalf("finished current = %q", got)
	}
}

func TestChecklistReplacesThePreviousOne(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	proj, _ := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	sess, _ := s.CreateSession(ctx, proj.ID, "chat", "claude", "")

	if _, err := s.GetChecklist(ctx, sess.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no checklist err = %v", err)
	}
	first := &Checklist{SessionID: sess.ID, RunID: "run_1", AgentID: "claude", Title: "Plan", Steps: []ChecklistStep{{Text: "a", Status: StepActive}}}
	if _, err := s.PutChecklist(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := &Checklist{SessionID: sess.ID, RunID: "run_2", AgentID: "codex", Title: "Build", Steps: []ChecklistStep{
		{Text: "a", Status: StepDone}, {Text: "b", Status: StepActive},
	}}
	saved, err := s.PutChecklist(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if saved.UpdatedAt.IsZero() {
		t.Fatal("updated_at not set")
	}
	got, err := s.GetChecklist(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Build" || got.RunID != "run_2" || got.AgentID != "codex" || len(got.Steps) != 2 || got.Steps[1].Status != StepActive {
		t.Fatalf("checklist = %+v", got)
	}
	if _, err := s.PutChecklist(ctx, &Checklist{SessionID: sess.ID}); err == nil {
		t.Fatal("invalid checklist stored")
	}
}
