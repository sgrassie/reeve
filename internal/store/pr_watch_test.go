package store

import (
	"context"
	"errors"
	"testing"
)

func TestProjectPRWatchingIsOffUntilTurnedOn(t *testing.T) {
	ctx := context.Background()
	st, _ := Open(":memory:")
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	if proj.WatchPRs {
		t.Fatal("watching on by default")
	}
	if err := st.SetProjectWatchPRs(ctx, proj.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetProject(ctx, proj.ID); !got.WatchPRs {
		t.Fatal("not turned on")
	}
	if listed, _ := st.ListProjects(ctx); !listed[0].WatchPRs {
		t.Fatal("list lost the flag")
	}
	if err := st.SetProjectWatchPRs(ctx, "proj_missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
}

func TestPRWatchesPersistTheirState(t *testing.T) {
	ctx := context.Background()
	st, _ := Open(":memory:")
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "Fix login", "claude", "")

	w, created, err := st.AddPRWatch(ctx, &PRWatch{SessionID: sess.ID, Owner: "acme", Repo: "app", Number: 12})
	if err != nil || !created || w.ID == "" || w.ProjectID != proj.ID || !w.Active || w.URL != "https://github.com/acme/app/pull/12" {
		t.Fatalf("added = %+v, %v, %v", w, created, err)
	}
	again, created, err := st.AddPRWatch(ctx, &PRWatch{SessionID: sess.ID, Owner: "acme", Repo: "app", Number: 12})
	if err != nil || created || again.ID != w.ID {
		t.Fatalf("duplicate = %+v, %v, %v", again, created, err)
	}

	w.StateJSON = `{"started":true}`
	w.Ready = true
	w.LastError = "boom"
	if err := st.UpdatePRWatch(ctx, w); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListPRWatches(ctx, PRWatchFilter{SessionID: sess.ID})
	if err != nil || len(got) != 1 || got[0].StateJSON != `{"started":true}` || !got[0].Ready || got[0].LastError != "boom" {
		t.Fatalf("listed = %+v, %v", got, err)
	}
	ready, _ := st.ReadyPRSessions(ctx)
	if !ready[sess.ID] {
		t.Fatalf("ready sessions = %v", ready)
	}

	w.Active = false
	_ = st.UpdatePRWatch(ctx, w)
	if active, _ := st.ListPRWatches(ctx, PRWatchFilter{ActiveOnly: true}); len(active) != 0 {
		t.Fatalf("inactive listed as active: %+v", active)
	}
	if ready, _ := st.ReadyPRSessions(ctx); ready[sess.ID] {
		t.Fatal("inactive watch still counts as ready")
	}
	// Re-adding a stopped watch starts it again.
	if again, created, _ := st.AddPRWatch(ctx, &PRWatch{SessionID: sess.ID, Owner: "acme", Repo: "app", Number: 12}); !created || !again.Active {
		t.Fatalf("re-added = %+v, %v", again, created)
	}
	if _, err := st.GetPRWatch(ctx, "prw_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
