# Local-first delegation — design

Date: 2026-12-18. Status: approach A picked in conversation; this document awaits approval.

## Intent

Paid subscriptions (`claude-sub`, `codex-sub`, `opencode-sub`, `agy-sub`) are a
finite token budget. The local Qwen4 model on `llama-server` costs nothing per
token. Reeve should send every task that the local model can do to the local
model, and spend paid tokens only on planning, on work the local model cannot
do, and on checking results. This applies at three levels: the orchestrator,
the workers it delegates to, and the sub-agents those workers start.

## What was measured (2026-12-18)

The local server runs Qwen4 35B-A3B (Q4_K_M) with `n_ctx` 50,176, one slot and
reasoning enabled. It reads about 500 tokens/s and writes about 45 tokens/s.

| Test | Result | Time |
|---|---|---|
| Q&A over `coordinator.go` (11k tokens) | Correct, with citations | 75 s |
| Review of a diff with two planted bugs | Both found, no false positives | 20 s |
| JSON extraction of 20 MCP tools and roles | 20 of 20 | 20 s |
| OpenCode loop (`--model llamacpp/qwen4`): fix two bugs, add a tested method | Tests, `-race` and vet pass | 3.5 min |
| OpenCode loop: four-file change in a clone of reeve | Tests and vet pass, conventions followed | 7.5 min |

The four-file task peaked at 34k of the 50k context. Conclusion: the local
model can be a full worker for small, well-scoped tasks, and a reliable helper
for bounded reading tasks. It is slow, serial and limited in context.

## Problems (from reading the code)

1. The local model cannot be a worker that reeve knows about.
   `fleet_delegate` with `agent=opencode, model=llamacpp/qwen4` works by
   accident, but `executeRun` books its usage to `ad.Pool()` (`opencode-sub`),
   which breaks invariant 6, and `RecommendAgent` never proposes it.
2. Routing ignores cost. `routingQuotaPressure` only penalises a pool above
   60% utilisation; a free pool gets no preference.
3. Reeve can start four workers at once (`daemon.max_concurrent_runs`). The
   local server has one slot, so parallel local runs would thrash it.
4. The briefs do not teach economy. The worker brief is one sentence
   (`buildWorkerSystemBrief`). The orchestrator brief does not say that local
   is free, how to size tasks for it, or when to escalate. Nothing addresses
   sub-agents.
5. `model_complete` is too tight for a thinking model. `models.NewClient` sets
   a 180 s HTTP client timeout that caps every per-model `timeout_sec`; the
   default `timeout_sec` is 120; each attached file is cut at 32 KB whatever
   the model's context; a truncation is not reported to the caller.
6. There is no way to run one prompt over many files in one tool call, so a
   paid agent pays a tool round trip per file.
7. `model_list` gives no context size, cost or load, so an agent cannot judge
   what fits.
8. Nothing shows how much work went to the local model.

## Goals

- The orchestrator delegates small, well-scoped tasks to the local worker by
  default, and escalates to a paid agent when a local result fails its checks.
- Local worker usage is booked to the local pool.
- No more local worker runs execute at once than the server has slots.
- Every agent is told plainly that the local model is free, what it is good
  at, and to pass that instruction to its sub-agents.
- `model_complete` works for inputs up to the model's real context, and
  reports what it truncated.
- The user can see the share of tokens that went to the local model.

## Non-goals

- A tool-calling agent loop inside reeve (approach C).
- Automatic escalation by the coordinator. The orchestrator decides; reeve
  gives it the signals.
- Enforcing sub-agent behaviour. Reeve cannot see inside a CLI's sub-agents;
  it can only instruct and make the tools available.
- Changing how the task classifier works (`classifyRoutingTask`).
- Estimating money. The readout is in tokens.

## Anti-goals

- Paid tokens spent on overhead that exceeds the saving, for example long
  briefs repeated on every run. Briefs must stay short.
- Silent quality loss. A local result is never trusted without a check.
- A deadlock where a local worker waits on its own slot.

## Constraints

- All seven invariants in `AGENTS.md`. In particular: quota belongs to pools
  (6), per-run tokens decide authority (2), zero CGO (7).
- `go test ./...` needs no live server; use the `mock` adapter and
  `httptest`.
- British English in copy.

## Approaches

