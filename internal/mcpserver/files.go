package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// FileToolNames are the outputs tools every run gets.
var FileToolNames = []string{"files_put", "files_list", "files_read"}

// FilesPutInput saves one file to the project's outputs.
type FilesPutInput struct {
	Path     string `json:"path" jsonschema:"Where to save it in the project's outputs, e.g. reports/perf.md: slash-separated names of letters, digits, '.', '_' and '-'"`
	Content  string `json:"content" jsonschema:"The file's content"`
	Encoding string `json:"encoding,omitempty" jsonschema:"text (default) or base64 for binary files such as images"`
}

// FileContent is one output and its content.
type FileContent struct {
	Path        string `json:"path"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Encoding    string `json:"encoding"`
	Content     string `json:"content"`
}

func (s *Server) registerFileTools(srv *mcp.Server, scope RunScope) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "files_put",
		Description: "Save a deliverable that is not code (a report, a chart, an export, notes for the user) to the project's outputs, where the user can find and download it. It is kept outside the repository and every worktree, and replaces any file at the same path. Do not use it for source files, which belong in the worktree.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in FilesPutInput) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.PutOutputFile(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type emptyArgs struct{}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "files_list",
		Description: "List the files in the project's outputs, with their size, type, and the session and agent that wrote them.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.ListOutputFiles(ctx, scope)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type readArgs struct {
		Path string `json:"path" jsonschema:"Path of a file in the project's outputs, as files_list shows it"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "files_read",
		Description: "Read a file from the project's outputs. Text comes back as text; anything else as base64.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in readArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.ReadOutputFile(ctx, scope, in.Path)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})
}
