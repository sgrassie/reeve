# Run Lifecycle Reliability Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Agent runs survive client disconnects, stop cleanly with the daemon, and are repaired at daemon start-up.

**Architecture:** The coordinator owns a base context and a WaitGroup of live runs; every run context is cancelled when the base context is. `Shutdown` cancels and waits; `RecoverInterrupted` repairs database state and leftover subprocesses once per daemon start. Subprocess identity lives in a small `run_processes` table.

**Tech Stack:** Go 1.27, `modernc.org/sqlite`, `github.com/modelcontextprotocol/go-sdk`, stdlib only for new code.

**Spec:** `docs/superpowers/specs/2026-12-17-run-lifecycle-reliability-design.md`

## Global Constraints

- Zero CGO. No new dependencies.
- Tests use the `mock` adapter and `t.TempDir()` git repositories; no live CLI or network calls.
- Errors wrap with `%w`. British English in docs and user-facing copy.
- Recovery runs only from daemon entry points, never from `store.Open`.
- Recovery never signals a process whose start time does not match the recorded one.
- Interrupted-run error text is exactly `interrupted by daemon restart`.
- Recovery checkpoint summary is exactly `recovered after daemon restart`.
- `fleet_wait` default timeout 300 s, maximum 1800 s.
- Before each commit: `go test -race ./... && go vet ./... && go build ./cmd/reeve`.

## Deviations from the spec

- PID data goes in a new `run_processes` table instead of columns on `runs`, so the run scanner and its JSON shape stay unchanged.
- `memory_promote` is scoped over MCP only. The HTTP route is the user's, and the user may promote in any project.

## Review Focus

1. A locked workspace whose directory the user has deleted: recovery must still clear the lock and must not fail start-up. (Task 4)
2. `ps` missing or unreadable: recovery must not signal anything and must continue. (Task 2, Task 4)
3. An agent that ignores SIGTERM past the shutdown deadline: `Shutdown` returns the context error and the daemon still exits. (Task 3)
4. A prompt sent after `Shutdown`: the run ends as `cancelled`, the session is not left `running`. (Task 3)
5. `fleet_wait` with an empty list, a duplicate ID, or a run from another session: error for empty and foreign, duplicates reported once. (Task 6)

## File Structure

- `internal/store/schema.go` — add `schemaV3`.
- `internal/store/recovery.go` (new) — run-process records and bulk recovery queries.
- `internal/adapter/process.go` (new) — process start time and group termination.
- `internal/adapter/adapter.go` — `RunRequest.OnProcessStart`, passed through `runJSONLCommand`.
- `internal/coordinator/lifecycle.go` (new) — base context, `Shutdown`, `RecoverInterrupted`.
- `internal/coordinator/coordinator.go` — use the base context; record PIDs; `WaitRuns`.
- `internal/mcpserver/server.go` — `fleet_wait`; project check on `memory_promote`.
- `internal/client/client.go` — untimed prompt request.
- `cmd/reeve/main.go` — call recovery and shutdown from both daemon entry points.
- `docs/architecture.md` — document lifecycle behaviour.

---

### Task 1: Store support for recovery

**Files:**
- Modify: `internal/store/schema.go`, `internal/store/store.go` (migrations list)
- Create: `internal/store/recovery.go`
- Test: `internal/store/recovery_test.go`

**Interfaces — Produces:**

```go
type RunProcess struct {
    RunID     string
    PID       int
    StartedAt string // opaque start-time string from the OS
}
func (s *Store) RecordRunProcess(ctx context.Context, runID string, pid int, startedAt string) error // upsert
func (s *Store) DeleteRunProcess(ctx context.Context, runID string) error
func (s *Store) ListRunProcesses(ctx context.Context) ([]RunProcess, error)
func (s *Store) ListLockedWorkspaces(ctx context.Context) ([]*Workspace, error) // lock_run_id non-empty, all projects
func (s *Store) FailInterruptedRuns(ctx context.Context, message string) (int64, error) // running|queued -> failed, error_text, ended_at
func (s *Store) ResetRunningSessions(ctx context.Context) (int64, error) // running -> idle, ext id untouched
```

`schemaV3`: `CREATE TABLE run_processes (run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE, pid INTEGER NOT NULL, started_at TEXT NOT NULL);`

- [ ] **Step 1: Write failing tests** in `recovery_test.go`:
  - `TestRunProcessRoundTrip`: record twice for one run (second PID wins), list returns one row, delete empties the list.
  - `TestFailInterruptedRuns`: seed runs `running`, `queued`, `completed`; call with `"interrupted by daemon restart"`; expect count 2, both `failed` with that `ErrorText` and non-nil `EndedAt`; the completed run unchanged.
  - `TestResetRunningSessions`: session set `running` with ext ID `"ext-1"`; after reset status is `idle` and `OrchestratorExtID == "ext-1"`.
  - `TestListLockedWorkspaces`: two workspaces, one locked; exactly the locked one returned.
