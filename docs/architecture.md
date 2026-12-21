# Reeve Architecture & Implementation Plan

A single-binary Go harness (`reeve`) that orchestrates **Claude Code**, **Codex**, **OpenCode**, and **Antigravity (`agy`)** behind a unified TUI and embedded Vue 3 Web UI, with **local `llama.cpp` / OpenAI-compatible models** available as delegatable workers, **shared SQLite + MCP project memory**, **automated git worktree handoffs**, and **subscription quota/reset tracking**.

## 1. High-Level Architecture

Reeve runs a local daemon (`reeved`, auto-started by the CLI) that owns all state, subprocess supervision, git worktrees, and a local MCP control plane. Both the Bubble Tea TUI and the embedded Vue 3 Web UI are thin clients consuming the same HTTP/JSON and SSE API.

```mermaid
flowchart TD
    TUI["Bubble Tea TUI"] --> API["Daemon HTTP + SSE API"]
    Web["Embedded Vue 3 Web UI"] --> API
    CLI["CLI Subcommands"] --> API

    subgraph Daemon["reeved (Go)"]
        API --> Core["Session & Run Coordinator"]
        Core --> WT["Git Worktree & Checkpoint Manager"]
        Core --> Mem["Shared Memory (SQLite + FTS5)"]
        Core --> Quota["Subscription Pool & Quota Engine"]
        Core --> MCP["Scoped Local MCP Server"]
        Core --> Bus["Live Event Bus"]
        Bus --> API
    end

    MCP <--> Orch["Active Orchestrator (Headless CLI)"]
    MCP <--> W1["Worker: Claude Code"]
    MCP <--> W2["Worker: Codex"]
    MCP <--> W3["Worker: OpenCode"]
    MCP <--> W4["Worker: Antigravity (agy)"]
    MCP --> Models["Delegatable Models (llama.cpp / OpenAI API)"]

    Orch --> Quota
    W1 --> Quota
    W2 --> Quota
    W3 --> Quota
    W4 --> Quota
    Models --> Quota
```

### Core design decisions

- **Unified UI, headless orchestrator**: Whichever agent is selected as primary orchestrator runs headlessly turn-by-turn with structured JSON streaming and native session resumption. Switching the orchestrator mid-project changes only the backend adapter, not the UI, worktrees, or memory.
- **Workspaces decoupled from agent runs**: A git worktree (`Workspace`) outlives any individual agent invocation. Parallel tasks get separate worktrees; sequential cross-agent handoffs share the same worktree with automatic git checkpoints between runs.
- **Per-run scoped MCP tokens**: Every spawned agent receives a unique local MCP endpoint (`http://127.0.0.1:<port>/mcp/<run_token>`). Reeve derives `(agent, run_id, workspace_id, role)` server-side so only the orchestrator sees `fleet_*` tools and memory writes carry verified provenance.
- **Quota tracked by subscription pool**: Multiple CLIs sharing one subscription debit the same `quota_pool`. OpenCode defaults to its own `opencode-sub` pool; point `[agents.opencode]` at `claude-sub` when it is backed by your Claude subscription.

## 2. Core Data Model (SQLite + FTS5)

Stored at `~/.local/share/reeve/reeve.db` (global pools, quota ledger, project registry) with optional per-project export to `.reeve/MEMORY.md`. Uses pure-Go `modernc.org/sqlite` in WAL mode.

