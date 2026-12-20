package coordinator

import (
	"context"
	"fmt"
	"strings"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

// localWorkerBriefBudget caps the project brief sent to a local worker, whose
// context window is small.
const localWorkerBriefBudget = 1024

// localEconomy describes the free local model the briefs should steer work
// towards.
type localEconomy struct {
	alias         string
	contextTokens int
	parallel      int
	hasWorker     bool
}

// localEconomy reports the local model to present as free, and only when it
// can actually be used: telling agents to call a server that is down costs
// paid tokens for nothing. A llama-server model counts once its most recent
// probe succeeded; other kinds cannot be probed and are taken on trust.
func (c *Coordinator) localEconomy(ctx context.Context) (localEconomy, bool) {
	alias, mc, ok := c.cfg.LocalModel()
	if !ok || c.models == nil {
		return localEconomy{}, false
	}
	if mc.Kind == config.ModelKindLlamaServer {
		if st, probed := c.models.ProbeState(alias); !probed || !st.Reachable {
			return localEconomy{}, false
		}
	}
	return localEconomy{
		alias:         alias,
		contextTokens: c.models.ContextTokens(alias),
		parallel:      mc.Parallel(),
		hasWorker:     c.workerAgentInstalled(ctx, mc.WorkerAgent),
	}, true
}

// workerAgentInstalled reports whether a declared worker's CLI can be run.
// fleet_recommend_agent offers a local worker only then, and the briefs must
// agree with it.
func (c *Coordinator) workerAgentInstalled(ctx context.Context, agentID string) bool {
	if _, configured := c.cfg.Agents[agentID]; agentID == "" || !configured {
		return false
	}
	ad, err := c.getAdapter(agentID)
	return err == nil && ad.Health(ctx).Installed
}

func (c *Coordinator) buildOrchestratorSystemBrief(ctx context.Context, sess *store.Session) string {
	var b strings.Builder
	b.WriteString("You are the primary orchestrator running inside Reeve.\n")
	b.WriteString("You decide what work is needed and who should do it. Respect the user's constraints and requested assignments. Handle simple questions directly. For substantial work, break the request into bounded tasks, choose suitable workers or model endpoints, and call the delegation tools in this turn. Stop at a plan only when the user requests planning or execution is blocked. Run independent tasks in parallel when useful and respect dependencies.\n")
	if local, ok := c.localEconomy(ctx); ok {
		writeOrchestratorEconomy(&b, local)
	} else {
		b.WriteString("Use fleet_recommend_agent with each substantial CLI subtask's prompt for ranked recommendations. Check fleet_list_agents for current installed CLI workers, configured model aliases and quota availability. Consider capabilities, task fit and user constraints before selecting a candidate. If a recommended option is unavailable or blocked, choose a suitable available alternative. If none is available, explain the limitation.\n")
		b.WriteString(orchestratorDelegateLine)
		b.WriteString("Use model_list to discover configured endpoints and model_complete for bounded tasks such as summarisation, analysis, or a second opinion. Give the chosen model explicit instructions and expected output. Endpoints receive the prompt and any attached files. Send only relevant context and exclude credentials and secrets.\n")
		b.WriteString("Collect delegated output before synthesising your answer. For asynchronous work, use fleet_wait to block on several runs, or fleet_task_status to poll one. Inspect changes with workspace_diff and verify results against the acceptance criteria. Request follow-up work when needed and report any remaining limitations. Use memory tools for durable project decisions.\n")
	}
	if c.cfg.Daemon.MergeApprovalRequired() {
		b.WriteString("Use workspace_merge when the user requests integration; it queues the merge for the user's approval and does not merge by itself.\n")
	} else {
		b.WriteString("Use workspace_merge when the user requests integration; it merges into the base branch immediately. If the tool is not available to you, tell the user so they can merge the worktree themselves.\n")
	}
	b.WriteString(orchestratorAskLine)
	b.WriteString(orchestratorChecklistLine)
	b.WriteString(filesLine)
	b.WriteString(c.forkBrief(ctx, sess))
	b.WriteString(c.instructionsBrief(ctx, sess.ProjectID))
	if brief, err := c.store.ProjectBrief(ctx, sess.ProjectID, 3072); err == nil && brief != "" {
		b.WriteString("\n")
		b.WriteString(brief)
	}
	if wsList, err := c.store.ListWorkspaces(ctx, sess.ProjectID); err == nil && len(wsList) > 1 {
		b.WriteString("\n## Active Worktrees\n")
		for _, ws := range wsList {
			if ws.IsMain {
				continue
			}
			fmt.Fprintf(&b, "- `%s` (branch `%s`, status=%s, locked=%v)\n", ws.Name, ws.Branch, ws.Status, ws.LockRunID != "")
		}
	}
	return b.String()
}

// filesLine points every agent at the outputs area for deliverables that are not code.
const filesLine = "Save deliverables that are not code, such as reports, charts or exports, with files_put; the user finds them in the project's outputs. Source changes stay in the worktree.\n"

const orchestratorAskLine = "Use ask_user when a choice would change the user's goal or a step cannot be undone, not for what you can decide yourself. Offer 2 to 4 options and recommend one. When the step is reversible, carry on with your recommendation; otherwise end the turn. The answer arrives as a later message.\n"

const orchestratorChecklistLine = "When work has several steps, post them with update_checklist so the user can follow along, and update it as each step finishes.\n"

const orchestratorDelegateLine = "Use fleet_delegate for repo inspection and implementation. Your CLI run is read-only. Pass the chosen agent and model when specified with a prompt containing the scope, inputs, constraints, acceptance criteria and evidence to return. Assign edits and tests to a worker in its own worktree, or use fleet_handoff to continue in that worktree.\n"

// writeOrchestratorEconomy writes the routing guidance used when a free local
// model is available. Each part is one short paragraph: the brief is paid for
// on every orchestrator turn.
func writeOrchestratorEconomy(b *strings.Builder, local localEconomy) {
	fmt.Fprintf(b, "Budget: paid agents draw on limited subscription quota. The model `%s` runs locally and is free. Prefer it wherever it can do the job, and spend paid tokens on planning, on work it cannot do, and on checking results.\n", local.alias)
	if local.hasWorker {
		b.WriteString("Plan: break the request into tasks that each cover one concern and a few named files, and state the commands that prove each one done. ")
		if local.contextTokens > 0 {
			fmt.Fprintf(b, "Tasks of that shape fit the local worker's %d-token context. ", local.contextTokens)
		} else {
			b.WriteString("Tasks of that shape fit the local worker's small context. ")
		}
		b.WriteString("Keep design decisions and cross-cutting changes for yourself or a paid agent.\n")
		b.WriteString("Route: call fleet_recommend_agent with each task's prompt and follow its local_guidance. When the local worker is ranked first, pass its agent and model to fleet_delegate. ")
		if local.parallel > 0 {
			fmt.Fprintf(b, "Local runs execute %d at a time and take minutes each: start them with async and collect them with fleet_wait. ", local.parallel)
		} else {
			b.WriteString("Local runs take minutes each: start them with async and collect them with fleet_wait. ")
		}
		b.WriteString("Run paid agents in parallel only for work the local worker cannot take. If a candidate is blocked, choose the next one; if none is available, explain the limitation.\n")
	} else {
		b.WriteString("Route: call fleet_recommend_agent with each substantial CLI subtask's prompt and check fleet_list_agents for installed workers and quota. If a candidate is blocked, choose the next one; if none is available, explain the limitation.\n")
	}
	b.WriteString(orchestratorDelegateLine)
	if local.hasWorker {
		b.WriteString("Verify and escalate: check each result with workspace_diff and the evidence the worker returned, against the acceptance criteria. If a local result falls short, send one correction with fleet_message_worker. If it still falls short, use fleet_handoff to a paid agent in the same worktree; the checkpoint keeps the local work.\n")
	} else {
		b.WriteString("Verify: check each result with workspace_diff and the evidence the worker returned, against the acceptance criteria. Request follow-up work when needed.\n")
	}
	fmt.Fprintf(b, "One-shot work: use model_complete (one input) or model_map (one prompt over many files) on `%s` for summaries, extraction and first-pass review instead of reading large inputs yourself. Give explicit instructions and the expected output. Send only relevant context and exclude credentials and secrets.\n", local.alias)
	b.WriteString("Collect delegated output before synthesising your answer; fleet_task_status polls one run. Report any remaining limitations. Use memory tools for durable project decisions.\n")
}

// workerInstructions returns the standing instructions for a worker run,
// without the project brief.
func (c *Coordinator) workerInstructions(ctx context.Context, agentID, model string) string {
	if _, ok := c.isLocalWorker(agentID, model); ok {
		// A local worker is the free model: offloading to itself gains nothing.
		return "Stay within the files the task names. Run the commands the task states before you finish. Report what you changed and the command output."
	}
	if local, ok := c.localEconomy(ctx); ok {
		return fmt.Sprintf("The model `%s` is free; your own tokens are not. Before you read a large file, log or diff only to summarise, search or triage it, send it to model_complete (one input) or model_map (many files) with context_files and use the answer. Use it for first-pass review and for drafting boilerplate, tests and docs that you then check. Keep judgement, design and final edits yourself. If you start sub-agents, give them this same instruction; they have the same tools. Never send credentials or secrets.", local.alias)
	}
	for _, mc := range c.cfg.Models {
		if c.cfg.Pools[mc.Pool].PlanType != config.PlanLocal {
			return "Use model_list and model_complete when a configured endpoint can help with a bounded subtask. Send only relevant context and exclude credentials and secrets. Review the output before using it."
		}
	}
	return ""
}

func (c *Coordinator) buildWorkerSystemBrief(ctx context.Context, projectID, agentID, model string, budget int) string {
	files := filesLine
	if _, ok := c.isLocalWorker(agentID, model); ok {
		// A local model's context is small and its tasks bounded.
		budget = min(budget, localWorkerBriefBudget)
		files = ""
	}
	brief, _ := c.store.ProjectBrief(ctx, projectID, budget)
	return strings.TrimSpace(c.workerInstructions(ctx, agentID, model) + files + c.instructionsBrief(ctx, projectID) + "\n\n" + brief)
}

// instructionsBrief renders the user's standing project instructions, or ""
// when there are none. They come before memory: memory records what was
// decided, instructions say what the user wants.
func (c *Coordinator) instructionsBrief(ctx context.Context, projectID string) string {
	in, err := c.store.GetInstructions(ctx, projectID)
	if err != nil || in.Body == "" {
		return ""
	}
	return "\n## Project instructions\nThe user's standing instructions for this project. Follow them unless the user's current request says otherwise.\n" + in.Body + "\n"
}
