# Local-first Delegation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make reeve send every suitable task to the free local model, as a full worker and as a one-shot helper, and show how much work went there.

**Architecture:** A `[models.*]` entry can declare the CLI that drives it as a worker. One helper, `Config.WorkerModel`, answers "is this run a local worker run?" and feeds pool attribution, a per-alias semaphore, routing and brief selection. `models.Client` caches probe state so briefs and `model_list` know the real context size and whether the server is up.

**Tech Stack:** Go 1.27, `modernc.org/sqlite`, `modelcontextprotocol/go-sdk`, Vue 3 + TypeScript.

**Spec:** `docs/superpowers/specs/2026-12-18-local-first-delegation-design.md`. Read it first; section numbers below (§1–§8) refer to its Design section.

## Global Constraints

- All seven invariants in `AGENTS.md`. Usage is attributed to a `quota_pool`, never to a binary. No CGO.
- `go test -race ./...` must need no live server or CLI: use `adapter.MockAdapter`, `httptest` and `t.TempDir()` git repos. `newTestCoordinator` in `internal/coordinator/cancel_test.go` is the fixture to extend.
- Errors wrap with `%w`. British English in copy and docs.
- Before each commit that touches Go: `go test -race ./... && go vet ./... && go build ./cmd/reeve`. Before each commit that touches `web/`: `cd web && npm test && npm run build`.
- Exact values from the spec: bonuses +30 (strength) and +25 (free); history weight 80 for a free candidate, 40 otherwise; default `worker_strengths` = `implementation, testing, documentation, refactoring, review, general`; file budget = 60% of `context_tokens` × 3 bytes; fallback 32 KB per file; `model_map` cap 40 files, deadline 240 s; `llama_server` default `timeout_sec` 300; health check timeout 1 s; local worker project-brief budget 1,024 bytes; CLI MCP tool timeout at least 330 s.

## Review Focus

1. **A local worker calls `model_complete` while holding the only local permit.** It must return, not deadlock. Test in Task 3.
2. **The local server goes down between the probe and a `model_complete` call.** The caller gets a short, clear error naming the alias, quickly (connection refused is not held for `timeout_sec`). Test in Task 6.
3. **`context_files` names a file larger than the whole budget, or a binary file.** The first is cut and listed in `truncated_files`; neither crashes or exceeds the budget. Test in Task 6.
4. **`worker_model` is also listed in the agent's `model_choices`.** Exactly one candidate appears for that pair, the declared-worker one. Test in Task 4.
5. **A run is cancelled while queued on the local semaphore.** It ends `cancelled`, holds no permit and no workspace lock afterwards. Test in Task 3.

---

### Task 1: Config — a model can declare a worker

**Files:**
- Modify: `internal/config/config.go` (`ModelConfig`, merge at ~305-325, `Validate` at ~357-375)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `ModelConfig` fields: `ContextTokens int` (`context_tokens`), `MaxParallel int` (`max_parallel`), `WorkerAgent string` (`worker_agent`), `WorkerModel string` (`worker_model`), `WorkerStrengths []string` (`worker_strengths`).
  - `func (m ModelConfig) Parallel() int` — `MaxParallel` if > 0; else 1 for `llama_server`; else 0 (unlimited).
  - `func (c *Config) WorkerModel(agentID, model string) (alias string, mc ModelConfig, ok bool)` — the entry whose `WorkerAgent == agentID && WorkerModel == model`; lowest alias wins if several.
  - `func (c *Config) LocalModel() (alias string, mc ModelConfig, ok bool)` — first alias in name order that declares a worker and whose pool has `PlanLocal`; else first alias whose pool has `PlanLocal`.
  - `var DefaultWorkerStrengths = []string{"implementation", "testing", "documentation", "refactoring", "review", "general"}`

