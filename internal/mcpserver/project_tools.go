package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProjectToolNames are the tools only a project coordinator gets.
var ProjectToolNames = []string{"project_list_sessions", "project_read_session", "project_start_session", "project_message_session"}

// registerProjectTools adds the tools a project coordinator uses to route
// work between the project's sessions.
func (s *Server) registerProjectTools(srv *mcp.Server, scope RunScope) {
	type emptyArgs struct{}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "project_list_sessions",
		Description: "List the project's work sessions with their state (waiting_on_you, ready_for_review, working, resolved, idle), progress and open decisions.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.ProjectSessions(ctx, scope)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type sessionArgs struct {
		SessionID string `json:"session_id" jsonschema:"ID of a work session in this project"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "project_read_session",
		Description: "Read one session: its state, progress checklist, open decisions and its last few turns.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sessionArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.ReadSession(ctx, scope, in.SessionID)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "project_start_session",
		Description: "Start a new work session for an ask that fits no existing session, and send its orchestrator the first message. Returns at once; the session reports back when its turn ends.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in StartSessionInput) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.StartProjectSession(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type messageArgs struct {
		SessionID string `json:"session_id" jsonschema:"ID of a work session in this project"`
		Message   string `json:"message" jsonschema:"What to tell the session's orchestrator"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "project_message_session",
		Description: "Send a message to an existing session's orchestrator, starting its next turn. Fails while the session is mid-turn; try again after it reports back.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in messageArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.MessageSession(ctx, scope, in.SessionID, in.Message)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})
}