```sql
CREATE TABLE projects (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL,
    root_path            TEXT NOT NULL UNIQUE,
    default_branch       TEXT NOT NULL,
    default_orchestrator TEXT NOT NULL,
    created_at           DATETIME NOT NULL
);

CREATE TABLE workspaces (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id),
    name        TEXT NOT NULL,           -- e.g. "main", "wt/auth-refactor"
    path        TEXT NOT NULL UNIQUE,    -- absolute directory path
    branch      TEXT NOT NULL,
    base_commit TEXT NOT NULL,
    is_main     BOOLEAN NOT NULL DEFAULT 0,
    lock_run_id TEXT,                    -- non-null while a write-enabled run holds lock
    status      TEXT NOT NULL,           -- active | merged | archived
    created_at  DATETIME NOT NULL
);

CREATE TABLE checkpoints (
    id           TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    run_id       TEXT,
    git_ref      TEXT NOT NULL,          -- refs/reeve/checkpoints/<id>
    commit_sha   TEXT NOT NULL,
    diff_stat    TEXT NOT NULL,
    summary      TEXT NOT NULL,
    created_at   DATETIME NOT NULL
);

CREATE TABLE sessions (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL REFERENCES projects(id),
    title               TEXT NOT NULL,
    orchestrator_agent  TEXT NOT NULL,   -- claude | codex | opencode | agy
    orchestrator_model  TEXT,
    orchestrator_ext_id TEXT,            -- native CLI session/conversation ID
    status              TEXT NOT NULL,   -- idle | running | error
    created_at          DATETIME NOT NULL,
    updated_at          DATETIME NOT NULL
);

CREATE TABLE runs (
    id            TEXT PRIMARY KEY,
    session_id    TEXT NOT NULL REFERENCES sessions(id),
    workspace_id  TEXT NOT NULL REFERENCES workspaces(id),
    parent_run_id TEXT REFERENCES runs(id),
    agent_id      TEXT NOT NULL,         -- claude | codex | opencode | agy | model:<name>
    model         TEXT,
    role          TEXT NOT NULL,         -- orchestrator | worker | model_call
    safety_tier   TEXT NOT NULL,         -- read_only | worktree_auto | full
    external_id   TEXT,                  -- native CLI resume ID
    status        TEXT NOT NULL,         -- queued | running | completed | failed | cancelled
    prompt        TEXT NOT NULL,
    final_output  TEXT,
    error_text    TEXT,
    started_at    DATETIME NOT NULL,
    ended_at      DATETIME
);

CREATE TABLE run_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id       TEXT NOT NULL REFERENCES runs(id),
    seq          INTEGER NOT NULL,
    kind         TEXT NOT NULL,          -- text | thought | tool_call | tool_result | usage | handoff | status | error
    payload_json TEXT NOT NULL,
    created_at   DATETIME NOT NULL
);

CREATE TABLE memory_entries (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id),
    workspace_id TEXT REFERENCES workspaces(id),
    topic_key    TEXT NOT NULL,          -- e.g. "arch/auth-middleware"
    kind         TEXT NOT NULL,          -- decision | fact | pitfall | handoff | todo
    status       TEXT NOT NULL,          -- draft | canonical | archived
    content      TEXT NOT NULL,
    tags_json    TEXT NOT NULL DEFAULT '[]',
    author_agent TEXT NOT NULL,
    run_id       TEXT REFERENCES runs(id),
    created_at   DATETIME NOT NULL,
    updated_at   DATETIME NOT NULL
);

CREATE VIRTUAL TABLE memory_fts USING fts5(
    topic_key, content, tags_json,
    content='memory_entries', content_rowid='rowid'
);

CREATE TABLE quota_pools (
    id            TEXT PRIMARY KEY,      -- e.g. "claude-sub", "codex-sub", "agy-sub", "local-llama"
    display_name  TEXT NOT NULL,
    provider      TEXT NOT NULL,
    plan_type     TEXT NOT NULL,         -- sub_5h_7d | sub_shared | local | api
    soft_limit_5h INTEGER,
    soft_limit_7d INTEGER,
    config_json   TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE usage_events (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    pool_id            TEXT NOT NULL REFERENCES quota_pools(id),
    agent_id           TEXT NOT NULL,
    model              TEXT,
    project_id         TEXT REFERENCES projects(id),
    run_id             TEXT REFERENCES runs(id),
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    thinking_tokens    INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    duration_ms        INTEGER NOT NULL DEFAULT 0,
    created_at         DATETIME NOT NULL
);

CREATE TABLE quota_snapshots (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    pool_id         TEXT NOT NULL REFERENCES quota_pools(id),
    window_kind     TEXT NOT NULL,       -- 5h | 7d | shared | local
    utilization_pct REAL,
    resets_at       DATETIME,
    source          TEXT NOT NULL,       -- cli_live | rate_limit_snapped | manual | estimated | local_probe
    raw_meta_json   TEXT NOT NULL DEFAULT '{}',
    observed_at     DATETIME NOT NULL
);

CREATE TABLE pending_merges (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id),
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    run_id       TEXT REFERENCES runs(id),
    strategy     TEXT NOT NULL,          -- squash | ff | merge
    status       TEXT NOT NULL,          -- pending | approved | rejected
    created_at   DATETIME NOT NULL,
    resolved_at  DATETIME
);

CREATE TABLE run_processes (
    run_id     TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE,
    pid        INTEGER NOT NULL,
    started_at TEXT NOT NULL             -- OS-reported process start time, used to detect pid reuse
);
```