- [ ] **Step 1: Write failing tests**
  - `TestModelWorkerFieldsMerge`: global sets all five fields; project overrides `context_tokens` and `worker_model` only; the rest survive.
  - `TestValidateModelWorker`: table — negative `context_tokens` fails; negative `max_parallel` fails; `worker_agent` without `worker_model` fails; `worker_model` without `worker_agent` fails; `worker_agent = "nope"` fails with the agent name in the error; a valid pair passes and gets `DefaultWorkerStrengths`.
  - `TestLlamaServerDefaultTimeout`: a `llama_server` model with `timeout_sec = 0` validates to 300; an `openai` model keeps its current default. Update `Default()` so `local-llama` uses 300.
  - `TestWorkerModelLookup`, `TestLocalModel`, `TestParallel`: as the Produces block states, including `ok == false` cases.
- [ ] **Step 2: Run** `go test ./internal/config/ -run 'Worker|LocalModel|Parallel|LlamaServerDefault' -v` — expect FAIL (undefined fields).
- [ ] **Step 3: Implement** the fields, merge (scalars override when non-zero, slice replaces when non-empty), validation and helpers. `Default()` declares no worker.
- [ ] **Step 4: Run** the same command — PASS. Then the Global Constraints Go commands.
- [ ] **Step 5: Commit** `feat(config): let a model declare a worker CLI and context size`

---

### Task 2: Models client — probe cache, timeouts and file budget

**Files:**
- Modify: `internal/models/client.go`
- Test: `internal/models/client_test.go`

**Interfaces:**
- Consumes: Task 1 fields and `Parallel()`.
- Produces:
  - `type ProbeState struct { Reachable bool; NCtx int; ActiveSlots, TotalSlots int; At time.Time }`
  - `func (c *Client) ProbeState(alias string) (ProbeState, bool)` — last result; `ProbeLlamaServer` stores it (unreachable when both `/slots` and `/props` fail, and it then returns an error).
  - `func (c *Client) Healthy(ctx context.Context, alias string) bool` — `GET <root>/health` with a 1 s timeout; true for non-`llama_server` kinds without a request.
  - `func (c *Client) ContextTokens(alias string) int` — configured value, else cached `NCtx`, else 0.
  - `ModelInfo` gains `ContextTokens int` (`context_tokens`), `Free bool` (`free`), `MaxParallel int` (`max_parallel`), `WorkerAgent`, `WorkerModel string` (`omitempty`), `Reachable *bool` (`reachable,omitempty`, set only when a probe has run).
  - `CompleteResponse` gains `TruncatedFiles []string` (`truncated_files,omitempty`) and `OmittedFiles []string` (`omitted_files,omitempty`).
  - `readContextFiles(workspacePath string, relPaths []string, budgetBytes int) (text string, truncated, omitted []string, err error)` — `budgetBytes == 0` keeps today's 32 KB-per-file rule.

- [ ] **Step 1: Write failing tests** (all with `httptest`)
  - `TestProbeStateCached`: after a probe against a server returning `n_ctx: 50176` and one busy slot of one, `ProbeState` is `{Reachable:true, NCtx:50176, ActiveSlots:1, TotalSlots:1}`; after the server closes, a probe returns an error and `Reachable` is false.
  - `TestContextTokensPrefersConfig`: config 4096 beats probed 50176; config 0 yields 50176; neither yields 0.
  - `TestFileBudget`: `context_tokens = 1000` gives a budget of 1,800 bytes. Files of 1,000, 1,000 and 500 bytes: first whole, second cut with the existing `... [truncated]` marker and listed in `TruncatedFiles`, third in `OmittedFiles`; the attached text is at most 1,800 bytes plus markers and headers.
  - `TestFileBudgetSingleHugeAndBinary` (Review Focus 3): one 1 MB file and one file of random bytes — no error, huge file truncated, request body under budget.
  - `TestFileBudgetUnknownContext`: with no context known, a 40 KB file is cut at 32 KB as today.
  - `TestPerModelTimeoutBeyondClientDefault`: model `timeout_sec = 1`, handler sleeps 1.5 s → error; `timeout_sec = 3`, same handler → success. Assert `NewClient`'s `http.Client.Timeout == 0`.
  - `TestCompleteServerDown` (Review Focus 2): closed server → error contains the alias and returns in under 2 s.
  - `TestListModelsLocalFields`: `free` true for a `PlanLocal` pool; worker fields and `context_tokens` present.