**A. Local-first worker (picked).** Declare the local model as a worker driven
through an existing CLI adapter (OpenCode). Route to it first for suitable
tasks, book it to the local pool, cap it to the server's slots, rewrite the
briefs, and improve the one-shot model tools. It reuses OpenCode's agent loop,
which the measurements show works, and gets whole tasks done for free.

**B. One-shot offload only.** Better briefs and model tools, but the local
model never edits. Smaller, but paid agents still do all the editing.

**C. Agent loop inside reeve.** Full control of context, but duplicates
OpenCode and is the most code by far.

The user picked A. A includes everything in B.

## Design

### 1. Config: a model can declare a worker

`ModelConfig` gains four optional fields:

```toml
[models.local-llama]
base_url = "http://127.0.0.1:8080/v1"
model = "qwen4"
pool = "local-llama"
kind = "llama_server"
context_tokens = 50176          # 0 = take n_ctx from the llama-server probe
max_parallel = 1                # 0 = 1 for llama_server, unlimited otherwise
worker_agent = "opencode"       # CLI adapter that can drive this model
worker_model = "llamacpp/qwen4" # model string passed to that CLI
worker_strengths = ["implementation", "testing", "documentation", "refactoring", "review", "general"]
```

- Validation: `context_tokens` and `max_parallel` must not be negative;
  `worker_agent` must name a configured agent; `worker_agent` and
  `worker_model` are set together or not at all; `worker_strengths` defaults to
  the list above when a worker is declared.
- The project config overrides the global value field by field, as the other
  model fields do.
- `Default()` does not declare a worker, because the `worker_model` string
  depends on the user's OpenCode provider name. The README documents the
  block. *(My call.)*
- The default `timeout_sec` for `llama_server` models becomes 300.

A helper on `Config`, `WorkerModel(agentID, model) (alias string, mc ModelConfig, ok bool)`,
finds the model entry whose `worker_agent` and `worker_model` match. It is the
single place that answers "is this run a local worker run?".

### 2. Pool attribution

`executeRun` resolves the pool once: the matching model's `pool` when
`WorkerModel(ad.ID(), run.Model)` matches, else `ad.Pool()`. Usage events,
rate-limit snapshots and `quota.updated` events use the resolved pool.
`RecommendAgent` and `ListAgents` use the same helper.

### 3. Local concurrency

The coordinator keeps one semaphore per model alias that declares a worker,
sized by `max_parallel`. A worker run that matches takes that semaphore
*before* the global worker slot, and publishes `queued` while it waits, as
`acquireWorkerSlot` does today. Waiting local runs therefore hold no global
slot, so a queue of local tasks never starves paid workers. Config is loaded
once per process, so the semaphores are built in `coordinator.New`.

`model_complete` and `model_map` calls do not take this semaphore:
`llama-server` queues requests itself, and a local worker that called
`model_complete` while holding the only permit would deadlock.

### 4. Routing

`RecommendAgent` adds one candidate per declared worker whose `worker_agent`
is installed: `agent_id` = the worker agent, `model` = `worker_model`,
`pool` = the model's pool. `RecommendationCandidate` gains `free bool` and
`context_tokens int`.

Scoring for that candidate:

- +30 "Configured strength for <kind>" when the task kind is in
  `worker_strengths` (same rule as agent strengths).
- +25 "Free local model" when the pool's plan type is `local` and the kind is
  in `worker_strengths`.
- When the kind is not in `worker_strengths`: no bonus, and the reason
  "Outside local model strengths (<kind>)".
- Local pools are exempt from the `routingQuotaPressure` penalty. A busy slot
  is a queue, which the semaphore handles; without the exemption one running
  local task (100% slot use, penalty 30) would cancel the bonus. The reason
  still reports the slot state, for example "Local server busy: runs queue".
- Project history counts an *escalated* run as a failure (see "Escalation
  signal" below), and its weight for a free candidate is doubled (±40 rather
  than ±20). History alone cannot demote the worker: the adjustment
  is bounded at -40 against a 55-point preference. So the +30 and +25 are
  withheld once at least three similar runs are on record and fewer than half
  completed without escalation. The worker then scores below a paid candidate
  with a neutral record, with or without a configured strength, and stops
  being proposed first for that kind. *(Revised after PR review.)*
