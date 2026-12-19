package coordinator

import (
	"context"

	"github.com/stuart/reeve/internal/adapter"
	"testing"
)

func TestFleetListsAgentsModelsAndQuotas(t *testing.T) {
	coord, _, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	fleet, err := coord.Fleet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Agents) == 0 {
		t.Fatal("expected agents in the fleet")
	}
	if fleet.Models == nil || fleet.Quotas == nil {
		t.Fatalf("models and quotas must be empty lists, not nil: %+v", fleet)
	}
	// ListAgents (the MCP control plane) returns the same typed value.
	info, err := coord.ListAgents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := info.(Fleet); !ok {
		t.Fatalf("ListAgents returned %T, want Fleet", info)
	}
}