- [ ] **Step 2: Run** `go test ./internal/store -run 'RunProcess|Interrupted|ResetRunning|ListLocked'` — expect compile failure.
- [ ] **Step 3: Implement** the schema, add `{3, schemaV3}` to the migrations list, and the six methods.
- [ ] **Step 4: Run** `go test -race ./internal/store` — expect PASS.
- [ ] **Step 5: Commit** `feat(store): add run process records and recovery queries`.

### Task 2: Subprocess identity in the adapter layer

**Files:**
- Create: `internal/adapter/process.go`
- Modify: `internal/adapter/adapter.go`, and the `runJSONLCommand` call in `claude.go`, `codex.go`, `opencode.go`, `agy.go`
- Test: `internal/adapter/process_test.go`

**Interfaces — Produces:**

```go
// RunRequest gains:
OnProcessStart func(pid int) // called once after the subprocess starts; may be nil

// runJSONLCommand gains a trailing parameter:
onStart func(pid int)

// ProcessStartTime returns `ps -o lstart= -p <pid>` trimmed.
// Returns an error if the process does not exist or ps fails.
func ProcessStartTime(ctx context.Context, pid int) (string, error)

// TerminateGroup sends SIGTERM to the process group, then SIGKILL after grace
// if the leader is still alive. A missing process is not an error.
func TerminateGroup(pid int, grace time.Duration) error
```

Each adapter passes `req.OnProcessStart` to `runJSONLCommand`, which calls it right after `cmd.Start()` succeeds.

- [ ] **Step 1: Write failing tests:**
  - `TestProcessStartTimeStable`: start `sleep 30` with `Setpgid`; two calls return the same non-empty string; after killing and waiting, the call returns an error.
  - `TestProcessStartTimeUnknownPID`: PID `1<<22 + 12345` returns an error.
  - `TestTerminateGroupKillsChildren`: start `sh -c 'sleep 30 & wait'` with `Setpgid`; `TerminateGroup(pid, 200*time.Millisecond)`; `cmd.Wait()` returns within 2 s.
  - `TestRunJSONLCommandReportsPID`: run `echo '{}'`; `onStart` receives a PID > 0 exactly once.
- [ ] **Step 2: Run** `go test ./internal/adapter -run 'ProcessStartTime|TerminateGroup|ReportsPID'` — expect compile failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./internal/adapter` — expect PASS.
- [ ] **Step 5: Commit** `feat(adapter): report subprocess PIDs and add process helpers`.

### Task 3: Daemon-owned run context and clean shutdown

**Files:**
- Create: `internal/coordinator/lifecycle.go`
- Modify: `internal/coordinator/coordinator.go` (`New`, `SendPrompt`, `runWorker`, `runContext`)
- Test: `internal/coordinator/lifecycle_test.go`

**Interfaces — Produces:**

```go
// Shutdown cancels every live run and waits for them to finish, bounded by ctx.
// Returns ctx.Err() if runs are still live at the deadline. Safe to call twice.
func (c *Coordinator) Shutdown(ctx context.Context) error
```

Decisions:
- `Coordinator` gains `baseCtx context.Context`, `baseCancel context.CancelFunc`, `runs sync.WaitGroup`, created in `New`.
- `runContext` adds to `runs`, and registers `context.AfterFunc(c.baseCtx, cancel)`; its cleanup stops the AfterFunc and calls `runs.Done()`.
- `SendPrompt` keeps its signature. After `acquireSession` it uses `c.baseCtx` for everything that follows; the caller's context is used only for the busy check.
- `runWorker` with `async` uses `c.baseCtx` in place of `context.WithoutCancel(ctx)`.

- [ ] **Step 1: Write failing tests** (reuse `newTestCoordinator`, `waitFor`; make the `claude` mock scriptable by registering a replacement with `RegisterAdapter`):
  - `TestPromptSurvivesCallerCancel`: orchestrator mock blocks on a channel; call `SendPrompt` with a cancellable context in a goroutine; cancel it; release the mock; `SendPrompt` returns a run with status `completed` and the session is `idle`.
  - `TestShutdownCancelsRunsAndReleasesLock`: async `Delegate` to a `codex` mock that writes a file in `req.WorkDir` then blocks on `ctx.Done()`; `Shutdown` with a 5 s context returns nil; the run is `cancelled`, the workspace `LockRunID` is empty, and the workspace has a checkpoint.
  - `TestShutdownDeadline`: mock ignores cancellation for 500 ms; `Shutdown` with a 50 ms context returns `context.DeadlineExceeded`.
  - `TestPromptAfterShutdown`: after `Shutdown`, `SendPrompt` returns an error, the run is `cancelled`, and the session status is not `running`.
  - `TestShutdownTwice`: second call returns nil.
- [ ] **Step 2: Run** `go test ./internal/coordinator -run 'Survives|Shutdown'` — expect failures.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./internal/coordinator` — expect PASS, including the existing cancel tests.
- [ ] **Step 5: Commit** `feat(coordinator): own run contexts and add clean shutdown`.