- [ ] **Step 2: Run** `go test ./internal/models/ -v` — expect FAIL.
- [ ] **Step 3: Implement.** Remove the client-wide 180 s timeout (the per-call context already applies `timeout_sec`). Guard the cache with a mutex. The budget is passed to `readContextFiles` from `Complete` as `ContextTokens(alias) * 3 * 60 / 100`.
- [ ] **Step 4: Run** — PASS, then Global Constraints commands.
- [ ] **Step 5: Commit** `feat(models): size context files to the model and cache probe state`

---

### Task 3: Coordinator — pool attribution and local concurrency

**Files:**
- Modify: `internal/coordinator/coordinator.go` (`Coordinator` struct, `New`, `executeRun`, `acquireWorkerSlot`, `ListAgents`)
- Test: `internal/coordinator/local_worker_test.go` (new)

**Interfaces:**
- Consumes: `Config.WorkerModel`, `ModelConfig.Parallel`.
- Produces:
  - `func (c *Coordinator) runPool(ad adapter.AgentAdapter, model string) string` — the declared worker's pool, else `ad.Pool()`.
  - `func (c *Coordinator) isLocalWorker(agentID, model string) (alias string, ok bool)`.
  - `localSlots map[string]chan struct{}` built in `New`, one per alias with a declared worker and `Parallel() > 0`.

- [ ] **Step 1: Write failing tests.** Extend the fixture with a config that declares `models.local-llama` → `worker_agent = "mock"`, `worker_model = "local/qwen"`, pool `local-llama`, and a mock adapter whose pool is `mock-sub`.
  - `TestLocalWorkerUsageBookedToLocalPool`: delegate with `model = "local/qwen"`; the usage event's pool is `local-llama`. Delegate with another model; pool is `mock-sub`.
  - `TestLocalWorkersRunOneAtATime`: three async local delegations against a mock that records overlap; maximum observed concurrency is 1, and the waiting runs publish `queued`.
  - `TestQueuedLocalRunsDoNotHoldGlobalSlots`: `maxRuns = 2`, three local runs blocked on a gate, then one paid run — the paid run starts while local runs are still queued.
  - `TestCancelQueuedLocalRun` (Review Focus 5): cancel a run waiting on the local semaphore; status `cancelled`; the workspace lock is released; the next local run still gets the permit.
  - `TestLocalWorkerModelCompleteDoesNotDeadlock` (Review Focus 1): the mock's run function calls `c.CompleteModel` (against an `httptest` model server) while it holds the local permit; it returns within 5 s.
- [ ] **Step 2: Run** `go test -race ./internal/coordinator/ -run 'Local' -v` — FAIL.
- [ ] **Step 3: Implement.** In `executeRun`, for a worker run: acquire the local permit (if any) first, then the global slot; publish `queued`/`running` as `acquireWorkerSlot` does. Replace each `ad.Pool()` in `executeRun` with a `pool := c.runPool(ad, run.Model)` computed once. `CompleteModel` takes no permit.
- [ ] **Step 4: Run** — PASS, then Global Constraints commands.
- [ ] **Step 5: Commit** `feat(coordinator): book local worker runs to the local pool and run them serially`

---

### Task 4: Escalation signal and routing

**Files:**
- Modify: `internal/store/store.go` (new migration: `ALTER TABLE runs ADD COLUMN escalated_at TEXT`), `internal/store/routing.go`, `internal/coordinator/coordinator.go` (`Handoff`), `internal/coordinator/recommend.go`
- Test: `internal/store/store_test.go`, `internal/coordinator/recommend_test.go`, `internal/coordinator/local_worker_test.go`

