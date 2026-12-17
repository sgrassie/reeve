# Run lifecycle reliability — design

Date: 2026-12-17. Status: approved in conversation (option A).

## Intent

Long-running agent work must survive the things that happen on a normal day: a
client timing out, a browser tab closing, the daemon being restarted, the daemon
crashing. Today each of those either kills work in progress or leaves state the
daemon never repairs. Races, quota failover and task graphs all depend on runs
that last longer than one HTTP request, so this comes first.

## Problems (from reading the code)

1. The orchestrator turn runs on the HTTP request context of
   `POST /api/v1/sessions/{id}/prompt`. The TUI client has a 10-minute timeout
   (`internal/client/client.go`), and a closed browser tab cancels the request.
   Either one stops the orchestrator and every synchronous worker under it.
2. On SIGTERM the daemon waits five seconds for HTTP requests and exits. Runs
   are not cancelled. Agent CLIs run in their own process groups, so they
   outlive the daemon and keep editing worktrees.
3. Nothing at daemon start-up reconciles runs left as `running`/`queued`,
   sessions left as `running`, or workspace write locks.
4. Claude's orchestrator allowlist (`internal/adapter/claude.go`) omits tools
   the orchestrator brief tells it to use.
5. `memory_promote` updates by entry ID alone, across projects.
6. `fleet_wait` is documented but not implemented.

## Goals

- A turn, once accepted, runs to completion unless cancelled explicitly or the
  daemon stops.
- A daemon stop leaves no agent subprocess alive and no workspace locked.
- A daemon start leaves no run, session or lock in a state no process owns.
- No uncommitted work in a worktree is lost by shutdown or recovery.

## Non-goals

- Resuming an interrupted run automatically after restart.
- Changing the prompt endpoint to return immediately (option B, below).
- A merge-conflict path; that belongs with the verify gate.

## Anti-goals

- Recovery must never run while another daemon owns the database. CLI
  subcommands such as `reeve status` open the same store.
- Recovery must never signal a process that is not a Reeve agent.

## Approaches for the prompt endpoint

- **A. Keep it blocking, detach the run (chosen).** The handler still returns
  the finished run. The run executes on a daemon-owned context, so a client
  disconnect leaves it going. Smallest change; both UIs already recover from a
  lost response by refreshing the session.
- **B. Return 202 immediately, finish over SSE.** Cleaner contract, but both
  UIs' busy-state handling is rewritten and a dropped SSE event becomes a stuck
  spinner without added polling. Can follow later without undoing A.
- **C. Raise the client timeout.** Rejected: does not help closed tabs and only
  moves the limit.

## Design

### Daemon-owned run context

- The coordinator holds a base context created at construction and a
  `sync.WaitGroup` of live runs.
- `SendPrompt` derives its run context from the base context, not the caller's.
  The session stays busy until the run finishes. The HTTP handler waits for the
  result; if the client has gone, the result is simply not delivered.
- Asynchronous workers use the base context instead of
  `context.WithoutCancel`. Synchronous workers keep deriving from the MCP call
  context, so cancelling the orchestrator still stops them.
- The Go client sends the prompt request without the 10-minute timeout; the
  caller's context is the only limit.

Behaviour change: quitting the TUI or closing the tab no longer stops a turn.
The existing cancel action and daemon shutdown do.

### Clean shutdown

`Coordinator.Shutdown(ctx)` cancels the base context and waits for the run
WaitGroup, bounded by `ctx`. The existing run paths already checkpoint writable
worktrees, release locks and record `cancelled`. Both daemon entry points
(`reeve daemon` and the TUI's embedded daemon) call it before the HTTP server
shuts down.

### Start-up recovery

`Coordinator.RecoverInterrupted(ctx)`, called once by each daemon entry point
after it has bound the listen address (binding proves no other daemon is live)
and before serving:

- For every workspace with a lock: if the worktree still exists, take a
  checkpoint ("recovered after daemon restart"), then clear the lock.
- Every run in `running` or `queued` becomes `failed` with error
  "interrupted by daemon restart" and an end time.
- Every session in `running` becomes `idle`; its native resume ID is kept.
- Failures are logged and do not stop the daemon starting.

### Leftover processes (builder's call, flagged)

- `runs` gains nullable `pid` and `pid_started_at` columns, set by the adapter
  runner through a callback when the subprocess starts.
- During recovery, for each interrupted run with a PID: signal the process
  group only if the process exists and its start time matches the recorded
  one. SIGTERM, then SIGKILL after two seconds, before checkpointing.
- Start time comes from `ps -o lstart= -p <pid>` (works on macOS and Linux, no
  CGO). If it cannot be read, do not signal.

### Small fixes

- Claude orchestrator allowlist gains `fleet_cancel`, `fleet_wait`,
  `memory_put`, `memory_promote`, `workspace_checkpoint`,
  `workspace_rollback`, `workspace_merge`.
- `memory_promote` over MCP and HTTP checks the entry's project; a mismatch
  returns not found.
- `fleet_wait(run_ids[], timeout_sec?)`: orchestrator only, each run checked
  with the existing session ownership rule. Returns when all runs have ended
  or the timeout passes (default 300 s, maximum 1800 s), with each run's
  status and final output and a `timed_out` flag.

## Testing

Mock adapter and `t.TempDir()` git repositories only:

- a turn survives cancellation of the caller's context;
- shutdown cancels a blocked mock run, releases its lock and checkpoints;
- recovery repairs seeded `running` runs, sessions and locks, and checkpoints
  dirty worktrees;
- the PID guard refuses a mismatched start time;
- `fleet_wait` returns on completion and on timeout, and rejects foreign runs;
- `memory_promote` rejects an entry from another project.

## Left to the builder

Names, the exact shape of the PID callback, and where the `ps` helper lives.
