# Reeve

Reeve is a single-binary tool for coordinating coding agents from your machine. Switch between Claude Code, Codex, OpenCode and Antigravity while keeping the same Git worktree, or run agents in parallel in separate worktrees. Reeve saves a checkpoint before each handoff and gives the incoming agent context from recent runs and shared project memory.

[Quick start](#quick-start) · [How it works](#how-it-works) · [CLI and interface reference](#cli-and-interface-reference) · [Configuration](#configuration) · [Licence](#licence)

![Reeve terminal interface showing a delegated task and worktree handoff](docs/images/tui.png)

*Terminal demo — Claude delegates redirect tests to Codex, then takes the worktree back for review.*

![Reeve web interface showing a delegated test review, collapsible thinking blocks and the run inspector](docs/images/web.png)

*Web demo — Codex’s thoughts and tool calls fold into collapsible thinking blocks, and the Run inspector shows Claude’s test review alongside the session.*

## Quick start

Install Go 1.27.1 or later, Git and at least one supported CLI on your `PATH` (`claude`, `codex`, `opencode` or `agy`). Sign in to the CLI using its normal workflow. On macOS, the installer also requires `lsof`.

From the Reeve checkout, install the binary. The installer uses the checked-in Web UI bundle.

```sh
./install.sh
```

From the Git repository where you want to work, run `reeve` for the terminal UI or `reeve web` for the browser UI at [http://127.0.0.1:7420](http://127.0.0.1:7420).

For example, ask Claude Code to implement a fix, then use the orchestrator picker to switch to Codex and ask it to review the changes. Codex can inspect the same worktree and use the handoff context to pick up the task. Compare the latest checkpoint with the live worktree to see subsequent edits.

## How it works

You pick one CLI (`claude`, `codex`, `opencode`, or `agy`) as the primary orchestrator and can switch mid-session without losing worktrees, history, or shared memory. Every agent runs headlessly behind the same TUI and Web UI. A local Go daemon (`reeved`) manages both interfaces, Git worktrees, SQLite state, quota accounting and per-run MCP access. Each coding CLI uses its own authentication and agent loop. You can also delegate bounded text tasks such as summarising logs to `llama-server` or another OpenAI-compatible endpoint.

The orchestrator decides how to divide substantial requests and assigns bounded tasks with instructions and acceptance criteria. It can use ranked recommendations and the available agent inventory to select CLI workers, or delegate bounded text tasks to configured model endpoints. It collects results, inspects changes and requests follow-up work when needed. Simple questions can be answered directly. Recommendations guide the orchestrator's judgement and do not start runs by themselves.

Workspaces are decoupled from agent runs. Parallel workers get separate git worktrees automatically, while sequential work can stay in the same worktree across different agents. Before a handoff (say, Codex picking up where Claude Code stopped), Reeve snapshots the working tree, including untracked files, to a private git ref (`refs/reeve/checkpoints/<id>`) via a temporary index. The incoming agent then starts in that directory with a handoff packet containing recent runs, diff stats, and worktree notes, and you can roll back to any checkpoint if an edit goes wrong.

Shared project memory lives in pure-Go SQLite (`modernc.org/sqlite`) with FTS5 full-text search and is exposed via MCP (`memory_search`, `memory_get`, `memory_list`, `memory_put`, `memory_promote`). Worker writes default to `draft`; only the active orchestrator or the user can promote entries to `canonical`. Because smaller or local models do not always remember to call a memory tool, a byte-budgeted brief of canonical entries is also injected passively at worker startup.

Agents can put a decision to you with the `ask_user` MCP tool: a question, two to four options, a recommendation and whether the step can be undone. The session shows as waiting on you, the Web UI shows a card with a button per option, and the TUI shows it in the transcript (`/decide 2` answers it). If the step is reversible the agent carries on with its recommendation; otherwise it stops. Your answer starts an orchestrator turn that tells it what you chose, or follows the current turn if one is running.

A session can branch without losing its place. A side quest is a new session in the same project for a separate question, so the original stays on track. A fork starts from a checkpoint: Reeve creates a new worktree holding that checkpoint's files and tells the new session's orchestrator to delegate there. Either way the new session gets a short brief naming where it came from and the parent's last few turns, uses the parent's orchestrator and model, and leaves the parent untouched. Start one with the Web UI's Side quest button or a checkpoint's Fork button, `/btw` or `/fork` in the TUI, or `reeve fork`. The sidebar lists forks under their parent.

Each project can have instructions: a short brief of its goal, constraints and conventions that you write and agents follow. Unlike memory they are not searched; every orchestrator and worker brief includes them, ahead of canonical memory. They are versioned, so an edit never loses the old text, and capped at 8 KB because they are paid for on every turn. Edit them in the Web UI's Memory view or with `reeve instructions edit`; `/instructions` in the TUI shows them.

Each project also has a project chat: a conversation with a coordinator that sits above the project's sessions. Tell it what you need and it passes each ask to the session it belongs to, or starts a new one, using the `project_list_sessions`, `project_read_session`, `project_message_session` and `project_start_session` tools. When a session finishes a turn, fails or asks you something, a short update is queued in the project chat. The coordinator reads new updates at the start of its next turn, so it spends nothing until you write to it. It runs on whichever orchestrator and model you pick, like any session. Open it from the top of a project's list in the Web UI, where the run inspector shows the updates, or use `reeve chat`.

You can snooze a session you don't want to deal with yet: it shows as snoozed and drops out of what needs your attention until the time passes, though anything it was waiting on is kept. Sending it a prompt wakes it early. Pausing a project goes further: every running agent in it is cancelled, and no new runs start, including PR wake-ups and delegations, until you resume it. Use the Snooze menu and the Pause project button in the Web UI, `/snooze 2h`, `/unsnooze`, `/pause` and `/resume` in the TUI, or `reeve session snooze`, `reeve pause` and `reeve resume`.

Each project has an outputs area for deliverables that are not code: reports, charts, exports. Any agent can save one with the `files_put` tool (and read them back with `files_list` and `files_read`); you can add your own too. They are real files in Reeve's state folder, one folder per project (`~/.local/share/reeve/outputs/<project_id>` by default, set with `outputs_root` under `[daemon]` in the global config only), outside the repository and every worktree, so they outlive the work that made them. Reeve records who saved each one. Files are capped at 10 MB each and 512 MB per project. Browse, download, add and delete them in the Web UI's Outputs view, list them with `/outputs` in the TUI, or use `reeve outputs`. Downloads are always served as attachments, so a file an agent wrote never runs in the Web UI.

Reeve can watch a session's pull requests. Turn it on per project, with the checkbox in the Web UI's run inspector or `reeve pr on`. When an orchestrator turn links a GitHub pull request, Reeve starts watching it, or you can add one with `reeve pr watch`. Every poll interval it reads the PR with the `gh` CLI on the daemon's machine, using gh's own sign-in. Failing checks, new reviews and new comments wake the session's orchestrator with the details, so it can push a fix. When every check on the head commit passes, the session shows as ready for review. Comments that its own agents post during a turn, through the same gh account, are not fed back to it. Watching stops when the PR is merged or closed. The `gh` path and the poll interval are global settings, never read from a repository's `.reeve/config.toml`:

```toml
[github]
gh = "gh"               # path to the gh CLI
poll_interval = "2m"    # at least 30s
```

While an orchestrator waits on its workers (with `fleet_wait`, or a synchronous `fleet_delegate`), the Web UI shows a "Waiting on" panel under its turn naming each worker, its latest step and how long it has run, with a link to open that worker's run. The daemon log records every run's status changes, tool calls (by name only, never their arguments) and errors.

The orchestrator can also post a progress checklist with `update_checklist`. Each call replaces the session's checklist. It shows at the top of the Web UI's Run inspector, as `☑ 2/5 <current step>` in the TUI header (`/progress` prints all of it), and after the session's title in `reeve ls`.

Authority is enforced per run rather than trusted to LLM arguments. Each spawned run receives a short-lived MCP URL token (`/mcp/<run_token>`), and the daemon resolves `(agent, run_id, workspace_id, role)` server-side. Only orchestrator tokens see `fleet_*`, `memory_promote`, and write workspace tools; worker tokens see `memory_*`, `model_*`, and read-only diffs.

## Remote daemons over SSH

Run the agents on another machine, such as a Linux workstation or a homelab box with `llama-server`, and drive them from your laptop. The remote `reeved` stays bound to its loopback address. Reeve reaches it through an SSH port forward, so nothing new is exposed to the network and no relay is involved.

On the remote host, install `reeve` and start the daemon in your project (`reeve daemon`). Then, on your laptop:

```sh
reeve connect me@workstation                 # Local TUI, driving the remote daemon
reeve connect me@workstation --web           # Open the remote Web UI in your browser
reeve connect me@workstation --web --no-open # Just print the URL
```

`reeve connect` opens one `ssh -L` forward to the remote `127.0.0.1:7420` from a free local port (`--local-port` picks one). Over the same connection it reads the remote daemon's API token with `reeve token`, so you never copy it by hand. The TUI starts a session in the remote daemon's last active project, or in the directory the daemon was started from. `--project <remote-dir>` chooses another.

Prerequisites and options:

- Key-based SSH to the host (an agent or `~/.ssh/config` entry works; passphrase prompts are fine). Use `--ssh-option key=value` (repeatable) for extra `ssh -o` options, and `--remote-port` when the remote daemon listens elsewhere.
- `reeve` on the remote `PATH` for non-interactive SSH sessions. Otherwise pass `--remote-reeve /path/to/reeve`. The value runs in the remote shell.
- The tunnel closes when the TUI exits, on Ctrl-C with `--web`, and on `SIGTERM` or `SIGHUP`. ssh's stdin is a pipe from `reeve`, so ssh also exits if `reeve` is killed, and no `ssh` process is left behind.
- Browsers keep cookies per host, not per port. After using a remote Web UI at `127.0.0.1`, your local Web UI may ask you to sign in again (`reeve web`).

## Quota tracking trade-offs

Reeve attributes usage to each agent’s configured quota pool. Because subscription CLIs do not expose a uniform quota API, Reeve layers what is available on disk and over the wire, tagging every readout with its provenance (`cli_live`, `rate_limit_snapped`, `manual`, `estimated`, or `local_probe`):

- Codex (`~/.codex/sessions/**/*.jsonl`): reads `event_msg/token_count` `rate_limits` for authoritative 5h and 7d utilisation percentages and exact `resets_at` Unix timestamps (`cli_live`). Expired windows clear automatically instead of showing stale percentages.
- Claude Code (`~/.claude/projects/**/*.jsonl`): aggregates deduplicated per-message token counts across rolling 5h and 7d windows (`cli_live`), capturing sessions run outside Reeve too. Reset countdowns snap automatically when a rate-limit error includes a reset hint, or manually via `reeve quota calibrate`.
- OpenCode: the default `opencode-sub` pool shows estimated tokens from Reeve-managed runs across model selections over the last 24 hours. Set `pool = "claude-sub"` under `[agents.opencode]` if OpenCode shares your Claude subscription. Existing usage keeps its recorded pool.
- Antigravity (`agy`): tracks `stream-json` token usage (`input`, `output`, `thinking`, `cache_read`) and rate-limit hints. Personal Google AI Pro/Ultra plans use `plan_type = "sub_5h_7d"`; Google Workspace Team plans should use `plan_type = "sub_shared"` so consumer 5h/7d timers are never shown.
- Local `llama-server`: polls `/props` and `/slots` for active slot utilisation, loaded model path, and `n_ctx` (`local_probe`).

## Installer options and upgrades

Use `./install.sh --bin-dir DIR` to choose the binary directory. By default, an inactive server stays stopped. Use `--start` to start it in the caller's working directory, or `--no-restart` to leave a running server untouched.

The installer upgrades the binary on `PATH` when it is a Reeve executable. Otherwise it uses `GOBIN` or the first `GOPATH/bin` directory when no binary is on `PATH`. The destination must be writable.

Linux process detection uses `/proc`. The installer builds with Go from the checked-in bundle.

When upgrading a standalone daemon or web server, the installer preserves its working directory and uses the installer's environment for the replacement. Upgrades require an idle server and briefly interrupt service. Embedded TUI daemons require a manual restart. For externally supervised servers, use `--no-restart` and restart through the original supervisor.

The installer checks server health after restarting and attempts to restore the previous installation if startup fails. Server logs are written under `~/.local/share/reeve/logs`. If an older server cannot be checked safely, stop it through its original launcher and use `--start` from its working directory.

## CLI and interface reference

Run these commands from inside a Git repository.

```sh
# Launch the Bubble Tea TUI (attaches to reeved if running, or starts an embedded daemon)
reeve

# Start or attach to the daemon and open the embedded Vue 3 Web UI at http://127.0.0.1:7420
reeve web

# Run the background daemon explicitly (TUI and Web UI stay live in sync)
reeve daemon

# Inspect installed CLIs, models, and quota pools
reeve status
reeve recommend "Debug the failing integration tests"
reeve quota probe
reeve quota calibrate --window 5h --resets-in 3h15m claude-sub

# Manage shared project memory and worktrees from the shell
reeve memory put arch/sqlite decision "Use WAL mode and SetMaxOpenConns(1)"
reeve memory search sqlite
reeve worktree list
reeve worktree diff wt/auth-refactor
reeve worktree checkpoint wt/auth-refactor "Before review"
reeve worktree checkpoints wt/auth-refactor
reeve worktree compare wt/auth-refactor chk_from chk_to
reeve worktree compare wt/auth-refactor chk_from  # Compare with the live worktree
reeve worktree approve-merge mrg_123456789abc

# Take over by hand
reeve worktree shell wt/auth-refactor   # $SHELL in the worktree, under its write lock
reeve attach sess_123456789abc          # Resume the orchestrator's conversation interactively
reeve attach run_123456789abc           # Resume a worker's conversation in its worktree
```

### Scripting Reeve from the shell

These commands drive a running `reeved` over its HTTP/SSE API, so they suit shell scripts, git hooks and other automation. They never start a daemon: run `reeve daemon` (or `reeve web`) first. Each one accepts `--json` for stable, machine-readable output.

```sh
# Sessions with their state, active runs, locked worktrees and pending merges for the current project (--all for every project)
reeve ls --json

# Answer a question an agent asked (options are numbered from 1)
reeve decide dec_123 2

# Mark a session resolved, or reopen it
reeve session resolve ses_123
reeve session reopen ses_123

# Snooze a session for a duration or until a time (RFC 3339), or wake it now
reeve session snooze ses_123 2h
reeve session unsnooze ses_123

# List, download, add or remove this project's outputs
reeve outputs
reeve outputs get reports/perf.md -o perf.md
reeve outputs put notes/brief.md brief.md
reeve outputs rm notes/brief.md

# Pause the current project (cancels its runs, refuses new ones), then resume it
reeve pause
reeve resume

# Show, edit (in $VISUAL or $EDITOR, or from a file or - for stdin) or list versions of this project's instructions
reeve instructions show
reeve instructions edit
reeve instructions edit --file docs/agent-brief.md
reeve instructions history

# Watch pull requests for this project: wake sessions on failing checks and reviews
reeve pr on
reeve pr watch ses_123 https://github.com/acme/app/pull/12
reeve pr ls

# Talk to the project chat; without a message, show its ID and recent session updates
reeve chat
reeve chat --orchestrator codex --model gpt-6.3-astra --wait "Start a session to upgrade Go, and tell me how the login fix is going"

# Start a side quest: a new session for a separate question, briefed with the parent's recent turns
reeve fork ses_123 --title "Why is the build slow?"

# Fork from a checkpoint: a new session in a new worktree holding that checkpoint's files
reeve fork ses_123 --from cp_456

# Stream live events until interrupted; --json prints one event envelope per line
reeve events --session ses_123 --json

# Send a prompt and print the run ID, or wait for the turn and print its final output
reeve prompt --session ses_123 "Run the tests and summarise failures"
reeve prompt --session ses_123 --wait --timeout 10m "Fix the failing test"

# Read a finished run's output or its structured events
reeve run read run_123
reeve run read run_123 --events --json

# Block until a run finishes
reeve wait run_123 --timeout 5m
```

| `--json` output | Shape |
| --- | --- |
| `ls` | `{"sessions": [...], "active_runs": [...], "locked_worktrees": [...], "pending_merges": [...], "open_decisions": [...]}`; each session has a `state`: `waiting_on_you`, `ready_for_review`, `working`, `resolved`, `snoozed` or `idle` |
| `session resolve`, `session reopen`, `session snooze`, `session unsnooze` | The session object |
| `outputs ls` | An array of output objects |
| `decide` | The answered decision |
| `events` | One `{"type", "session_id", "run_id", "seq", "payload", "timestamp"}` envelope per line |
| `prompt` | The run object; with `--wait`, the finished run |
| `run read` | The run object; with `--events`, an array of `run_events` rows |
| `wait` | The finished run object |

Exit codes: `0` success, `1` error, `2` the run failed, `3` the run was cancelled, `64` usage error, `124` `--timeout` passed. Set `REEVE_DAEMON_URL` and `REEVE_DAEMON_TOKEN` to reach a daemon other than the one in your configuration.

The daemon API supports them with two options: `POST /api/v1/sessions/{id}/prompt` accepts `"async": true` to return the running run at once, and `GET /api/v1/runs?status=active` lists queued and running runs across sessions.

### Taking over by hand

Reeve runs coding CLIs headlessly. When a run gets stuck, or you want to fix something yourself, step in from your own terminal:

- `reeve worktree shell <name>` opens `$SHELL` (or `/bin/sh`) in a worktree. It refuses to start while a run or another session holds the worktree's write lock, and holds the lock until you exit, so no worker writes there meanwhile. On exit, Reeve saves any changes as a checkpoint, so the next handoff packet includes them, and then releases the lock. The shell gets `REEVE_WORKSPACE` and `REEVE_INTERACTIVE_LEASE` in its environment.
- `reeve attach <run_id>` resumes a finished worker's conversation in its CLI's interactive mode (`claude --resume`, `codex resume`, `opencode --session`, `agy --conversation`) inside its worktree, with the same lock and checkpoint guarantees.
- `reeve attach <session_id>` resumes the orchestrator's conversation in your main checkout. The session is held busy until you exit, so no orchestrator turn runs alongside. The main checkout is your own working copy, so it is neither locked nor checkpointed.

Ctrl-C goes to the shell or CLI, not to Reeve. If the terminal closes or Reeve receives `SIGTERM`, it ends the command and still checkpoints and releases. Interactive sessions run without Reeve's scoped MCP tools. When a daemon is running these commands go through it. Otherwise Reeve holds the database lock until you exit, so a daemon started meanwhile does not mistake the session for an interrupted run. If the daemon restarts while a session is open, its start-up recovery checkpoints and releases the worktree, as it does for any interrupted run. If `reeve` itself is killed before it can end the session (for example by `SIGKILL` or a crash), the worktree stays locked and an attached orchestrator session stays busy until `reeved` restarts. There is no command to force-release them yet, so restart the daemon to clear them.

Commands run inside a Reeve worktree act on the worktree's project.

Inside the TUI: `Ctrl+O` opens the orchestrator switcher, `Ctrl+G` lists sessions grouped by state, waiting on you, ready for review and working, with the reasons (the header shows `⚑ n` while any need attention), `Ctrl+B` toggles the side drawer, `Tab` moves focus between the prompt and drawer (`1` Worktrees, `2` Memory, `3` Quotas), and `/help` lists the slash commands (`/orchestrator`, `/handoff`, `/diff`, `/memory`, `/merge`, `/quota probe`, `/quota calibrate`, `/resolve`, `/reopen`, `/decide`, `/progress`, `/btw`, `/fork`, `/instructions`).

In the switcher, select an agent and press Enter to edit its model. Press Tab to cycle model choices, type to filter a long list, use Up and Down to move through and scroll it, type a custom ID, or clear the field to use the default. Enter applies the selection. You can also use `/orchestrator claude claude-fable-5-2` or `/orchestrator codex gpt-6.3-astra`.

In the Web UI, use the picker below the prompt to select an orchestrator and a CLI model, including a custom ID. Long model lists have a filter field and are grouped by provider. Expand tool activity or worker and model-call panels in the chat to inspect their details and live output. Open the Run inspector to see delegation activity. Selecting an available worker or model drafts a request in the prompt for you to edit and send.

Use the workspace checkpoint history in the Web UI to save a snapshot, inspect saved snapshots and compare a selected checkpoint with another checkpoint or the live worktree. Saving requires an unlocked workspace. Comparisons are read-only. The daemon accepts `POST /api/v1/workspaces/{id}/checkpoints` with an optional `summary`, and exposes comparisons at `GET /api/v1/workspaces/{id}/checkpoints/diff?from={checkpoint_id}&to={checkpoint_id}`. Omit `to` to compare with the live worktree.

In the Web UI, a dot shows each session's state: amber when it is waiting on you (a failed run or a quota limit), green when it is ready for review (a merge awaits approval), a pulsing dot while it is working, and a ring once you have resolved it. **Resolve** in the conversation header marks a session as needing nothing more, and sending it a new prompt reopens it. The flag button in the top bar counts them. Click it or press `Alt+A` (`Option+A`) to jump to the next one, moving to another project when this one has none left. The bell button turns on browser notifications, which fire when a session newly needs attention or a turn finishes, unless you are already looking at that session. The browser remembers the choice.

The daemon derives a needs-attention state for every session and project at `GET /api/v1/attention`, and pushes the same snapshot as an `attention.changed` SSE event whenever it changes. Reasons are `pending_merge` (a merge waits for approval), `run_failed` (the latest turn failed, or a worker it started failed after the turn ended; cleared by the next prompt), `rate_limited` (the orchestrator's quota pool is rate limited or used up) and, for projects only, `draft_memory` (draft entries wait for promotion).

You can hide the navigation and Run inspector independently. The browser remembers both choices. Simultaneous Antigravity runs require different worktrees because they share a workspace MCP config file.

## Agent recommendations

`reeve recommend "task description"` ranks agent and model candidates for the current project. Recommendations are advisory and never start a run. The session API accepts `POST /api/v1/sessions/{id}/recommend` with `{"prompt":"task description"}` and returns the task kind and ranked candidates with their reasons.

Ranking considers configured model strengths, the most constrained known quota window and its provenance, and recent similar task outcomes. It uses up to 200 project outcomes from the past 30 days and ignores cancellations. Confirmed quota blocks rank below other options and are marked `blocked` in the CLI and API output. Estimates contribute to quota pressure. Project and model defaults break evidence ties.

In the Web UI, enter a task and select **Recommend agent** to inspect the ranked candidates and their reasons. Select **Apply** to choose an agent and model without sending the prompt. Review the selection and send the prompt when ready. The history signal measures whether runs completed, which does not establish the quality of their results.

Model strengths can be configured per agent in `.reeve/config.toml` or the global configuration.

```toml
[agents.codex.model_strengths]
"gpt-6.3-astra" = ["debugging", "testing"]
```

Use the model ID from the agent's `default_model` or `model_choices`, or an empty string for its native default. Task kinds are `architecture`, `debugging`, `testing`, `review`, `refactoring`, `documentation`, `frontend`, `implementation` and `general`.

## Saving paid tokens with a local model

A subscription is a limited token budget. A model on your own `llama-server` costs nothing per token. Reeve sends work to the local model wherever it can do the job, at three levels.

- **As a worker.** Declare which CLI can drive the local model (see below). `fleet_recommend_agent` then ranks that worker first for implementation, testing, documentation, refactoring and review tasks, and marks it `free`. The orchestrator is told to plan in small tasks that name their files, delegate those locally, check each result, send one correction if needed, and only then hand the worktree to a paid agent. A handoff from the local worker to a paid agent counts against the local worker for that kind of task, so Reeve stops proposing it first where it keeps falling short: after three such tasks of one kind with fewer than half succeeding, a paid agent ranks first for that kind.
- **As a helper.** Paid workers, and any sub-agents they start, are told to send large files, logs and diffs to `model_complete` or `model_map` for summaries, triage and first-pass review instead of reading them with their own tokens. `model_map` runs one prompt over up to 40 files in a single tool call.
- **In the open.** `reeve quota` and the Web UI's quota view show the share of generated tokens (output and thinking) that the local model handled over the last 24 hours and 7 days.

Reeve gives this guidance only while the local server answered its most recent probe, so agents are never told to call a server that is down. Local worker runs are booked to the local pool and run one at a time by default, to match a single `llama-server` slot; queued local runs do not hold up paid workers. Reeve can instruct sub-agents and give them the tools, but cannot check what they do.

To declare a local worker, first add your `llama-server` to the CLI as a provider. For OpenCode, add an OpenAI-compatible provider for the server's `/v1` URL to `~/.config/opencode/opencode.json`. Then tell Reeve which agent and model string reach it:

```toml
[models.local-llama]
base_url = "http://127.0.0.1:8080/v1"
model = "qwen4"
pool = "local-llama"
kind = "llama_server"
worker_agent = "opencode"        # the CLI that drives this model as a worker
worker_model = "llamacpp/qwen4"  # the model string that CLI expects: <provider>/<model>
context_tokens = 50176           # optional: 0 takes n_ctx from the server
max_parallel = 1                 # optional: 1 by default for llama_server
worker_strengths = ["implementation", "testing", "documentation", "refactoring", "review", "general"]  # optional: this is the default
```

A project's `.reeve/config.toml` can switch the worker off for that repository by setting `worker_agent = ""` and `worker_model = ""`.

A local worker suits small, well-scoped tasks. In testing, a 35B model with a 50k context completed a four-file change with tests in about eight minutes and used two thirds of its context, so keep design work and wide changes for a paid agent.

## Configuration

Reeve loads built-in defaults, overlays `~/.config/reeve/config.toml` if present, and overlays `.reeve/config.toml` inside the active repository.

```toml
[daemon]
listen = "127.0.0.1:7420"
default_orchestrator = "claude"
require_merge_approval = true   # set false to allow orchestrator auto-merges

[tui]
notify = "off"   # "bell" rings the terminal bell, "osc9" sends a desktop notification (iTerm2, WezTerm, kitty, Windows Terminal) when another session needs attention

# The daemon notifies you when a session starts waiting on you or becomes ready
# for review, even with no Reeve UI open. Global config only; all off by default.
[notify]
os = true                                   # osascript on macOS, notify-send on Linux
command = "~/bin/reeve-notify"              # run with the event as JSON on stdin (not through a shell)
webhook = "https://hooks.example.com/reeve" # JSON POST; https, or http to a loopback address

[pools.claude-sub]
display_name = "Claude Subscription"
provider = "anthropic"
plan_type = "sub_5h_7d"

[pools.codex-sub]
display_name = "ChatGPT / Codex"
provider = "openai"
plan_type = "sub_5h_7d"

[pools.opencode-sub]
display_name = "OpenCode"
provider = "opencode"
plan_type = "api"

[pools.agy-sub]
display_name = "Antigravity (AI Pro)"
provider = "google"
plan_type = "sub_5h_7d"         # use "sub_shared" for Google Workspace Team plans

[pools.local-llama]
display_name = "Local llama.cpp"
provider = "llama.cpp"
plan_type = "local"

[agents.claude]
binary = "claude"
pool = "claude-sub"
default_safety = "worktree_auto"

[agents.opencode]
binary = "opencode"
pool = "opencode-sub"
default_safety = "worktree_auto"

[agents.codex]
binary = "codex"
pool = "codex-sub"
default_safety = "worktree_auto"

[agents.agy]
binary = "agy"
pool = "agy-sub"
default_safety = "worktree_auto"

[models.local-llama]
base_url = "http://127.0.0.1:8080/v1"
model = "local"
pool = "local-llama"
kind = "llama_server"
```

When an adapter must write an MCP config inside a worktree (such as `.agents/mcp_config.json` for `agy`), Reeve registers that path in the repository's private `.git/info/exclude` and cleans up the injected file when the run exits, so tracked `.gitignore` files and worktree diffs stay clean.

### Workflow templates

Name a delegation you repeat and run it with one command or click:

```toml
[templates.codex-review]
description = "Review current worktree changes with Codex"
agent = "codex"
model = "gpt-6.3-astra"
workspace_mode = "reuse_worktree"   # new_worktree, reuse_worktree or read_only
safety_tier = "read_only"           # read_only, worktree_auto or full
prompt = "Review the diff in this worktree for bugs, missing edge cases, and test gaps."
```

Templates in `.reeve/config.toml` add to the global ones, and replace a global template of the same name. A repository's template cannot request `full` safety: that setting is dropped and the orchestrator chooses. A template asks the orchestrator to delegate with those settings, so the usual delegation rules and approvals still apply.

- CLI: `reeve template list`, and `reeve template run codex-review --session ses_123 --worktree wt/auth --wait "Focus on the auth module"`.
- TUI: `/template` lists templates; `/template codex-review focus on auth` sends one.
- Web UI: the **Template…** menu under the prompt fills the composer for you to review before sending. Text you had typed becomes extra instructions.
- API: `GET /api/v1/templates?project_id=…` and `POST /api/v1/templates/{name}/render` with `project_id`, `extra` and `workspace_name`.

### CLI models and endpoint models

Set CLI defaults and picker choices per agent in TOML. For example, add these fields to the corresponding agent tables.

```toml
[agents.claude]
default_model = "claude-fable-5-2"
model_choices = ["claude-fable-5-2"]

[agents.codex]
default_model = "gpt-6.3-astra"
model_choices = ["gpt-6.3-astra"]

[models.remote]
base_url = "https://api.example.com/v1"
model = "example-model"
kind = "openai"
api_key_env = "REMOTE_API_KEY"
pool = "remote-api"

[pools.remote-api]
display_name = "Remote API"
provider = "openai"
plan_type = "api"
```

The session's explicit CLI model takes precedence over `default_model`, followed by the CLI's own default. `model_choices` supplies configured suggestions and permits custom IDs. Agents with a non-interactive listing command also discover their available models: Codex runs `codex debug models`, OpenCode runs `opencode models`, and Antigravity runs `agy models`. Claude has no listing command and uses configured choices only. Reeve merges choices with configured models first in configuration order, then discovered models, trimming blanks and removing duplicates, and keeps the "CLI default" and custom ID options. Set `disable_model_discovery = true` under an agent to opt out; discovery is on by default.

The daemon starts the listings when it starts. Listings are cached per agent for about ten minutes and refresh in the background with a ten-second timeout. A failed or timed-out refresh logs a warning and keeps the last successful list; an agent whose CLI is not installed is skipped. Discovery runs only the resolved agent binary, so a repository's `.reeve/config.toml` cannot make it run another command. Recommendations rank configured choices only, not discovered models. Project settings override global settings. Set the named environment variable in the daemon's environment for authenticated endpoints.

Native CLI session resumption can retain CLI state. Clearing a model override to return to the CLI default starts a fresh native session when needed. The Reeve history and workspaces remain available. `model_list` lists configured endpoint aliases with each one's context size, whether it is free and whether its server is reachable. `model_complete` sends a bounded completion to an endpoint, and `model_map` runs one prompt over many files. Attached files share 60% of the model's context; the result lists any file that was cut (`truncated_files`) or left out (`omitted_files`). A `llama_server` model has a default `timeout_sec` of 300. CLI model selectors choose the model used by a coding CLI and use that CLI's authentication.

## Development and testing

Run the deterministic unit and integration suite (uses the in-process `mock` adapter and temporary `git init` repos, requiring no live API or subscription calls):

```sh
go test -race ./...
go vet ./...
go build ./cmd/reeve
```

Run build-tagged live smoke tests against your locally installed `claude`, `opencode`, and `llama-server`:

```sh
go test -tags=smoke -v ./internal/adapter
```

To check a declared local worker end to end (OpenCode driving `llama-server`, usage booked to the local pool, and `model_map`), run the coordinator smoke test. It spends no subscription tokens. `REEVE_SMOKE_LOCAL_URL`, `REEVE_SMOKE_LOCAL_MODEL` and `REEVE_SMOKE_WORKER_MODEL` override the defaults (`http://127.0.0.1:8080`, `qwen4`, `llamacpp/qwen4`).

```sh
go test -tags=smoke -run TestSmokeLocalWorker -v ./internal/coordinator
```

With Node.js 20 or later, rebuild the embedded Vue 3 Web UI after editing files under `web/`.

```sh
cd web && npm install && npm run build
```

Run the Web UI unit tests with `npm test`, which needs Node.js 22.18 or later.

### API schema

The daemon's HTTP/JSON API is described by typed Go structs in `internal/api/types.go`, and every endpoint is declared once in the route table in `internal/api/routes.go`. From those, Reeve generates an OpenAPI 3.1 document ([docs/api/openapi.json](docs/api/openapi.json)) and the Web UI's TypeScript types (`web/src/api.generated.ts`). After changing an API type or route, regenerate both and rebuild the Web UI:

```sh
make schema
cd web && npm run build
```

`go test ./internal/api` fails when either generated file is stale, and checks live responses against their declared types. A running daemon serves the document at `GET /api/v1/schema`, and `reeve schema` (or `reeve schema --ts`) prints it without one.

See [docs/architecture.md](docs/architecture.md) for the full SQLite schema and MCP tool contracts, and [AGENTS.md](AGENTS.md) for codebase invariants.

## Why Reeve?

A reeve was a local official in medieval England who administered a district or oversaw work on a manor. The word survives in *sheriff*, from *shire-reeve*, and is still used for some elected municipal leaders in Canada.

## Licence

Reeve is available under the [MIT License](LICENSE). The embedded Web UI includes Vue under its own [MIT notice](THIRD_PARTY_NOTICES.md).
