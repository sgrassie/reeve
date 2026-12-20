package store

import (
	"context"
	"errors"
	"testing"
)

func TestProjectSessionIsOnePerProject(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")

	if _, err := st.GetProjectSession(ctx, proj.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("before creation: err = %v", err)
	}
	sess, err := st.CreateSession(ctx, proj.ID, "Project chat", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionKind(ctx, sess.ID, SessionKindProject); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetProjectSession(ctx, proj.ID)
	if err != nil || got.ID != sess.ID || got.Kind != SessionKindProject {
		t.Fatalf("project session = %+v, %v", got, err)
	}
	listed, _ := st.ListSessions(ctx, proj.ID)
	if len(listed) != 1 || listed[0].Kind != SessionKindProject {
		t.Fatalf("listed = %+v", listed)
	}
	other, _ := st.CreateSession(ctx, proj.ID, "Second", "claude", "")
	if err := st.SetSessionKind(ctx, other.ID, SessionKindProject); !errors.Is(err, ErrConflict) {
		t.Fatalf("second project session: err = %v, want ErrConflict", err)
	}
}

func TestSessionReportsQueueUntilDelivered(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "Fix login", "claude", "")

	first, err := st.CreateReport(ctx, &SessionReport{ProjectID: proj.ID, SessionID: sess.ID, Kind: ReportTurnFinished, RunID: "run_1", Summary: "Fixed the redirect."})
	if err != nil || first.ID == "" || first.SessionTitle != "Fix login" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if _, err := st.CreateReport(ctx, &SessionReport{ProjectID: proj.ID, SessionID: sess.ID, Kind: "weird", Summary: "x"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	second, _ := st.CreateReport(ctx, &SessionReport{ProjectID: proj.ID, SessionID: sess.ID, Kind: ReportDecisionOpened, Summary: "Which database?"})

	pending, err := st.ListReports(ctx, ReportFilter{ProjectID: proj.ID, Undelivered: true})
	if err != nil || len(pending) != 2 || pending[0].ID != first.ID {
		t.Fatalf("pending (oldest first) = %+v, %v", pending, err)
	}
	if err := st.MarkReportsDelivered(ctx, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	pending, _ = st.ListReports(ctx, ReportFilter{ProjectID: proj.ID, Undelivered: true})
	if len(pending) != 1 || pending[0].ID != second.ID {
		t.Fatalf("after delivery = %+v", pending)
	}
	all, _ := st.ListReports(ctx, ReportFilter{ProjectID: proj.ID, Limit: 1})
	if len(all) != 1 || all[0].ID != second.ID || all[0].DeliveredAt != nil {
		t.Fatalf("latest one = %+v", all)
	}
	all, _ = st.ListReports(ctx, ReportFilter{ProjectID: proj.ID})
	if len(all) != 2 || all[0].DeliveredAt == nil {
		t.Fatalf("all = %+v", all)
	}
}