**Interfaces:**
- Consumes: `isLocalWorker`, `models.Client.Healthy`, `ContextTokens`, `ProbeState`.
- Produces:
  - `func (s *Store) MarkRunEscalated(ctx context.Context, runID string) error`
  - `func (s *Store) LatestWorkerRun(ctx context.Context, workspaceID string) (*Run, error)` — most recent `RoleWorker` run in the workspace, `ErrNotFound` if none.
  - `RoutingOutcome.Escalated bool`
  - `RecommendationCandidate` gains `Free bool` (`free`) and `ContextTokens int` (`context_tokens,omitempty`).
  - `Recommendation.LocalGuidance string` (`local_guidance,omitempty`).

- [ ] **Step 1: Write failing tests**
  - Store: `TestMarkRunEscalated` — outcome comes back with `Escalated == true`; migration is idempotent on reopen.
  - `TestHandoffFromLocalToPaidMarksEscalated`: local run completes, `Handoff` to the paid mock → the local run is escalated. Handoff local → local, and paid → paid, mark nothing.
  - `TestRecommendLocalFirstForStrength`: prompt "implement a retry helper" → first candidate is `{agent: mock, model: local/qwen, pool: local-llama, free: true, context_tokens: N}` with reasons containing "Free local model" and "Runs one task at a time"; `LocalGuidance` mentions delegating and verifying.
  - `TestRecommendLocalNotFirstOutsideStrength`: prompt "design the system architecture" with a paid model that has the `architecture` strength → paid first; local reason "Outside local model strengths (architecture)".
  - `TestRecommendLocalBlockedWhenUnreachable`: `/health` returns 503 → `Blocked`, reason "Local server unreachable".
  - `TestRecommendLocalKeepsRankWhileBusy`: local pool snapshot at 100% utilisation → still first; reason "Local server busy: runs queue".
  - `TestRecommendLocalDemotedAfterEscalations`: six escalated local `implementation` runs, paid model with the `implementation` strength and no history → paid first.
  - `TestRecommendNoDuplicateForWorkerModel` (Review Focus 4): `local/qwen` also in the agent's `model_choices` → one candidate for that pair.
- [ ] **Step 2: Run** `go test -race ./internal/store/ ./internal/coordinator/ -run 'Escalat|Recommend' -v` — FAIL.
- [ ] **Step 3: Implement.** Scoring per spec §4. An escalated outcome counts in `total` but not `completed`. Skip `routingQuotaPressure`'s penalty when the pool's plan type is `PlanLocal`, and derive the busy reason from `ProbeState`. `Handoff` calls `LatestWorkerRun` before creating the new run.
- [ ] **Step 4: Run** — PASS, then Global Constraints commands.
- [ ] **Step 5: Commit** `feat(routing): rank the free local worker first and learn from escalations`

---

### Task 5: Briefs

**Files:**
- Create: `internal/coordinator/briefs.go` (move `buildOrchestratorSystemBrief` and `buildWorkerSystemBrief` here)
- Modify: `internal/coordinator/coordinator.go` (`Delegate`, `Handoff`, `MessageWorker` call sites; probe once in `New` or daemon start)
- Test: `internal/coordinator/orchestrator_brief_test.go`, `internal/coordinator/briefs_test.go` (new)

**Interfaces:**
- Consumes: `Config.LocalModel`, `ProbeState`, `ContextTokens`, `isLocalWorker`.
- Produces:
  - `func (c *Coordinator) localEconomy() (alias string, contextTokens, parallel int, hasWorker, ok bool)` — `ok` only when `LocalModel` exists and its last probe was reachable.
  - `func (c *Coordinator) buildWorkerSystemBrief(ctx context.Context, projectID, agentID, model string, budget int) string` — picks the paid or local variant.

