package events

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func newTestBus(t *testing.T) (*Bus, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	proj, err := st.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, proj.ID, "t", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.GetWorkspaceByName(ctx, proj.ID, "main")
	if err != nil {
		ws, err = st.CreateWorkspace(ctx, &store.Workspace{ProjectID: proj.ID, Name: "main", Path: "/tmp/demo", Branch: "main", IsMain: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	run, err := st.CreateRun(ctx, &store.Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude", Role: store.RoleOrchestrator, Status: store.RunRunning, Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	return NewBus(st), st, run.ID
}

func TestBusSequencesBroadcastsAndEndRun(t *testing.T) {
	ctx := context.Background()
	bus, st, runID := newTestBus(t)
	id, ch := bus.Subscribe(16)
	defer bus.Unsubscribe(id)

	bus.PublishRunEvent(ctx, "s", runID, "text", map[string]any{"text": "one"})
	bus.PublishRunEvent(ctx, "s", runID, "text", map[string]any{"text": "two"})
	if e := <-ch; e.Seq != 1 || e.Type != "run.text" {
		t.Fatalf("unexpected first event %+v", e)
	}
	if e := <-ch; e.Seq != 2 {
		t.Fatalf("unexpected second seq %d", e.Seq)
	}

	bus.EndRun(runID)
	bus.mu.RLock()
	n := len(bus.runSeq)
	bus.mu.RUnlock()
	if n != 0 {
		t.Fatalf("EndRun left %d counters", n)
	}
	// A late event after EndRun continues from the persisted sequence.
	bus.PublishRunEvent(ctx, "s", runID, "status", map[string]any{"status": "cancelled"})
	if e := <-ch; e.Seq != 3 {
		t.Fatalf("expected seq 3 after EndRun, got %d", e.Seq)
	}
	evs, err := st.ListRunEvents(ctx, runID, 0)
	if err != nil || len(evs) != 3 {
		t.Fatalf("expected 3 persisted events, got %d (%v)", len(evs), err)
	}
}

func TestBusRedactsSecrets(t *testing.T) {
	ctx := context.Background()
	bus, st, runID := newTestBus(t)
	id, ch := bus.Subscribe(4)
	defer bus.Unsubscribe(id)

	secret := "sk-ant-" + strings.Repeat("a", 40)
	bus.PublishRunEvent(ctx, "s", runID, "tool_call", map[string]any{"args": "export KEY=" + secret})

	e := <-ch
	b, _ := json.Marshal(e.Payload)
	if strings.Contains(string(b), secret) || !strings.Contains(string(b), redactedMarker) {
		t.Fatalf("secret not redacted in broadcast: %s", b)
	}
	evs, _ := st.ListRunEvents(ctx, runID, 0)
	if len(evs) != 1 || strings.Contains(evs[0].PayloadJSON, secret) {
		t.Fatalf("secret not redacted in store: %+v", evs)
	}

	// Cross-field PEM markers must produce valid JSON, and Reeve tokens must be redacted.
	mcpTok := "tok_" + strings.Repeat("a", 32)
	bus.PublishRunEvent(ctx, "s", runID, "tool_call", map[string]any{
		"a": "-----BEGIN RSA PRIVATE KEY-----\npartial",
		"b": "end -----END RSA PRIVATE KEY-----",
		"c": "http://127.0.0.1:7420/mcp/" + mcpTok,
	})
	e2 := <-ch
	raw2, err := json.Marshal(e2.Payload)
	if err != nil {
		t.Fatalf("redacted payload failed to marshal: %v", err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(raw2, &decoded); err != nil {
		t.Fatalf("redacted payload is invalid JSON: %v (%s)", err, raw2)
	}
	if decoded["a"] != redactedMarker || strings.Contains(decoded["c"], mcpTok) {
		t.Fatalf("unexpected redaction result: %+v", decoded)
	}
}

func TestBusConcurrentPublishSubscribe(t *testing.T) {
	ctx := context.Background()
	bus, _, runID := newTestBus(t)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				bus.PublishRunEvent(ctx, "s", runID, "text", j)
				bus.Publish("quota.updated", "", j)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				id, _ := bus.Subscribe(1)
				bus.Unsubscribe(id)
			}
		}()
	}
	wg.Wait()
	bus.mu.RLock()
	seq := bus.runSeq[runID]
	bus.mu.RUnlock()
	if seq != 200 {
		t.Fatalf("expected 200 sequenced events, got %d", seq)
	}
}
