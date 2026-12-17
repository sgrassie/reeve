package adapter

import (
	"context"
	"fmt"
	"sync"
)

// MockHandler lets deterministic tests script exact agent behaviour, file edits,
// MCP calls, token usage, and rate-limit events without spawning real CLIs.
type MockHandler func(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error)

type MockAdapter struct {
	id      string
	pool    string
	mu      sync.RWMutex
	handler MockHandler
}

func NewMock(id, pool string, handler MockHandler) *MockAdapter {
	return &MockAdapter{id: id, pool: pool, handler: handler}
}

func (m *MockAdapter) SetHandler(h MockHandler) {
	m.mu.Lock()
	m.handler = h
	m.mu.Unlock()
}

func (m *MockAdapter) ID() string   { return m.id }
func (m *MockAdapter) Pool() string { return m.pool }
func (m *MockAdapter) Health(_ context.Context) HealthStatus {
	return HealthStatus{
		AgentID:   m.id,
		Pool:      m.pool,
		Installed: true,
		Binary:    "mock://" + m.id,
	}
}

func (m *MockAdapter) Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error) {
	m.mu.RLock()
	h := m.handler
	m.mu.RUnlock()
	if h != nil {
		return h(ctx, req, emit)
	}
	msg := fmt.Sprintf("[%s] handled: %s", m.id, req.Prompt)
	if emit != nil {
		emit(StreamEvent{Kind: "text", Text: msg})
	}
	return &RunResult{
		ExternalID:  "mock-ext-" + req.RunID,
		FinalOutput: msg,
		Usage:       UsageDelta{InputTokens: 100, OutputTokens: 50},
	}, nil
}
