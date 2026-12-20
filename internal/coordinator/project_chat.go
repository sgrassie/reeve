package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// projectChatTitle names every project's coordinator conversation.
const projectChatTitle = "Project chat"

// recentTurnsRead is how many turns project_read_session returns.
const recentTurnsRead = 3

// ProjectSession returns the project's coordinator conversation, creating it
// on the project's default orchestrator the first time. Switch its agent or
// model like any other session's.
func (c *Coordinator) ProjectSession(ctx context.Context, projectID string) (*store.Session, error) {
	if sess, err := c.store.GetProjectSession(ctx, projectID); err == nil || !errors.Is(err, store.ErrNotFound) {
		return sess, err
	}
	proj, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	agent := proj.DefaultOrchestrator
	if agent == "" {
		agent = c.cfg.Daemon.DefaultOrchestrator
	}
	sess, err := c.store.CreateSession(ctx, proj.ID, projectChatTitle, agent, "")
	if err != nil {
		return nil, err
	}
	if err := c.store.SetSessionKind(ctx, sess.ID, store.SessionKindProject); err != nil {
		// Another request created it first; use that one.
		if errors.Is(err, store.ErrConflict) {
			return c.store.GetProjectSession(ctx, projectID)
		}
		return nil, err
	}
	sess.Kind = store.SessionKindProject
	c.bus.Publish("session.created", sess.ID, sess)
	return sess, nil
}

// ListReports returns the project's session reports, oldest first.
func (c *Coordinator) ListReports(ctx context.Context, f store.ReportFilter) ([]*store.SessionReport, error) {
	return c.store.ListReports(ctx, f)
}

// report queues a note for the project coordinator, when the project has one.
// Reports are never made about the coordinator's own conversation.
func (c *Coordinator) report(ctx context.Context, sess *store.Session, kind, runID, summary string) {
	if sess.Kind == store.SessionKindProject {
		return
	}
	chat, err := c.store.GetProjectSession(ctx, sess.ProjectID)
	if err != nil {
		return
	}
	r, err := c.store.CreateReport(ctx, &store.SessionReport{SessionID: sess.ID, Kind: kind, RunID: runID, Summary: summary})
	if err != nil {
		slog.Warn("queue session report", "session", sess.ID, "err", err)
		return
	}
	c.bus.Publish("report.created", chat.ID, r)
}

// buildProjectCoordinatorBrief is the system brief for a project
// coordinator's turn. It returns the IDs of the reports it includes, to be
// marked delivered once the turn succeeds.
func (c *Coordinator) buildProjectCoordinatorBrief(ctx context.Context, sess *store.Session) (string, []string) {
	var b strings.Builder
	b.WriteString("You are the project coordinator running inside Reeve. You hold the project-level conversation with the user and route work to the project's sessions; each session has its own orchestrator that does the work.\n")
	b.WriteString("For each ask, decide whether it belongs to an existing session or needs a new one. Use project_list_sessions and project_read_session to see what exists, project_message_session to pass an ask to a session, and project_start_session to start one with a clear first message: goal, scope, constraints and what done looks like. Do not do a session's work yourself; answer quick questions directly.\n")
	b.WriteString("Sessions report back when a turn ends or they need the user; those reports appear below as session updates at the start of your next turn. Tell the user what changed and what needs them, briefly, and name sessions by title.\n")
	b.WriteString(orchestratorAskLine)
	b.WriteString(c.instructionsBrief(ctx, sess.ProjectID))
	if brief, err := c.store.ProjectBrief(ctx, sess.ProjectID, 2048); err == nil && brief != "" {
		b.WriteString("\n")
		b.WriteString(brief)
	}
	if summaries, err := c.projectSessions(ctx, sess.ProjectID); err == nil && len(summaries) > 0 {
		b.WriteString("\n## Sessions\n")
		for _, s := range summaries {
			if s.State == string(attention.StateResolved) {
				continue
			}
			fmt.Fprintf(&b, "- %s %q: %s", s.ID, s.Title, s.State)
			if s.Progress != "" {
				fmt.Fprintf(&b, ", %s", s.Progress)
			}
			if s.OpenDecisions > 0 {
				fmt.Fprintf(&b, ", %d open decision(s)", s.OpenDecisions)
			}
			b.WriteString("\n")
		}
	}
	var ids []string
	if pending, err := c.store.ListReports(ctx, store.ReportFilter{ProjectID: sess.ProjectID, Undelivered: true, Limit: 20}); err == nil && len(pending) > 0 {
		b.WriteString("\n## Session updates since your last turn\n")
		for _, r := range pending {
			fmt.Fprintf(&b, "- %s %q %s: %s\n", r.SessionID, r.SessionTitle, reportVerb(r.Kind), clip(r.Summary, 400))
			ids = append(ids, r.ID)
		}
	}
	return b.String(), ids
}

func reportVerb(kind string) string {
	switch kind {
	case store.ReportTurnFinished:
		return "finished a turn"
	case store.ReportTurnFailed:
		return "failed"
	case store.ReportDecisionOpened:
		return "asks the user"
	}
	return kind
}