- Blocked, with the reason "Local server unreachable", when a `GET /health`
  on the server fails within one second. For non-`llama_server` kinds the
  check is skipped.
- The reason list also carries "Runs one task at a time" when
  `max_parallel` is 1, so the orchestrator plans serial local work.

If the same agent/model pair is also listed in the agent's `model_choices`,
the declared-worker candidate replaces it.

**Escalation signal.** A local run that exits cleanly but whose work is
rejected is stored as `completed` today, so history would reward it. `runs`
gains a nullable `escalated_at` column (migration). `Handoff` sets it on the
first run of the unbroken series of local worker runs in the worktree (the
delegated task, not later corrections) when the incoming agent/model is
not a local worker. *(Revised after PR review.)* `RecentRoutingOutcomes` returns it, and `RecommendAgent`
treats an escalated run as not completed. A correction sent with
`fleet_message_worker` is not counted. *(My call.)*

`Recommendation` gains `local_guidance string`: one sentence chosen from the
result, for example "Local worker ranked first: delegate there and verify
before accepting" or "Task kind is outside local strengths: use a paid agent,
and have it offload reading to model_complete".

### 5. Briefs

All three briefs are built from config so they name real aliases and limits.

`Default()` always configures `models.local-llama`, so "configured" cannot be
the gate: an install with no server would be told to call a tool that fails,
at a cost in paid tokens. The economy sections appear only when the local
model's most recent probe succeeded. `models.Client` caches, per alias, the
last probe result (reachable, `n_ctx`, time); the existing quota probe loop
keeps it fresh, and the coordinator probes once at start. With several local
models, the briefs name one: the first alias, in name order, that declares a
worker, else the first with a `local` plan pool. *(My call.)*

**Orchestrator brief** (`buildOrchestratorSystemBrief`) is restructured into
short labelled parts. The new or changed content:

- *Budget.* Paid agents draw on limited subscriptions; the local model
  `<alias>` is free. Prefer it wherever it can do the job.
- *Plan.* Break the request into tasks that each touch one concern and a few
  named files, with the commands that prove it done. Tasks of that shape fit
  the local worker's `<context_tokens>` context. Keep design decisions and
  cross-cutting changes for yourself or a paid agent.
- *Route.* Call `fleet_recommend_agent` per task. When the local worker is
  ranked first, delegate to it with `agent` and `model` as given. Local runs
  execute `<max_parallel>` at a time; run them asynchronously and use
  `fleet_wait`, and use paid agents in parallel only for work the local
  worker cannot take.
- *Verify and escalate.* Check each local result with `workspace_diff` and the
  evidence the worker returned. If it falls short, send one correction with
  `fleet_message_worker`. If it still falls short, use `fleet_handoff` to a
  paid agent in the same worktree; the checkpoint keeps the local work.
- *One-shot work.* Use `model_complete` or `model_map` on `<alias>` for
  summaries, extraction and first-pass review instead of reading large inputs
  yourself.

The existing text on merge approval, memory, the project brief and active
worktrees stays.

**Paid worker brief** (`buildWorkerSystemBrief` for runs that are not local
worker runs), about 90 words:

> The model `<alias>` is free; your own tokens are not. Before you read a
> large file, log or diff only to summarise, search or triage it, send it to
> `model_complete` (one input) or `model_map` (many files) with
> `context_files` and use the answer. Use it for first-pass review and for
> drafting boilerplate, tests and docs that you then check. Keep judgement,
> design and final edits yourself. If you start sub-agents, give them this
> same instruction; they have the same tools. Never send credentials or
> secrets.

**Local worker brief** (runs where `WorkerModel` matches): no offload text.
It says: stay within the named files, run the stated commands before
finishing, and report what changed and the command output. It keeps the
project brief at a smaller budget (1,024 bytes rather than 3,072) to protect
the context.

`Delegate`, `Handoff` and `MessageWorker` pick the brief by run.

### 6. Model tools

`model_list` returns, per alias, the existing fields plus `context_tokens`
(configured, else the last probed `n_ctx`, else 0), `free` (pool plan type is
`local`), `max_parallel`, and `worker_agent`/`worker_model` when declared.

`model_complete`:

- The HTTP client no longer has a global timeout; each call uses the model's
  `timeout_sec` through its context.
