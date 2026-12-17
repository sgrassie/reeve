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
- **Quota tracked by subscription pool**: Multiple CLIs sharing one subscription (for example, Claude Code and OpenCode backed by Claude) debit the same `quota_pool`.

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
```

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
  - `fleet_delegate(agent, prompt, workspace_mode, workspace_name?, model?, safety_tier?, async?)`: Runs a worker in a new worktree, an existing worktree (taking its write lock), or read-only mode.
  - `fleet_handoff(workspace_name, to_agent, instruction, model?, create_checkpoint=true)`: Creates a git checkpoint, builds a Handoff Packet (diff summary, recent checkpoints, workspace memory, instruction), and starts `to_agent` in that same worktree.
  - `fleet_task_status(run_id)` / `fleet_wait(run_ids[], timeout_sec?)` / `fleet_message_worker(run_id, message)` / `fleet_cancel(run_id)`.
- **Workspaces (`workspace_*`)**:
  - `workspace_list()`, `workspace_diff(workspace_name, against="base"|"last_checkpoint")`, `workspace_checkpoint(workspace_name, summary)`, `workspace_rollback(workspace_name, checkpoint_id)`.
  - `workspace_merge(workspace_name, strategy="squash"|"ff"|"merge")`: Merges immediately when `require_merge_approval = false`, or queues a `pending_merges` entry for user confirmation in the TUI/Web UI when `true`.
- **Memory (`memory_*`)**:
  - `memory_search(query, kind?, status?, limit=10)`, `memory_get(topic_key)`, `memory_list(kind?, status?)`.
  - `memory_put(topic_key, kind, content, tags?, workspace_name?)`: Workers write `draft`; the orchestrator writes `canonical`.
  - `memory_promote(id, status="canonical"|"archived")`: Orchestrator/user only.
  - Passive bootstrap: Reeve prepends a compact, token-budgeted Project Brief (canonical decisions + active handoff packet) to every worker prompt.
- **Models (`model_*`)**:
  - `model_list`: Lists configured endpoint aliases. These are separate from CLI model choices.
  - `model_complete(model, prompt, system?, context_files?, max_tokens?, json_mode?)`: Direct completion against `llama.cpp` or any configured OpenAI-compatible server with token logging.

Delegated CLI runs and model calls are persisted as child runs of the requesting run, with status and output available to the chat and inspector. The daemon derives authority from the scoped token and records run identity server-side. Workers cannot delegate through `fleet_*` or promote memory. Writable workers use separate worktrees with a single writer lock.

## 4. Adapters & Quota Engine

Each CLI adapter implements `AgentAdapter` (`ID`, `Health`, `StartRun`, `ProbeQuota`):

| Adapter | Invocation | Resume | MCP Injection | `worktree_auto` Safety |
| :--- | :--- | :--- | :--- | :--- |
| `claude` | `claude -p --output-format stream-json --verbose` | `--resume <id>` | `--mcp-config <tmpfile>` | `--permission-mode acceptEdits` |
| `opencode` | `opencode run --format json` | `--session <id>` | Temp config / `OPENCODE_CONFIG` | Auto-approve edits in worktree |
| `agy` | `agy -p --output-format stream-json` | `--conversation <id>` | `.agents/mcp_config.json` (excluded in `.git/info/exclude`) | `--mode accept-edits --sandbox` |
| `codex` | `codex exec --json` | `codex exec resume <id>` | `-c mcp_servers...` / temp config | `--sandbox workspace-write` |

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
pool = "claude-sub"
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

An explicit session model overrides the agent's `default_model`. With neither set, the CLI chooses its default. `model_choices` supplies picker suggestions and accepts custom IDs. Clearing an override for the CLI default can start a fresh native session to avoid retaining the old model. The Reeve session and workspaces persist. Project configuration overlays global configuration, and the daemon reads endpoint credentials from the named environment variable.

The Web UI picker selects the orchestrator and CLI model. Chat panels expand to show tool details and live child-run output. The Run inspector lists child runs and lets users draft a delegation request in the prompt. In the TUI, `Ctrl+O` opens the switcher, Enter selects an agent, and Tab cycles its model choices. The `/orchestrator <agent> [model-id]` command also switches directly.

## 6. Phased Plan

1. **Phase 1**: Go module, TOML config, SQLite store + FTS5 memory, `gitwt` worktree/checkpoint/handoff manager, scoped MCP server, `mock`/`claude`/`opencode` adapters, `llama.cpp`/OpenAI model delegator, daemon HTTP/SSE API, and CLI subcommands.
2. **Phase 2**: `agy` and `codex` adapters plus full subscription quota/reset engine (`cli_live` probes, rate-limit timestamp snapping, `llama-server` telemetry, manual calibration).
3. **Phase 3**: Bubble Tea TUI (orchestrator chat, worker panes, handoff controls, live quota bar).
4. **Phase 4**: Embedded Vue 3 + TypeScript + Vite Web UI (`//go:embed`).
