# Mousagetes

A single-binary Go harness for coordinating **Claude Code** (`claude`), **OpenAI Codex** (`codex`), **OpenCode** (`opencode`), and **Antigravity** (`agy`), with local **`llama.cpp`** and OpenAI-compatible servers available as delegatable models.

Most multi-agent wrappers either re-implement each tool's agent loop from scratch or tie every git worktree to a single invocation. Mousagetes takes a different split: full coding CLIs keep their own loops, auth, and compaction behind headless JSON streaming, while raw model endpoints (`llama-server`, vLLM, OpenAI-compatible APIs) are exposed as direct completion tools so expensive subscription agents can offload summarisation, log reading, and draft generation to local hardware.

A local Go daemon (`mousagetesd`) owns SQLite state, git worktrees, subscription quota accounting, and a per-run scoped Streamable HTTP MCP server. Both the Bubble Tea TUI and the embedded Vue 3 Web UI talk to that daemon over HTTP/JSON and SSE.

## How it works

You pick one CLI (`claude`, `codex`, `opencode`, or `agy`) as the primary orchestrator and can switch mid-session without losing worktrees, history, or shared memory. Every agent runs headlessly behind the same TUI and Web UI.

Workspaces are decoupled from agent runs. Parallel workers get separate git worktrees automatically, while sequential work can stay in the same worktree across different agents. Before a handoff (say, Codex picking up where Claude Code stopped), Mousagetes snapshots the working tree, including untracked files, to a private git ref (`refs/mousagetes/checkpoints/<id>`) via a temporary index. The incoming agent then starts in that directory with a handoff packet containing recent runs, diff stats, and worktree notes, and you can roll back to any checkpoint if an edit goes wrong.

Shared project memory lives in pure-Go SQLite (`modernc.org/sqlite`) with FTS5 full-text search and is exposed via MCP (`memory_search`, `memory_get`, `memory_list`, `memory_put`, `memory_promote`). Worker writes default to `draft`; only the active orchestrator or the user can promote entries to `canonical`. Because smaller or local models do not always remember to call a memory tool, a byte-budgeted brief of canonical entries is also injected passively at worker startup.

Authority is enforced per run rather than trusted to LLM arguments. Each spawned run receives a short-lived MCP URL token (`/mcp/<run_token>`), and the daemon resolves `(agent, run_id, workspace_id, role)` server-side. Only orchestrator tokens see `fleet_*`, `memory_promote`, and write workspace tools; worker tokens see `memory_*`, `model_*`, and read-only diffs.

## Quota tracking trade-offs

Usage is attributed to a subscription pool (`claude-sub`, `codex-sub`, `agy-sub`, `local-llama`) rather than a CLI binary, so OpenCode backed by your Claude subscription debits the same pool as Claude Code. Because subscription CLIs do not expose a uniform quota API, Mousagetes layers what is available on disk and over the wire, tagging every readout with its provenance (`cli_live`, `rate_limit_snapped`, `manual`, `estimated`, or `local_probe`):

- Codex (`~/.codex/sessions/**/*.jsonl`): reads `event_msg/token_count` `rate_limits` for authoritative 5h and 7d utilisation percentages and exact `resets_at` Unix timestamps (`cli_live`). Expired windows clear automatically instead of showing stale percentages.
- Claude Code (`~/.claude/projects/**/*.jsonl`): aggregates deduplicated per-message token counts across rolling 5h and 7d windows (`cli_live`), capturing sessions run outside Mousagetes too. Reset countdowns snap automatically when a rate-limit error includes a reset hint, or manually via `mousagetes quota calibrate`.
- Antigravity (`agy`): tracks `stream-json` token usage (`input`, `output`, `thinking`, `cache_read`) and rate-limit hints. Personal Google AI Pro/Ultra plans use `plan_type = "sub_5h_7d"`; Google Workspace Team plans should use `plan_type = "sub_shared"` so consumer 5h/7d timers are never shown.
- Local `llama-server`: polls `/props` and `/slots` for active slot utilisation, loaded model path, and `n_ctx` (`local_probe`).

## Requirements

- Go 1.27+ (builds with `CGO_ENABLED=0`; SQLite is pure Go)
- `git`
- At least one supported CLI (`claude`, `opencode`, `codex`, or `agy`) on your `PATH`, plus optionally `llama-server` or an OpenAI-compatible server
- Node.js 20+ only if you plan to modify the Vue 3 frontend under `web/` (`web/dist` is already built and embedded via `//go:embed`)

## Install and run

```sh
go install ./cmd/mousagetes
```

Or build locally in this repository:

```sh
go build -o mousagetes ./cmd/mousagetes
```

Run from inside any git repository:

```sh
# Launch the Bubble Tea TUI (attaches to mousagetesd if running, or starts an embedded daemon)
mousagetes

# Start or attach to the daemon and open the embedded Vue 3 Web UI at http://127.0.0.1:7420
mousagetes web

# Run the background daemon explicitly (TUI and Web UI stay live in sync)
mousagetes daemon

# Inspect installed CLIs, models, and quota pools
mousagetes status
mousagetes quota probe
mousagetes quota calibrate --window 5h --resets-in 3h15m claude-sub

# Manage shared project memory and worktrees from the shell
mousagetes memory put arch/sqlite decision "Use WAL mode and SetMaxOpenConns(1)"
mousagetes memory search sqlite
mousagetes worktree list
mousagetes worktree diff wt/auth-refactor
mousagetes worktree approve-merge mrg_123456789abc
```

Inside the TUI: `Ctrl+O` opens the orchestrator switcher, `Ctrl+B` toggles the side drawer, `Tab` moves focus between the prompt and drawer (`1` Worktrees, `2` Memory, `3` Quotas), and `/help` lists the slash commands (`/orchestrator`, `/handoff`, `/diff`, `/memory`, `/merge`, `/quota probe`, `/quota calibrate`).

## Configuration

Mousagetes loads built-in defaults, overlays `~/.config/mousagetes/config.toml` if present, and overlays `.mousagetes/config.toml` inside the active repository.

```toml
[daemon]
listen = "127.0.0.1:7420"
default_orchestrator = "claude"
require_merge_approval = true   # set false to allow orchestrator auto-merges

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
pool = "claude-sub"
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

When an adapter must write an MCP config inside a worktree (such as `.agents/mcp_config.json` for `agy`), Mousagetes registers that path in the repository's private `.git/info/exclude` and cleans up the injected file when the run exits, so tracked `.gitignore` files and worktree diffs stay clean.

## Development and testing

Run the deterministic unit and integration suite (uses the in-process `mock` adapter and temporary `git init` repos, requiring no live API or subscription calls):

```sh
go test -race ./...
go vet ./...
go build ./cmd/mousagetes
```

Run build-tagged live smoke tests against your locally installed `claude`, `opencode`, and `llama-server`:

```sh
go test -tags=smoke -v ./internal/adapter
```

Rebuild the embedded Vue 3 Web UI after editing files under `web/`:

```sh
cd web && npm install && npm run build
```

See [docs/architecture.md](docs/architecture.md) for the full SQLite schema and MCP tool contracts, and [AGENTS.md](AGENTS.md) for codebase invariants.