`run_processes` holds the agent subprocess identity of each live run so a restarted daemon can find and verify leftovers.

## 3. Scoped MCP Control Plane

Served over Streamable HTTP via `github.com/modelcontextprotocol/go-sdk` at `http://127.0.0.1:<port>/mcp/<run_token>`.

| Namespace | Orchestrator | Worker | Purpose |
| :--- | :---: | :---: | :--- |
| `memory_*` | Yes | Yes (draft writes only) | Read, search, and write shared project memory |
| `model_*` | Yes | Yes | Delegate bounded subtasks to `llama.cpp` / OpenAI endpoints |
| `workspace_*` | Yes | Read-only (`list`/`diff`) | Manage git worktrees, checkpoints, diffs, and merges |
| `fleet_*` | Yes | No | Spawn, message, hand off, and cancel worker agents |

### Tools

- **Fleet (`fleet_*`, orchestrator only)**:
  - `fleet_list_agents()`: Configured CLI agents, health, active runs, quota pool status/resets, and available delegatable models.
  - `fleet_recommend_agent(prompt)`: Ranks installed CLI agent and model choices for a task using configured strengths, project history and quota. Returns `task_kind` and `candidates` with agent IDs, models, pools, blocked status and reasons. The project comes from the calling run's token.
  - `fleet_delegate(agent, prompt, workspace_mode, workspace_name?, model?, safety_tier?, async?)`: Runs a worker in a new worktree, an existing worktree (taking its write lock), or read-only mode.
  - `fleet_handoff(workspace_name, to_agent, instruction, model?, create_checkpoint=true)`: Creates a git checkpoint, builds a Handoff Packet (diff summary, recent checkpoints, workspace memory, instruction), and starts `to_agent` in that same worktree.
  - `fleet_task_status(run_id)` / `fleet_message_worker(run_id, message)` / `fleet_cancel(run_id)`.
  - `fleet_wait(run_ids[], timeout_sec?)`: Blocks until every listed delegated run of the calling session has completed, failed or been cancelled, or the timeout passes. `timeout_sec` defaults to 300 and is clamped to 1800. Returns `{timed_out, runs: [{run_id, status, output, error}]}`; duplicate IDs are collapsed.
- **Workspaces (`workspace_*`)**:
  - `workspace_list()`, `workspace_diff(workspace_name, against="base"|"last_checkpoint")`, `workspace_checkpoint(workspace_name, summary)`, `workspace_rollback(workspace_name, checkpoint_id)`.
  - `workspace_merge(workspace_name, strategy="squash"|"ff"|"merge")`: Merges immediately when `require_merge_approval = false`, or queues a `pending_merges` entry for user confirmation in the TUI/Web UI when `true`.
- **Memory (`memory_*`)**:
  - `memory_search(query, kind?, status?, limit=10)`, `memory_get(topic_key)`, `memory_list(kind?, status?)`.
  - `memory_put(topic_key, kind, content, tags?, workspace_name?)`: Workers write `draft`; the orchestrator writes `canonical`.
  - `memory_promote(id, status="canonical"|"archived")`: Orchestrator/user only. Over MCP it is limited to entries in the caller's own project; the user's HTTP route is not.
  - Passive bootstrap: Reeve prepends a compact, token-budgeted Project Brief (canonical decisions + active handoff packet) to every worker prompt.