// projectSessions summarises the project's work sessions, newest activity
// first, leaving out the coordinator's own conversation.
func (c *Coordinator) projectSessions(ctx context.Context, projectID string) ([]mcpserver.SessionSummary, error) {
	sessions, err := c.store.ListSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	snap, err := c.Attention(ctx)
	if err != nil {
		return nil, err
	}
	out := []mcpserver.SessionSummary{}
	for _, s := range sessions {
		if s.Kind == store.SessionKindProject {
			continue
		}
		st := snap.Sessions[s.ID]
		sum := mcpserver.SessionSummary{
			ID: s.ID, Title: s.Title, State: string(st.State), Reasons: reasonStrings(st.Reasons),
			Orchestrator: s.OrchestratorAgent, Model: s.OrchestratorModel,
			ParentSessionID: s.ParentSessionID, UpdatedAt: s.UpdatedAt,
		}
		if cl, err := c.store.GetChecklist(ctx, s.ID); err == nil {
			done, total := cl.Progress()
			sum.Progress = fmt.Sprintf("%d/%d steps done", done, total)
			if cur := cl.Current(); cur != "" {
				sum.Progress += ", now: " + cur
			}
		}
		if open, err := c.store.ListDecisions(ctx, store.DecisionFilter{SessionID: s.ID, Status: store.DecisionOpen}); err == nil {
			sum.OpenDecisions = len(open)
		}
		out = append(out, sum)
	}
	return out, nil
}

// workSession returns a session the coordinator may act on: in its project
// and not the coordinator's own conversation.
func (c *Coordinator) workSession(ctx context.Context, scope mcpserver.RunScope, sessionID string) (*store.Session, error) {
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if sess.ProjectID != scope.ProjectID {
		return nil, fmt.Errorf("session %s: %w", sessionID, store.ErrNotFound)
	}
	if sess.Kind == store.SessionKindProject {
		return nil, errors.New("that is the project chat itself; message a work session")
	}
	return sess, nil
}

// ProjectSessions implements project_list_sessions.
func (c *Coordinator) ProjectSessions(ctx context.Context, scope mcpserver.RunScope) ([]mcpserver.SessionSummary, error) {
	return c.projectSessions(ctx, scope.ProjectID)
}

// StartProjectSession implements project_start_session.
func (c *Coordinator) StartProjectSession(ctx context.Context, scope mcpserver.RunScope, in mcpserver.StartSessionInput) (*mcpserver.StartedSession, error) {
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, errors.New("give the session a first message")
	}
	proj, err := c.store.GetProject(ctx, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	agent := in.Orchestrator
	if agent == "" {
		agent = proj.DefaultOrchestrator
	}
	_, sess, err := c.CreateSession(ctx, proj.RootPath, strings.TrimSpace(in.Title), agent, in.Model)
	if err != nil {
		return nil, err
	}
	run, err := c.StartPrompt(ctx, sess.ID, in.Prompt)
	if err != nil {
		return nil, err
	}
	return &mcpserver.StartedSession{Session: sess, RunID: run.ID}, nil
}

// MessageSession implements project_message_session.
func (c *Coordinator) MessageSession(ctx context.Context, scope mcpserver.RunScope, sessionID, message string) (*mcpserver.StartedSession, error) {
	if strings.TrimSpace(message) == "" {
		return nil, errors.New("message is empty")
	}
	sess, err := c.workSession(ctx, scope, sessionID)
	if err != nil {
		return nil, err
	}
	run, err := c.StartPrompt(ctx, sess.ID, message)
	if errors.Is(err, ErrSessionBusy) {
		return nil, fmt.Errorf("session %q is mid-turn; it will report back when the turn ends, so try again then", sess.Title)
	}
	if err != nil {
		return nil, err
	}
	return &mcpserver.StartedSession{Session: sess, RunID: run.ID}, nil
}

// ReadSession implements project_read_session.
func (c *Coordinator) ReadSession(ctx context.Context, scope mcpserver.RunScope, sessionID string) (*mcpserver.SessionReadout, error) {
	sess, err := c.workSession(ctx, scope, sessionID)
	if err != nil {
		return nil, err
	}
	out := &mcpserver.SessionReadout{Session: sess, RecentTurns: []mcpserver.SessionTurn{}}
	if snap, err := c.Attention(ctx); err == nil {
		out.State = string(snap.Sessions[sess.ID].State)
	}
	if cl, err := c.store.GetChecklist(ctx, sess.ID); err == nil {
		out.Checklist = cl
	}
	if open, err := c.store.ListDecisions(ctx, store.DecisionFilter{SessionID: sess.ID, Status: store.DecisionOpen}); err == nil {
		out.OpenDecisions = open
	}
	runs, err := c.store.ListRunsBySession(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	var turns []mcpserver.SessionTurn
	for _, r := range runs {
		if r.Role != store.RoleOrchestrator {
			continue
		}
		turns = append(turns, mcpserver.SessionTurn{RunID: r.ID, Status: r.Status, Prompt: clip(r.Prompt, 500), Output: clip(r.FinalOutput, 1500), At: r.StartedAt})
	}
	if len(turns) > recentTurnsRead {
		turns = turns[len(turns)-recentTurnsRead:]
	}
	if turns != nil {
		out.RecentTurns = turns
	}
	return out, nil
}

// isProjectCoordinatorRun reports whether run is a project coordinator's
// orchestrator turn.
func (c *Coordinator) isProjectCoordinatorRun(run *store.Run) bool {
	if run.Role != store.RoleOrchestrator {
		return false
	}
	sess, err := c.store.GetSession(context.Background(), run.SessionID)
	return err == nil && sess.Kind == store.SessionKindProject
}

func reasonStrings(reasons []attention.Reason) []string {
	out := make([]string, len(reasons))
	for i, r := range reasons {
		out[i] = string(r)
	}
	return out
}