- Attached files share one budget instead of 32 KB each: 60% of
  `context_tokens`, at 3 bytes per token, when the context is known; the
  current 32 KB per file when it is not. Files are included in order until
  the budget is spent; the file that crosses it is cut with the existing
  marker.
- The response gains `truncated_files []string` and `omitted_files []string`.
- The description states that the model is free when it is, and lists what to
  use it for.

`model_map` (new, all roles):

```
model_map(model, prompt, files[], system?, max_tokens?, json_mode?)
```

Runs `prompt` once per file, one after another, each as its own
`model_call` run under the caller. Returns `results: [{file, content, error,
truncated}]` plus token totals. At most 40 files per call. A file's failure is
recorded in its entry and does not stop the rest; cancellation of the caller
stops the loop. `ControlPlane` gains `MapModel`.

**Tool-call deadlines.** A CLI may give up on a slow MCP call before reeve
answers; the agent then pays for nothing. Two measures:

- `model_map` has an overall deadline of 240 s. When it passes, the call
  returns the results so far plus `remaining_files`, and the description
  tells the caller to call again with those files.
- Each adapter raises its CLI's MCP tool timeout for the reeve server to at
  least 330 s where the CLI has such a setting. The builder must confirm each
  CLI's setting and default from its current documentation (Codex is believed
  to default to 60 s per tool call), and say in the PR which CLIs could not be
  raised. For any that cannot, the brief for that agent states the limit.

The Claude adapter's tool allowlist adds `model_map` for both roles.

### 7. Offload readout

`quota.Engine` gains `Offload(ctx, since) (OffloadSummary, error)`:
`local_tokens`, `local_generated`, `paid_generated` and `local_share_pct` over
the window, where a pool is local when its plan type is `local`. It is
computed from `usage_events`.

Input tokens are not comparable across pools: Claude reports most context as
cache reads, while a local agent loop reports its whole context on every step.
So the share is of *generated* tokens (output + thinking), which every pool
reports alike. `local_tokens` (input + output + thinking) is shown beside it as
an absolute figure and is not used for the percentage. *(My call.)*

OpenCode reports token counts for the llama.cpp provider (seen in the measured
runs), so local worker runs are recorded by the existing code path.

- `GET /api/v1/quota` adds an `offload` object with 24 h and 7 d windows. The
  response is already an object (`{"pools": ...}`), so this is additive.
- `reeve quota` prints one line:
  `Local offload: 41% of generated tokens (24h), 37% (7d); 1.2M tokens handled locally (7d)`.
- The Web UI quota view shows the same two figures.

No countdown timers are involved, so invariant 6's rule on `sub_shared`
pools is unaffected.

### 8. Documentation

README: the new `[models.local-llama]` fields, how to point OpenCode at
`llama-server`, and a short "how reeve saves paid tokens" section.
`docs/architecture.md`: the MCP contract for `model_map`, the changed
`model_list`/`model_complete` shapes, and the routing rule.

## Testing

- `config`: merge, defaults and each validation rule for the new fields.
- `coordinator`: with the `mock` adapter, a run matching a declared worker
  books usage to the local pool; two such runs never overlap when
  `max_parallel = 1`; with more queued local runs than global slots, a paid
  run still starts at once; `Handoff` from a local run to a paid agent sets
  `escalated_at`; the
  brief chosen per run kind; brief sections absent without a local model.
- `recommend`: local candidate ranks first for an in-strength kind, not for an
  out-of-strength kind, is blocked when `/health` fails (`httptest`), keeps
  its rank while the slot is busy, and falls below a paid candidate that has
  a configured strength after repeated escalations.
- `models`: file budget with and without a known context, truncation and
  omission reporting, per-model timeout honoured beyond 180 s (using a short
  test timeout).
- `mcpserver`: `model_map` over mixed good and bad files; partial results and
  `remaining_files` at the deadline; visible to workers.
- `quota`: `Offload` over seeded usage events.
- `web`: the readout renders, and hides when there is no local pool.

## Left to the builder

- Exact wording of briefs and tool descriptions, within the lengths given.
- Where the per-alias semaphores live and how the queued status is published.
- How the last probed `n_ctx` is cached for `context_tokens = 0`.
- The Web UI placement of the readout.
