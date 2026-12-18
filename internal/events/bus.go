package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/stuart/reeve/internal/store"
)

type Envelope struct {
	Type      string    `json:"type"`
	SessionID string    `json:"session_id,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	Seq       int       `json:"seq,omitempty"`
	Payload   any       `json:"payload"`
	Timestamp time.Time `json:"timestamp"`
}

type Bus struct {
	store *store.Store

	mu     sync.RWMutex
	subs   map[int]chan Envelope
	nextID int
	runSeq map[string]int
}

func NewBus(st *store.Store) *Bus {
	return &Bus{
		store:  st,
		subs:   make(map[int]chan Envelope),
		runSeq: make(map[string]int),
	}
}

func (b *Bus) Subscribe(buffer int) (int, <-chan Envelope) {
	if buffer <= 0 {
		buffer = 128
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	id := b.nextID
	b.nextID++
	ch := make(chan Envelope, buffer)
	b.subs[id] = ch
	return id, ch
}

func (b *Bus) Unsubscribe(id int) {
	b.mu.Lock()
	ch, ok := b.subs[id]
	if ok {
		delete(b.subs, id)
	}
	b.mu.Unlock()
	if ok {
		close(ch)
	}
}

// PublishRunEvent persists a run event to SQLite and broadcasts it to all live
// subscribers. Likely secrets (API keys, bearer tokens, private keys) are
// redacted from the payload before it is stored or streamed.
func (b *Bus) PublishRunEvent(ctx context.Context, sessionID, runID, kind string, payload any) {
	seq := b.nextSeq(ctx, runID)

	raw, err := json.Marshal(payload)
	if err != nil {
		slog.Warn("marshal run event", "run_id", runID, "kind", kind, "err", err)
		raw = []byte("null")
	}
	redactedBytes, changed := RedactJSON(raw)
	redacted := string(redactedBytes)
	var out any = payload
	if changed {
		out = json.RawMessage(redactedBytes)
	}
	if b.store != nil && runID != "" {
		if _, err := b.store.AppendRunEvent(ctx, runID, seq, kind, redacted); err != nil {
			slog.Warn("persist run event", "run_id", runID, "seq", seq, "kind", kind, "err", err)
		}
	}
	b.broadcast(Envelope{
		Type:      "run." + kind,
		SessionID: sessionID,
		RunID:     runID,
		Seq:       seq,
		Payload:   out,
		Timestamp: time.Now().UTC(),
	})
}

// nextSeq returns the next event sequence number for a run. Runs not tracked in
// memory (finished, or from before a restart) resume from the persisted maximum.
func (b *Bus) nextSeq(ctx context.Context, runID string) int {
	if runID == "" {
		return 0
	}
	b.mu.Lock()
	seq, ok := b.runSeq[runID]
	b.mu.Unlock()
	if !ok && b.store != nil && runID != "" {
		if persisted, err := b.store.MaxRunEventSeq(ctx, runID); err == nil {
			seq = persisted
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur, ok := b.runSeq[runID]; ok && cur > seq {
		seq = cur
	}
	seq++
	b.runSeq[runID] = seq
	return seq
}

// EndRun drops the in-memory sequence counter for a finished run so the map
// does not grow for the life of the process.
func (b *Bus) EndRun(runID string) {
	b.mu.Lock()
	delete(b.runSeq, runID)
	b.mu.Unlock()
}

// Publish broadcasts a non-run system event (quota update, workspace change, merge request).
func (b *Bus) Publish(eventType, sessionID string, payload any) {
	out := payload
	if raw, err := json.Marshal(payload); err == nil {
		if redacted, changed := RedactJSON(raw); changed {
			out = json.RawMessage(redacted)
		}
	}
	b.broadcast(Envelope{
		Type:      eventType,
		SessionID: sessionID,
		Payload:   out,
		Timestamp: time.Now().UTC(),
	})
}

func (b *Bus) broadcast(env Envelope) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subs {
		select {
		case ch <- env:
		default:
			// Drop for slow consumers rather than stalling agent execution.
		}
	}
}