- [ ] **Step 1: Write failing tests**
  - `TestOrchestratorBriefEconomy`: with a reachable local worker the brief contains the alias, the context figure, "free", `fleet_recommend_agent`, `fleet_message_worker`, `fleet_handoff`, `model_map`; it still contains the merge-approval sentence and the worktree list.
  - `TestOrchestratorBriefNoLocal`: no probe, or an unreachable probe → no "free", no `model_map`; existing assertions in `orchestrator_brief_test.go` still pass.
  - `TestPaidWorkerBrief`: contains the alias, `model_complete`, `model_map`, "sub-agents", "secrets"; the instruction text (without the project brief) is at most 110 words.
  - `TestLocalWorkerBrief`: no `model_complete`; contains "named files" and "command output"; the project brief portion is at most 1,024 bytes.
  - `TestPaidWorkerBriefServerDown`: unreachable → no offload text.
- [ ] **Step 2: Run** `go test ./internal/coordinator/ -run Brief -v` — FAIL.
- [ ] **Step 3: Implement** with the content in spec §5. Keep each orchestrator part to one short paragraph. Probe local models once at coordinator start so the first run has state.
- [ ] **Step 4: Run** — PASS, then Global Constraints commands.
- [ ] **Step 5: Commit** `feat(coordinator): teach every agent to spend local tokens first`

---

### Task 6: MCP model tools

**Files:**
- Modify: `internal/mcpserver/server.go` (`ControlPlane`, `registerModelTools`), `internal/coordinator/coordinator.go` (`MapModel`), `internal/adapter/claude.go` (`ClaudeAllowedTools`), each adapter's MCP config for the tool timeout
- Test: `internal/mcpserver/server_test.go`, `internal/coordinator/local_worker_test.go`, `internal/adapter/*_test.go`

**Interfaces:**
- Consumes: Task 2's `CompleteResponse` fields.
- Produces:
  - `type MapInput struct { Model, Prompt, System string; Files []string; MaxTokens int; JSONMode bool }`
  - `type MapFileResult struct { File, Content, Error string; Truncated bool }` (JSON: `file`, `content`, `error,omitempty`, `truncated,omitempty`)
  - `type MapResult struct { Results []MapFileResult; RemainingFiles []string; InputTokens, OutputTokens int64 }` (JSON: `results`, `remaining_files,omitempty`, `input_tokens`, `output_tokens`)
  - `ControlPlane.MapModel(ctx context.Context, scope RunScope, in MapInput) (*MapResult, error)`
  - Coordinator field `mapDeadline time.Duration` (240 s; tests shorten it).

- [ ] **Step 1: Write failing tests**
  - `TestModelMapMixedFiles`: three files, the second missing → three results in order, the second with `error`, the others with content; one `model_call` run per attempted file, each with the caller as parent.
  - `TestModelMapDeadlineReturnsPartial`: deadline 100 ms, model handler sleeps 80 ms, four files → at least one result, `remaining_files` non-empty, and results ∪ remaining = input in order.
  - `TestModelMapLimits`: 41 files → error "at most 40 files"; zero files → error.
  - `TestModelMapCancelStopsLoop`: cancel the caller's context mid-loop → no further model requests.
  - `TestModelToolsVisibleToWorkers`: a worker token lists `model_map`; the existing allowlist-parity test passes with `model_map` added to `ClaudeAllowedTools` for both roles.
  - `TestModelCompleteReportsTruncation`: the tool result JSON carries `truncated_files`.
  - Adapter tests: each adapter's generated MCP config or arguments carry the raised tool timeout (see Step 3).