### Task 4: Start-up recovery

**Files:**
- Modify: `internal/coordinator/lifecycle.go`, `internal/coordinator/coordinator.go` (`executeRun`)
- Test: `internal/coordinator/recovery_test.go`

**Interfaces:**
- Consumes: Task 1 store methods; Task 2 `OnProcessStart`, `ProcessStartTime`, `TerminateGroup`.
- Produces:

```go
type RecoveryStats struct {
    ProcessesKilled, WorkspacesUnlocked, RunsFailed, SessionsReset int
}
// RecoverInterrupted repairs state left by a daemon that stopped without
// cleaning up. Call once, after binding the listen address, before serving.
func (c *Coordinator) RecoverInterrupted(ctx context.Context) RecoveryStats
```

Decisions:
- `executeRun` sets `OnProcessStart` to record `(run.ID, pid, ProcessStartTime(pid))`; if the start time cannot be read, record nothing. It deletes the record when the adapter returns.
- Recovery order: (1) for each `run_processes` row, call `TerminateGroup(pid, 2*time.Second)` only if `ProcessStartTime` succeeds and equals the stored value; (2) for each locked workspace, checkpoint with summary `recovered after daemon restart` if `ws.Path` exists and is not main, then release the lock with `ReleaseWorkspaceLock(ctx, ws.ID, "")`; (3) `FailInterruptedRuns`; (4) `ResetRunningSessions`; (5) delete all `run_processes` rows.
- Every step logs failures with `slog.Warn` and continues. One `slog.Info` summary when any stat is non-zero.

- [ ] **Step 1: Write failing tests:**
  - `TestRecoverRepairsState`: create a worktree through `Delegate` with a mock that writes a file and returns; then seed the stale state directly: a `running` worker run, `AcquireWorkspaceLock` for it, an uncommitted file in the worktree, session `running`. `RecoverInterrupted` returns `WorkspacesUnlocked: 1, RunsFailed: 1, SessionsReset: 1`; the run is `failed` with `interrupted by daemon restart`; the lock is empty; the newest checkpoint summary is `recovered after daemon restart`.
  - `TestRecoverMissingWorktree`: same, but `os.RemoveAll(ws.Path)` first; the lock is still cleared and no panic or error stops recovery.
  - `TestRecoverKillsMatchingProcess`: start `sleep 30` with `Setpgid`, record it with its real start time against a seeded run; after recovery `ProcessesKilled == 1` and the process has exited.
  - `TestRecoverSparesMismatchedProcess`: same, recorded with start time `"Thu Jan  1 00:00:00 1970"`; `ProcessesKilled == 0` and the process is still alive (kill it in cleanup).
  - `TestRecoverNoop`: clean state returns the zero `RecoveryStats`.
