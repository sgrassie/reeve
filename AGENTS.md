# AGENTS.md

Guidance for coding agents working in `reeve`.

## What this repo is

`reeve` is a single-binary Go harness that orchestrates multiple coding CLIs (`claude`, `codex`, `opencode`, `agy`) and delegatable OpenAI-compatible model servers (including local `llama-server`).

A local Go daemon (`reeved`) owns SQLite state, git worktrees, subscription quota accounting, and a scoped Streamable HTTP MCP server. Both the Bubble Tea TUI and the embedded Vue 3 Web UI talk to the daemon over HTTP/JSON and SSE. See `docs/architecture.md` for the full schema, MCP contracts, and phased plan.

## Repository layout

- `cmd/reeve/` - CLI entrypoint (`tui`, `daemon`, `web`, `status`, `quota`, `worktree`, `memory`, `attach`, plus the scriptable `ls`, `events`, `prompt`, `run read` and `wait`). `worktree shell` and `attach` hold an interactive lease (`store.InteractiveLease`): a worktree write lock, or a busy session, that is checkpointed and released on exit.
- `internal/cli/` - Scriptable subcommands that drive a running `reeved` through `internal/client`.
- `internal/config/` - TOML config loading (`~/.config/reeve/config.toml` + `.reeve/config.toml`).
- `internal/store/` - Pure-Go SQLite (`modernc.org/sqlite`) schema, migrations, and FTS5 memory queries.
- `internal/gitwt/` - Git worktree lifecycle, write locks, checkpoint refs, diffs, rollbacks, and merges.
- `internal/events/` - In-process pub/sub event bus backed by `run_events`.
- `internal/quota/` - Subscription pool ledger, 5h/7d rolling windows, reset-timestamp snapping, and probes.
- `internal/mcpserver/` - Per-run scoped Streamable HTTP MCP server (`github.com/modelcontextprotocol/go-sdk`).
- `internal/adapter/` - `AgentAdapter` interface plus `claude`, `opencode`, `agy`, `codex`, and `mock` adapters.
- `internal/models/` - OpenAI-compatible completion client and `llama-server` (`/props`, `/slots`) telemetry.
- `internal/coordinator/` - Session orchestration, worker delegation, and cross-agent handoff packets.
- `internal/attention/` - Pure derivation of needs-attention state for sessions and projects.
- `internal/api/` - Daemon HTTP/JSON + SSE API and `//go:embed` handler for the compiled Vue 3 bundle. Endpoints are declared once in `routes.go` with typed bodies from `types.go`; never write a `map[string]any` response.
- `internal/apischema/` - Builds the OpenAPI document and TypeScript types from the Go API types.
- `internal/tui/` - Bubble Tea terminal interface.
- `internal/tunnel/` - SSH port forward to a remote reeved for `reeve connect`. One ssh process forwards the port and reads the token via `reeve token`; its stdin is a pipe so it cannot outlive reeve.
- `web/` - Vue 3 + TypeScript + Vite SPA built into `web/dist`.

## Non-negotiable invariants

1. **Workspaces are decoupled from runs.** Never bind a git worktree's lifetime 1:1 to a single agent invocation. Multiple agents (e.g. Claude Code followed by Codex) must be able to run sequentially in the same worktree with automatic checkpoint refs between handoffs. Enforce a single writer lock per workspace; allow concurrent readers.
2. **Per-run MCP tokens enforce authority.** Every spawned agent gets a scoped MCP URL (`/mcp/<run_token>`). Never trust an LLM argument to identify `author_agent`, `run_id`, or `role`. Only orchestrator tokens expose `fleet_*` and `memory_promote`; worker tokens see `memory_*`, `model_*`, and read-only workspace inspection.
3. **Memory write governance.** Worker writes default to `status = "draft"`. Only the orchestrator or the user can promote entries to `canonical` or write `canonical` directly.
4. **Never dirty user worktrees.** When an adapter must place an MCP config file inside a worktree (such as `.agents/mcp_config.json`), register that path in that worktree's private `.git/info/exclude` and remove injected files on teardown. Never edit the repository's tracked `.gitignore`.
5. **Merge approval is configurable.** `workspace_merge` must honour `require_merge_approval` (global or per-project). When enabled, queue a pending approval rather than merging directly into the base branch.
6. **Quota belongs to pools, not binaries.** Attribute usage to a `quota_pool` (e.g. `claude-sub`, `codex-sub`, `agy-sub`, `local-llama`). Tag every quota readout with its provenance (`cli_live`, `rate_limit_snapped`, `manual`, `estimated`, `local_probe`). Never display consumer 5h/7d countdown timers on `sub_shared` Workspace pools.
7. **Zero CGO in Go builds.** Keep SQLite on `modernc.org/sqlite` so `go build` produces a single static binary without a C toolchain.

## Conventions

- Go 1.27+ (`go.mod` module `github.com/stuart/reeve`). Prefer stdlib (`net/http`, `context`, `log/slog`, `testing`) before adding dependencies.
- Keep `internal/adapter` CLI invocations behind the `AgentAdapter` interface and test orchestration deterministically with the `mock` adapter and temporary `git init` repos in `t.TempDir()`. Do not require live API/subscription calls in `go test ./...`.
- Write concise, concrete Go errors with `%w` wrapping. Cancel subprocesses cleanly via `context.Context` and process groups so headless CLIs never leak orphaned children.
- Frontend lives in `web/` using Vue 3 (`<script setup lang="ts">`) and Vite. Build output goes to `web/dist` and is embedded into Go via `//go:embed`.
- Use British English in documentation and user-facing copy.

## Verification

Run before committing Go changes:

```sh
go test -race ./...
go vet ./...
go build ./cmd/reeve
```

When an API type or route changes, run `make schema` to regenerate `docs/api/openapi.json` and `web/src/api.generated.ts`, then rebuild the Web UI. Do not edit the generated files by hand.

When `web/` changes are present:

```sh
cd web && npm test && npm run build
```

`npm test` runs the TypeScript sources directly and needs Node.js 22.18 or later.