- [ ] **Step 2: Run** `go test -race ./internal/mcpserver/ ./internal/coordinator/ ./internal/adapter/ -v` — FAIL.
- [ ] **Step 3: Implement.** `MapModel` loops serially over `CompleteModel` with one `ContextFiles` entry each. Rewrite the three tool descriptions per spec §6: say the model is free when `free`, list uses, and for `model_map` say to call again with `remaining_files`.
  **Tool timeouts:** look up each CLI's current documentation (`claude`, `codex`, `opencode`, `agy`) for its MCP tool-call timeout setting and default. Set at least 330 s for the reeve server where a setting exists, in the per-run config the adapter already writes (never in user config files). Record in the commit body which CLIs were raised, by which setting, and which have none. For a CLI with none and a default under 240 s, add its limit to that agent's worker brief.
- [ ] **Step 4: Run** — PASS, then Global Constraints commands.
- [ ] **Step 5: Commit** `feat(mcp): add model_map and make model tools report cost and truncation`

---

### Task 7: Offload readout

**Files:**
- Modify: `internal/store/quota.go`, `internal/quota/engine.go`, `internal/api/server.go` (`handleQuotaSummary`, `handleQuotaProbe`), `cmd/reeve/main.go` (`quota` command), `internal/tui` quota view if it renders the summary, `web/src/types.ts`, `web/src/api.ts`, `web/src/components/QuotasView.vue`
- Test: `internal/quota/engine_test.go`, `internal/api/*_test.go`, `web` tests beside the existing ones

**Interfaces:**
- Produces:
  - `type OffloadSummary struct { LocalTokens, LocalGenerated, PaidGenerated int64; LocalSharePct *float64 }` (JSON: `local_tokens`, `local_generated`, `paid_generated`, `local_share_pct`; nil share when nothing was generated).
  - `func (e *Engine) Offload(ctx context.Context, cfg *config.Config, since time.Time) (OffloadSummary, error)`
  - `GET /api/v1/quota` response adds `"offload": {"24h": OffloadSummary, "7d": OffloadSummary}`.

- [ ] **Step 1: Write failing tests**
  - `TestOffload`: seed usage — local pool: input 1000, output 200, thinking 100; paid pool: input 50, output 600, thinking 100, cache read 9000. Expect `LocalTokens 1300`, `LocalGenerated 300`, `PaidGenerated 700`, share 30.0. Events older than `since` are excluded. No events → nil share.
  - API: the quota response has `offload.24h` and `offload.7d`; `pools` is unchanged.
  - Web: the readout shows "30% of generated tokens" from a fixture and is absent when no pool has plan type `local`.
- [ ] **Step 2: Run** `go test ./internal/quota/ ./internal/api/ -run Offload -v` and `cd web && npm test` — FAIL.
- [ ] **Step 3: Implement.** One grouped SQL query by pool; classify pools by config plan type. CLI line format: `Local offload: 41% of generated tokens (24h), 37% (7d); 1.2M tokens handled locally (7d)`; print nothing when there is no local pool.
- [ ] **Step 4: Run** — PASS; Global Constraints Go and web commands.
- [ ] **Step 5: Commit** `feat(quota): show the share of work handled by the local model`

---

### Task 8: Documentation and live check

**Files:**
- Modify: `README.md`, `docs/architecture.md`

- [ ] **Step 1:** README — the five new `[models.local-llama]` fields with the example from spec §1, how to add a `llama.cpp` provider to OpenCode so `worker_model` resolves, and a short section "How reeve saves paid tokens" (routing, briefs, `model_map`, the readout).
- [ ] **Step 2:** `docs/architecture.md` — `model_map` contract, the new `model_list` and `model_complete` fields, `escalated_at`, the routing rule and the lock order (local permit, then global slot).
- [ ] **Step 3: Live check** (manual, needs the local server and OpenCode; not part of `go test`). Add the worker block to a scratch config, start the daemon on a scratch project, and confirm: `fleet_recommend_agent` ranks the local worker first for a small implementation prompt; a delegated local run completes and `reeve quota` attributes it to `local-llama`; `model_map` over three files returns three results. Record the outcome in the PR description, including anything that could not be checked.
- [ ] **Step 4: Commit** `docs: describe local-first delegation`