- [ ] **Step 2: Run** `go test ./internal/coordinator -run Recover` — expect compile failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./internal/coordinator` — expect PASS.
- [ ] **Step 5: Commit** `feat(coordinator): recover interrupted runs at daemon start`.

### Task 5: Wire the daemon and the client

**Files:**
- Modify: `cmd/reeve/main.go` (`runDaemon`, embedded daemon in `cmdTUI`, and `cmdWeb` if it starts its own server), `internal/client/client.go`
- Test: `internal/client/client_test.go`

Decisions:
- Both daemon paths call `coord.RecoverInterrupted(ctx)` immediately after `net.Listen` succeeds on the configured address. The embedded daemon skips recovery when it fell back to `127.0.0.1:0`, because that means another process holds the configured address.
- On stop, both paths call `coord.Shutdown` with a 10 s timeout before `httpSrv.Shutdown`.
- `Client.SendPrompt` uses the untimed `sseClient`; add a `doJSONWith(hc *http.Client, ...)` helper that `doJSON` delegates to.

- [ ] **Step 1: Write failing test** `TestSendPromptIgnoresClientTimeout`: construct the client with `New` (not `WithHTTPClient`, which replaces both clients), set its `httpClient.Timeout` to 50 ms from inside the test package, and serve a handler that sleeps 200 ms then returns a run; `SendPrompt` succeeds.
- [ ] **Step 2: Run** `go test ./internal/client -run IgnoresClientTimeout` — expect FAIL with a timeout error.
- [ ] **Step 3: Implement** the client change and the `main.go` wiring.
- [ ] **Step 4: Run** `go test -race ./... && go vet ./... && go build ./cmd/reeve` — expect PASS.
- [ ] **Step 5: Commit** `feat(daemon): recover on start, shut runs down on stop`.

### Task 6: `fleet_wait`

**Files:**
- Modify: `internal/mcpserver/server.go`, `internal/coordinator/coordinator.go`, `internal/mcpserver/server_test.go` (stub)
- Test: `internal/coordinator/wait_test.go`, `internal/mcpserver/server_test.go`

**Interfaces — Produces:**

```go
// ControlPlane gains:
WaitRuns(ctx context.Context, runIDs []string, timeout time.Duration) (any, error)
```

Result shape: `{"timed_out": bool, "runs": [{"run_id","status","output","error"}]}`, one entry per distinct ID in first-seen order.

Decisions:
- Tool args: `run_ids []string`, `timeout_sec int`. `timeout_sec <= 0` means 300; values above 1800 are clamped to 1800.
- The MCP handler rejects an empty list with `run_ids is required` and applies `checkDelegatedRun(ctx, scope, id, false)` to every ID before waiting.
- `WaitRuns` polls the store every 250 ms until every run's status is `completed`, `failed` or `cancelled`, the timeout passes, or `ctx` ends.

- [ ] **Step 1: Write failing tests:**
  - `TestWaitRunsReturnsOnCompletion`: two async delegations to a mock released by a channel; `WaitRuns` with 5 s returns `timed_out == false` and both `completed` with their output.
  - `TestWaitRunsTimesOut`: mock never released; 300 ms timeout returns `timed_out == true` and status `running`; cancel the run in cleanup.
  - `TestWaitRunsDeduplicates`: the same ID twice yields one entry.
  - `TestFleetWaitRejectsEmptyAndForeign` (mcpserver, in-memory client): empty `run_ids` is a tool error; a run belonging to another session is a tool error; a worker-role token does not list `fleet_wait`.
- [ ] **Step 2: Run** `go test ./internal/coordinator ./internal/mcpserver -run 'WaitRuns|FleetWait'` — expect compile failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./internal/coordinator ./internal/mcpserver` — expect PASS.
- [ ] **Step 5: Commit** `feat(mcp): implement fleet_wait`.

### Task 7: Scope `memory_promote`; complete the Claude allowlist

**Files:**
- Modify: `internal/mcpserver/server.go`, `internal/adapter/claude.go`
- Test: `internal/mcpserver/server_test.go`, `internal/adapter/adapter_test.go`

Decisions:
- The `memory_promote` handler loads the entry with `store.GetMemory`; if `entry.ProjectID != scope.ProjectID` it returns `store.ErrNotFound` wrapped as `memory entry %q: %w`.
- The orchestrator allowlist in `claude.go` gains, with the `mcp__reeve__` prefix: `fleet_cancel`, `fleet_wait`, `memory_put`, `memory_promote`, `workspace_checkpoint`, `workspace_rollback`, `workspace_merge`. Workers gain `memory_search`, `memory_get`, `memory_list`, `memory_put`, `workspace_list`, `workspace_diff`, which the worker token already exposes.

- [ ] **Step 1: Write failing tests:**
  - `TestMemoryPromoteRejectsOtherProject`: entry in project B, orchestrator token for project A; the call is a tool error and the entry is still `draft`. Same-project promotion still succeeds.
  - `TestClaudeAllowlistMatchesScopedTools`: extract the `--allowedTools` value for each role (refactor the list into `claudeAllowedTools(role string) []string` so the test can call it) and assert it equals, as a set, the tool names a scoped server registers for that role, each prefixed `mcp__reeve__`.
- [ ] **Step 2: Run** `go test ./internal/mcpserver ./internal/adapter -run 'PromoteRejects|AllowlistMatches'` — expect FAIL.
- [ ] **Step 3: Implement.** If importing `mcpserver` from the adapter test creates a cycle, put the allowlist test in `internal/mcpserver` instead and export `adapter.ClaudeAllowedTools`.
- [ ] **Step 4: Run** `go test -race ./...` — expect PASS.
- [ ] **Step 5: Commit** `fix: scope memory_promote to its project and complete Claude tool allowlist`.

### Task 8: Documentation and final verification

**Files:**
- Modify: `docs/architecture.md`

- [ ] **Step 1:** Add a "Run lifecycle" subsection after section 3: runs outlive the request; closing a client does not cancel a turn; shutdown cancels, checkpoints and unlocks; start-up recovery and its two exact strings; the `run_processes` table in section 2. Mark `fleet_wait` semantics (default 300 s, maximum 1800 s).
- [ ] **Step 2: Run** `go test -race ./... && go vet ./... && go build ./cmd/reeve` — expect PASS.
- [ ] **Step 3: Commit** `docs: describe run lifecycle and recovery`.