- **Models (`model_*`)**:
  - `model_list`: Lists configured endpoint aliases. These are separate from CLI model choices. Each entry carries `context_tokens` (configured, else the last probed `n_ctx`, else 0), `free` (its pool's plan type is `local`), `max_parallel`, `worker_agent`/`worker_model` when a worker is declared, and `reachable` once a probe has run.
  - `model_complete(model, prompt, system?, context_files?, max_tokens?, json_mode?)`: Direct completion against `llama.cpp` or any configured OpenAI-compatible server with token logging. Attached files share one budget of 60% of `context_tokens` at 3 bytes per token, in order; with the context unknown, each file is cut at 32 KB. The result lists `truncated_files` and `omitted_files`. Each call is bounded by the model's `timeout_sec`.
  - `model_map(model, prompt, files[], system?, max_tokens?, json_mode?)`: Runs `prompt` once per file (at most 40), serially, each as its own `model_call` run under the caller. Returns `{results: [{file, content, error?, truncated?}], remaining_files?, input_tokens, output_tokens}`. A failed file is recorded in its entry and does not stop the rest; a file that is not text is an error entry and costs no model call. After 240 s the call returns what it has and lists the files not done in `remaining_files`.

### Local-first routing

A `[models.<alias>]` entry may declare a worker with `worker_agent` and `worker_model`: the CLI agent and model string that drive that model through the CLI's own agent loop. `Config.WorkerModel(agent, model)` is the single test for "this run is a local worker run". It decides four things.

- **Pool.** The run's usage and rate-limit snapshots are attributed to the model's pool, not the CLI's.
- **Concurrency.** Each declaring alias has a semaphore sized by `max_parallel` (1 by default for `llama_server`). A worker run takes its local permit first and a global worker slot second, so runs queued for a busy server hold no slot a paid worker could use. `model_complete` and `model_map` take no permit: the server queues requests itself, and a local worker calling `model_complete` would otherwise wait on its own permit.
- **Routing.** `fleet_recommend_agent` adds one candidate per declared worker with `free` and `context_tokens`. In a task kind listed in `worker_strengths` it scores +30, and +25 more on a `local` plan pool. Local pools are exempt from the quota-pressure penalty (a busy slot is a queue). The candidate is `blocked` when the server's `/health` does not answer within one second. `local_guidance` states in one sentence what to do with the result.
- **Briefs.** A local worker gets a short brief and a 1,024-byte project brief. Paid workers are told to offload reading to the local model and to pass that on to sub-agents. The orchestrator is told to plan small, route locally first, verify, and escalate. All of this appears only while the local model's last probe succeeded.

`runs.escalated_at` records that a local worker's worktree was handed to a non-local agent by `fleet_handoff`. Only the first run of the unbroken series of local runs before the handoff is marked: the delegated task, not the corrections sent to it with `fleet_message_worker`, so one failed task counts once and under its own kind. Routing history counts an escalated run as a failure although the run itself completed, and weighs history twice as heavily for a free candidate. The +30 and +25 preference is withheld once at least three similar runs are on record and fewer than half completed without escalation, which ranks the local worker below an unpressured paid candidate for that kind of task. Outcomes older than 30 days no longer count, so the preference returns.

`GET /api/v1/quota` returns `offload` beside `pools`: for `24h` and `7d`, `local_tokens`, `local_generated`, `paid_generated` and `local_share_pct`. The share is of generated tokens (output plus thinking), because input counts are not comparable between pools.

Delegated CLI runs and model calls are persisted as child runs of the requesting run, with status and output available to the chat and inspector. The daemon derives authority from the scoped token and records run identity server-side. Workers cannot delegate through `fleet_*` or promote memory. Writable workers use separate worktrees with a single writer lock.

### Run lifecycle

Orchestrator turns (`SendPrompt`) and asynchronous delegations are owned by the daemon, not the request that started them: they derive their context from the coordinator's base context, so a closed HTTP, SSE or MCP client does not cancel them. Synchronous delegations and `model_complete` calls derive their context from the request and end with it. `CancelRun` (including `fleet_cancel`) or daemon shutdown stops any live run. A cancelled run releases its workspace lock only after the agent subprocess has exited, so a second writer never starts beside a surviving process.

**Shutdown.** On `SIGINT`/`SIGTERM` the daemon calls `Coordinator.Shutdown`, which cancels every live run and waits for them, bounded by 10 s. Each run is finished as cancelled; a writable run in a non-`main` worktree gets a checkpoint, and every writable run releases its write lock. Runs requested after shutdown has begun are recorded and finish as cancelled without invoking their agent. The HTTP server is stopped afterwards.

**Recovery.** If the daemon dies without shutting down (crash, `SIGKILL`, power loss), the next start runs `Coordinator.RecoverInterrupted` once, after binding the listen address and before serving. Recovery runs only in the daemon that holds the database lock: an exclusive, non-blocking `flock` on `<db_path>.lock`, which every daemon entry point (`reeve daemon`, `reeve web`, and the TUI's embedded daemon) takes before it opens the store and keeps until the store is closed. Recovery never runs from `store.Open`. It does the following, logging failures and continuing:

1. Terminates leftover agent process groups listed in `run_processes`, only where the OS-reported start time still matches the recorded one, so a recycled pid is never signalled. If a recorded pid belongs to a live process whose start time cannot be read or does not match, recovery logs a warning and leaves the process alone.
2. Releases every workspace write lock. Beforehand, a locked workspace other than `main` whose path still exists is checkpointed with the summary `recovered after daemon restart`.
3. Marks every `running` or `queued` run as `failed` with the error text `interrupted by daemon restart`.
4. Returns `running` sessions to `idle`, keeping their native external session IDs so they can be resumed.
5. Deletes the `run_processes` rows.

A daemon that cannot take the lock logs a warning that another Reeve daemon is using the database, skips recovery, and starts as normal. Which address a daemon listens on does not affect this: two daemons can share one database while they listen on different addresses.

## 4. Adapters & Quota Engine

Each CLI adapter implements `AgentAdapter` (`ID`, `Health`, `StartRun`, `ProbeQuota`):

| Adapter | Invocation | Resume | MCP Injection | `worktree_auto` Safety |
| :--- | :--- | :--- | :--- | :--- |
| `claude` | `claude -p --output-format stream-json --verbose` | `--resume <id>` | `--mcp-config <tmpfile>` | `--permission-mode acceptEdits` plus `--settings` allow rules scoped to the worktree |
| `opencode` | `opencode run --format json` | `--session <id>` | Temp config / `OPENCODE_CONFIG` | Auto-approve edits in worktree |
| `agy` | `agy -p --output-format stream-json` | `--conversation <id>` | `.agents/mcp_config.json` (excluded in `.git/info/exclude`) | `--mode auto --sandbox` plus a `read_file(<worktree>)` rule |
| `codex` | `codex exec --json` | `codex exec resume <id>` | `-c mcp_servers...` / temp config | `--sandbox workspace-write` |

Each adapter raises its CLI's limit on a single MCP tool call to 1,900 s for the reeve server, in the per-run configuration it already writes: `mcp_servers.reeve.tool_timeout_sec` for Codex, `timeoutSeconds` for Antigravity, and the `CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` environment variable for Claude Code (left alone if the user set it in reeve's configuration or in the daemon's environment; the overall `MCP_TOOL_TIMEOUT` defaults to about 28 hours and is not changed). OpenCode's default already exceeds this. Without it a CLI can give up on `fleet_wait` (up to 1,800 s) or on a slow local model call while reeve is still working.

The Claude adapter pre-approves the scoped MCP tools for the run's role through `--allowedTools`. For the orchestrator, `workspace_merge` is pre-approved only when `require_merge_approval = true`: the call then queues a pending merge and the user's approval lands it. When `require_merge_approval = false` the tool is withheld, so a Claude orchestrator cannot merge into the base branch directly. The other `workspace_*` and `fleet_*` tools are pre-approved in both cases. A test in `internal/mcpserver` keeps the list in step with the registered tools.

Headless runs cannot prompt, so a permission mode alone is not enough. The Claude and Antigravity adapters also pass explicit allow rules in `--settings`, scoped to the run's worktree. Each path is given as passed and with symlinks resolved, because on macOS `/var` and `/tmp` are links into `/private`:

- Every tier except `full` may read the worktree: `Read(//<worktree>/**)` for Claude and `read_file(<worktree>)` for Antigravity. Without this rule, Antigravity refuses to read a linked worktree's `.git` file.
- `worktree_auto` also lets Claude edit files in the worktree (`Edit(//<worktree>/**)`) and run the build and test commands `go build`, `go test`, `go vet`, `gofmt`, `make`, `npm test`, `npm run` and `npm ci`. Claude's OS-level Bash sandbox is enabled (`sandbox.enabled = true`, `autoAllowBashIfSandboxed = false`, `allowUnsandboxedCommands = false`) so those commands cannot write outside the worktree either. Writes outside the worktree still need approval, so a headless run refuses them.
- `read_only` gives no edit or command rules beyond Antigravity's read-only git commands.
- `full` keeps `--dangerously-skip-permissions`. No other tier falls back to it.

Agent subprocesses do not inherit the variables of a Claude Code session that the daemon was started from (`CLAUDECODE`, `CLAUDE_CODE_SESSION_*`, `CLAUDE_CODE_BRIDGE_*` and similar). `CLAUDE_CODE_BRIDGE_CHILD_HELD_TO_AUTO` replaced the worker's `--permission-mode`, so Claude refused writes in its own worktree. A variable set in an agent's `env` in reeve's configuration is still passed.

When a headless CLI refuses a tool call, the adapter reports it to the orchestrator in one line that names each tool and its path or command, for example `agy was denied permission in headless mode: read_file /path/.git`. Claude reports refusals in `permission_denials` in its result. The adapter adds that line to the run's output, or fails the run if there is no other output. For Antigravity, the line comes from the error of the refused tool step.

Quota truth hierarchy per pool: `cli_live` > `rate_limit_snapped` > `manual` (`reeve quota calibrate`) > `estimated` (SQLite rolling 5h/7d ledger), plus `local_probe` (`/props`, `/slots`) for `llama-server`.

## 5. Configuration Example

Global defaults in `~/.config/reeve/config.toml`; project overrides in `.reeve/config.toml`.

```toml
[daemon]
listen = "127.0.0.1:7420"
default_orchestrator = "claude"
require_merge_approval = true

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
plan_type = "sub_5h_7d"

[pools.local-llama]
display_name = "Local llama.cpp"
provider = "llama.cpp"
plan_type = "local"

[agents.claude]
binary = "claude"
pool = "claude-sub"
default_model = "claude-fable-5-2"
model_choices = ["claude-fable-5-2"]
default_safety = "worktree_auto"

[agents.opencode]
binary = "opencode"
pool = "opencode-sub"
default_safety = "worktree_auto"

[agents.codex]
binary = "codex"
pool = "codex-sub"
default_model = "gpt-6.3-astra"
model_choices = ["gpt-6.3-astra"]
default_safety = "worktree_auto"

[agents.agy]
binary = "agy"
pool = "agy-sub"
default_safety = "worktree_auto"

[models.local-qwen]
base_url = "http://127.0.0.1:8080/v1"
model = "qwen2.5-coder-32b"
pool = "local-llama"
kind = "llama_server"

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

An explicit session model overrides the agent's `default_model`. With neither set, the CLI chooses its default. `model_choices` supplies picker suggestions and accepts custom IDs. Agents that expose a non-interactive model listing also supply discovered choices: Codex parses `codex debug models` (visible models only), OpenCode parses `opencode models` (one ID per line), and Antigravity parses `agy models` (`id<TAB>display name`). Claude has no listing command and uses configured choices only. The coordinator merges configured entries first in configuration order, then discovered models, trimming blanks and deduplicating. Setting `disable_model_discovery = true` under an agent opts out; discovery is on by default.

Discovered lists are fetched when the daemon starts, cached per agent for 10 minutes and refreshed asynchronously when `Fleet()` runs with a 10-second timeout and process-group cancellation. Failures log a warning and retain the last successful list; uninstalled agents are skipped. Discovery invokes only the resolved adapter binary, so project configuration cannot introduce commands. Picker suggestions include configured and discovered IDs, while recommendations rank configured choices only. Clearing an override for the CLI default can start a fresh native session to avoid retaining the old model. The Reeve session and workspaces persist. Project configuration overlays global configuration, and the daemon reads endpoint credentials from the named environment variable.

The Web UI picker selects the orchestrator and CLI model; long lists are filterable and grouped by provider. Chat panels expand to show tool details and live child-run output. The Run inspector lists child runs and lets users draft a delegation request in the prompt. In the TUI, `Ctrl+O` opens the switcher, Enter selects an agent, and Tab cycles its model choices; Up and Down scroll a long list and typing filters it. The `/orchestrator <agent> [model-id]` command also switches directly. Scriptable commands use `reeve chat --orchestrator <agent> --model <model-id>`.

## 6. Phased Plan

1. **Phase 1**: Go module, TOML config, SQLite store + FTS5 memory, `gitwt` worktree/checkpoint/handoff manager, scoped MCP server, `mock`/`claude`/`opencode` adapters, `llama.cpp`/OpenAI model delegator, daemon HTTP/SSE API, and CLI subcommands.
2. **Phase 2**: `agy` and `codex` adapters plus full subscription quota/reset engine (`cli_live` probes, rate-limit timestamp snapping, `llama-server` telemetry, manual calibration).
3. **Phase 3**: Bubble Tea TUI (orchestrator chat, worker panes, handoff controls, live quota bar).
4. **Phase 4**: Embedded Vue 3 + TypeScript + Vite Web UI (`//go:embed`).
