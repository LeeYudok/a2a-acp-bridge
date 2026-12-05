**English** | [한국어](README.ko.md) | [中文](README.zh.md) | [日本語](README.ja.md)

# dok3orchestrator

Created by [LeeYudok](https://github.com/LeeYudok). Released under [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) for attribution.

`dok3orchestrator` is a **single-binary Go orchestrator & MCP/A2A/ACP bridge** that lets multiple AI coding agents (`agy`, `codex`, `claude`, `hermes`, `pi`, and any dynamic CLI registered in `agents.json`) delegate tasks to one another and coordinate through a shared board.

- **Built-in executors**: `agy` (persistent ACP session pool), `codex` (`codex exec --json`), `claude` (`claude -p --output-format json`)
- **Dynamic executors (`agents.json`)**: `pi` (`pi -p --mode json --session-id` multi-turn & session resume), `hermes` (`hermes acp --accept-hooks` persistent ACP), and generic `command` CLIs
- **Interfaces**: MCP stdio server (`dok3orchestrator mcp`), A2A HTTP server (`serve-a2a`), CLI (`ask-agent`, `ask-agy`, `ask-codex`, `ask-claude`, `coord`, `pool`, `cards`, `credentials`, `audit`)

### Per-agent authentication, authorization, and audit

Set `A2A_AGENT_CREDENTIALS_FILE` to enable strict per-agent authentication for a loopback `serve-a2a` listener, MCP stdio, and CLI. Manage individual agent/session credentials with `dok3orchestrator credentials issue|rotate|revoke|list` (mode `0600` JSON storing only SHA-256 digests; `admin` is reserved for `agent_id: "user"`).

In strict mode, the server binds message senders, scopes inbox/task/delegation/cancel/checkpoint operations to participants, blocks arbitrary coordinator self-promotion, requires operator `assign` or two-step `handoff` → `accept` (and #105 `set_deputy` / `set_succession` / `succeed` on absence), verifies owner-only (`0700`/`0600`) storage isolation, and writes sanitized audit records (`audit.jsonl`, excluding tokens and message bodies). Direct agent CLI commands are denied; agents use MCP or loopback HTTP with `A2A_AGENT_TOKEN`.

MCP stdio tools run concurrently, so messages can be sent while a delegation is running. `notifications/cancelled` cancels the request with the matching ID. The server checks for cancellation immediately before committing a message or role change. Committed changes remain in effect. Repeating a request ID in the same MCP session does not send the message twice.
- **Zero external dependencies**: Built with Go 1.22+ standard library only (no Node.js, Python, or third-party Go packages). Copy one binary to run anywhere, including air-gapped Linux or SSH hosts.

```sh
# 1. Build and install
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator

# 2. Register MCP server in AGY, Codex, and Claude Code
agy mcp add --env A2A_AGENT_ID=agy dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
codex mcp add --env A2A_AGENT_ID=codex dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
claude mcp add dok3orchestrator -e A2A_AGENT_ID=claude -- ~/.local/bin/dok3orchestrator mcp

# 3. Delegate multi-turn development to Pi via ask-agent
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "Add unit tests for auth middleware"
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "Run the new tests and verify they pass"

# 4. Delegate to AGY or Claude Code using named sessions (-s)
dok3orchestrator ask-agy -s backend -mode auto "Review error handling in middleware"
dok3orchestrator ask-claude -s review "Check recent commits for missing error wrapping"
```

---


> **Renamed (#63):** the project, Go module, binary and data folder were renamed from `dok3-orchestrator` to `dok3orchestrator`. On first start, an existing `~/.local/share/dok3-orchestrator` is moved to `~/.local/share/dok3orchestrator` (no symlink is left; restart processes that still run the old binary). Update MCP client configs to run `dok3orchestrator mcp`.

## 0. Agent Quick-Start Guide

Any AI agent (Codex, Claude Code, AGY, Hermes, etc.) can orchestrate other agents via `dok3orchestrator` MCP using this **4-step loop**:

### Step 1: Discover available agents & lease (`a2a_discover_agents`)
```json
{}
```
- Check `agents[]` for `executable: true` and `executor.type` (`acp` | `codex` | `claude` | `pi` | `command`).
- Check `coordinator` / `coordinator_status` at the top of the response (or run `dok3orchestrator coord status`) to see the current coordinator. `coord.json` is the single source of truth for the active coordinator.

### Step 2: Coordinator assignment, handoff & succession (`a2a_coordinator_lease`)
Only one coordinator holds the `coord.json` lease at a time, and `coord.json` is the single source of truth (`dok3orchestrator coord status` is the canonical check command). Claim the lease when it is vacant (`expected_term: 0`) (#103·#105):
- **Operator direct assignment**: `dok3orchestrator coord assign --by user -to codex -reason "Lead this batch"` (or HTTP `a2a/coord` with `A2A_PRIVILEGED_WRITE_TOKEN`) immediately assigns leadership and records `assigned_by: "user"`.
- **Grant-only handoff**: The active coordinator transfers leadership via `handoff` (`expected_term` CAS). Non-coordinator `claim`/`force` requests are rejected; an active leader re-claiming its own term only refreshes `active_agents`.
- **180s absence revocation & succession**: The leader sends heartbeats (`renew`/`heartbeat`, recommended every 60s; `hold_lease` renews while delegating). If no heartbeat arrives for `coordinator_absent_after` in `jobs.json` (default `180s`), the lease is marked `revoked: "absent"`, announced to all registered agents and `user`, and succeeded by (1) the designated deputy (`coord deputy`) if registered, available (not on cooldown, heartbeat-fresh), and `coordinator_capable: true`, else (2) the first eligible agent in the operator-approved priority list (`coord succession --by user` or `jobs.json` `coordinator_succession`), else (3) left vacant with an operator alert while in-flight jobs continue. Returning absent leaders cannot reclaim automatically.
- Every delegation prompt automatically appends the current coordinator (`leader`, `term`, lease deadline) and reporting target (`from_agent`).
- `assign`, `claim`, `handoff`, and lease expiration automatically broadcast a `sync` notice to every registered agent's inbox and emit a `coordinator` event to the `#93` notify hook.
- Omitting `active_agents` auto-fills all executable cards; providing a partial list warns about missing executable agents.
- Cards with `coordinator_capable: false` are rejected for `claim` and direct `handoff` unless `force: true` and `reason` are explicitly provided (recorded in `coord.json` as `coordinator_capable_override`).
```json
{"action": "claim", "agent_id": "codex", "expected_term": 0}
```

### Step 3: Delegate work (`a2a_delegate_to_agent`)
Use `a2a_delegate_to_agent` for any registered agent. Isolate parallel tasks by giving each worker its own `cwd` (git worktree).

- **Delegate development to Pi (write access + `session_name` multi-turn)**:
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "feat-auth",
    "sandbox": "workspace-write",
    "cwd": "/path/to/worktree",
    "prompt": "Implementation scope, target files, and test command to pass..."
  }
  ```
- **Delegate read-only code review to Pi (`read-only` is default)**:
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "review-auth",
    "sandbox": "read-only",
    "cwd": "/path/to/worktree",
    "prompt": "Review changed files for missing edge cases and test coverage"
  }
  ```
- **Multi-turn & async**:
  - Calling again with the same `session_name` resumes the previous `session_id` automatically.
  - Pass `"async": true` for long tasks to receive a `task_id` immediately, then collect results in Step 4.

### Step 4: Collect results (`a2a_task_status` & `a2a_receive_messages`)
- `a2a_task_status({"task_id": "task-..."})`: Check `completed` / `failed` / `canceled` state. A cancelled ACP turn is recorded as `canceled`, not `completed`.
- `a2a_receive_messages({"agent_id": "codex"})`: Read `reply` messages sent back to your inbox.

### Executor Comparison

| `executor.type` | Examples | Multi-turn & Resume | Read-only Sandbox | Crash Recovery |
| :--- | :--- | :--- | :--- | :--- |
| `acp` | `agy`, `hermes` | Persistent pool + `session/resume` | `mode: "plan"` | Auto-restarts dead worker once |
| `pi` | `pi` | `--session-id` (pre-assigned) | `read-only` (`--tools read,grep,find,ls`) | Auto-resumes once on crash (`recovered: true`) |
| `codex` | `codex` | `exec resume <thread_id>` | `sandbox: "read-only"` | Re-call with same `session_name` |
| `claude` | `claude` | `--resume <session_id>` | `permission_mode: "plan"` | Re-call with same `session_name` |
| `command` | Generic CLI | One-shot | Depends on CLI | Re-call |

### Dynamic `agents.json` example (`~/.local/share/dok3orchestrator/agents.json`)
```json
[
  {
    "id": "pi",
    "availability": "unknown",
    "coordinator_capable": false,
    "family": "pi",
    "name": "Pi Coding Agent",
    "version": "1.7.0",
    "protocols": ["Pi-print-json", "A2A-1.0"],
    "endpoint": "pi -p --mode json",
    "capabilities": {"code_generation": true, "code_review": true, "async_queue": true, "multi_turn": true, "session_resume": true},
    "executor": {"type": "pi", "command": ["pi"]}
  },
  {
    "id": "hermes",
    "family": "hermes",
    "name": "Hermes Agent",
    "version": "0.23.5",
    "protocols": ["ACP-stdio-jsonrpc-2.0", "A2A-1.0", "MCP"],
    "endpoint": "hermes acp --accept-hooks",
    "capabilities": {"streaming": true, "session_resume": true, "session_pool": true, "multi_turn": true},
    "executor": {"type": "acp", "command": ["hermes", "acp", "--accept-hooks"]}
  }
]
```

---

### Codex worker routing

Set `agent` on `a2a_delegate_to_codex` or pass `ask-codex -agent ID` to run a registered Codex wrapper, for example a card with `"command": ["codex-wrapper", "-c", "model=example"]`. Codex executor commands are supported as well. The worker ID is passed to the `dok3orchestrator` MCP server and used for board tasks and heartbeats.

`sandbox: "danger-full-access"` requires `A2A_ALLOW_YOLO=1` and the active coordinator or operator. MCP uses the host-configured `A2A_AGENT_ID` for privileged calls and coordinator lease mutations. Local operators explicitly set `A2A_AGENT_ID=user`. HTTP operators authenticate with a bearer token configured through `A2A_PRIVILEGED_WRITE_TOKEN`.

## Monitor snapshot

`GET /monitor/snapshot` reports agent availability separately from activity `state`. Set `availability` to `available`, `limited`, `unavailable`, or `unknown` in a card. Missing or invalid values become `unknown`. Invalid values generate a discovery registry warning. Optional `resume_at` and `availability_updated_at` use RFC3339. Use a short, non-sensitive `status_reason` and set `coordinator_capable` to declare coordination capability. A past `resume_at` leaves availability unchanged.

The issue's initial rollout values are shown below. Add these fields to the corresponding full cards as needed and update them to reflect current quotas.

| Agent | Availability | Resume at | Status reason | Coordinator capable |
| --- | --- | --- | --- | --- |
| `codex`, `codex-deepseek`, `pi` | `available` | | | `codex`: `true` |
| `claude` | `limited` | `2026-11-23T02:00:00+09:00` | Claude API quota | |
| `agy` | `limited` | | Antigravity quota | |

`a2a_discover_agents` (`free_slots`) and `dok3orchestrator watch` (`watch/started`, `pool/slots`) report remaining slots strictly for actually registered cards (`agents.json` plus built-ins), so unregistered families in `pool.json` are excluded.

### Agent roles

Use `role set <agent> "<label>"`, `role clear <agent>`, or `role list`. MCP exposes `a2a_agent_role` and HTTP exposes `a2a/role`. The active coordinator or operator can change a role. Labels are a single line of up to 120 characters and are stored in `roles.json` next to the coordinator lease.

The monitor shows the active coordinator first. Agent rows include optional role and update time, plus any card `family`, `model` and `icon` metadata. Built-in cards use `model: "auto"` because the CLI selects the model at runtime.

### Task-specific Git worktrees

Run a delegation in a dedicated checkout based on a commit, branch, or tag:

```sh
dok3orchestrator ask-agent -agent codex -cwd /path/to/repo -worktree HEAD -sandbox workspace-write "Add the regression test"
```

Use `worktree_base` in MCP delegation calls. For direct A2A delegation, authenticate with the operator bearer token configured by `A2A_PRIVILEGED_WRITE_TOKEN`. The worker starts at the new checkout's root. Uncommitted changes from the source checkout stay in the source checkout.

Each task detail records `worktree.base_commit` and `worktree.path`. The monitor exposes only `base_commit`. Checkouts stay under `worktrees/` beside the board file so you can inspect changes and remove the checkout with Git once finished. When starting a named session, specify the worktree on the first turn and omit the option on following turns to use the saved directory. To compare parallel workers, submit the same commit SHA to each delegation.

### Group delegation and file checkpoints

```sh
dok3orchestrator ask-group -agents codex,claude -worktree HEAD "Review this error handling"
dok3orchestrator group <group-id>
dok3orchestrator checkpoint <task-id>
dok3orchestrator restore <task-id> <checkpoint-commit>
```

A group pins one commit for 2–16 workers. **Independent tasks and reviews default to group delegation (#97).** `quorum` defaults to `jobs.json` `review_quorum` (default `2`), and `GroupResult` reports `quorum`, `succeeded`, `failed`, `pending`, `quorum_met`, `diverged`, `escalation`, `warning`, and registered-card `free_slots`. When a single read-only review delegation has peer candidates (`review_agents` or `default_fallback`) and `review_quorum >= 2`, it automatically expands into a parallel review group on the same commit and records all worker tasks under one `group_id`. Conflicting stances or judge verdicts escalate to the delegator with each reviewer's `EVIDENCE:` lines (#95). Single delegations whose prompt contains multiple independent items (2+ checklists, 2+ distinct issue numbers, or 3+ list items) trigger `parallel_split` (`warn` by default, `enforce` to reject, `off` to skip). It records each admission or execution result and its task ID, so other workers' results remain available when one fails or pool capacity is exhausted. The monitor includes each grouped task's `group_id`. MCP offers `a2a_delegate_group`, `a2a_group_status`, `a2a_task_checkpoint`, and `a2a_restore_checkpoint`.

Checkpoint a completed, failed or canceled worktree after its writers have stopped. The checkpoint is a local Git commit reachable from `refs/dok3/checkpoints/`. It captures tracked and non-ignored untracked files at their current working-tree contents, including deletions. Restore creates a fresh worktree and task record using that commit. The source task must stay on the board. Once cleanup records the shared Git directory, restore can locate the checkpoint after worktree removal. Git submodule contents, ignored untracked files, process state, and CLI conversation history are outside the file checkpoint.

### Clean up after publishing

After a PR merges or a commit lands directly on the remote `main`, finish the task with:

```sh
dok3orchestrator cleanup-worktree <task-id> <published-commit-sha>
dok3orchestrator cleanup-worktree --merged
```

The command fetches `origin/main` and verifies the published commit, the checkout HEAD and any unstaged or untracked changes before removal. It compares changes as Git content and refuses removal for staged, ignored, unmerged, or hidden-index changes. Cleanup closes named sessions that point into the removed checkout. Task history and local checkpoint refs remain available. The equivalent MCP tool is `a2a_cleanup_worktree`.

The CLI's `--merged` option checks all finished task checkouts on the board. It removes a checkout only when its HEAD differs from the task's recorded base, is reachable from freshly fetched `origin/main`, and the checkout is clean. Staged, unstaged, untracked, and ignored files all prevent bulk removal. The JSON output reports each checked task and the reason it was skipped.

### Managed jobs: run until done, completion checks, fallback and restart recovery

Every delegation (ACP, Codex, Claude, Pi and command executors) runs through the same job loop and stores a job record on the board task (`task.job`). The record holds the full prompt, working directory, mode, model, completion check, resume policy, attempt count, phase and the process that runs it. `a2a_task_status` returns it.

| Option (MCP / CLI) | Effect |
|---|---|
| `verify` / `-verify` | Shell command run in the task directory after each turn. A non-zero exit sends its output back to the same session and tries again. |
| `max_attempts` / `-max-attempts` | Turn limit (1–10, default 3). Verification retries and restart resumes share it. |
| `resume` / `-resume` | `session` (default) or `manual`. Decides what happens after the running process disappears. |
| `until_done` / `-until-done` | Default `true` (`false` for command executors, which may not understand the contract). Adds a completion contract to the prompt: the agent writes `DOK3_DONE` as the last line only when everything is finished. A turn without it gets a follow-up turn in the same session until `max_attempts`; then it attempts a settlement note before handing off or entering `input-required`. The marker line is removed from the stored reply. |
| `fallback` / `-fallback` | Ordered list of other agent IDs. When the current agent uses all attempts, fails with a runtime error after its attempts, or its session cannot be reconnected, the job is handed to the next agent under the same task ID and working directory, with a fresh attempt count, the original request and the previous agent's last reply. `job.handoffs` records each hand-off. |
| `judge` / `-judge` | `auto` (default) or `off`. When a write job (not read-only) finishes without a `verify` command, another agent from `judge_agents` judges it read-only from the request, the final reply and `git status`/`git diff --stat`. For `VERDICT: DONE`, the judge must include an `EVIDENCE:` line with a command result, file excerpt or log it checked. A DONE without evidence is treated as CONTINUE. CONTINUE sends the remaining work back to the same session within `max_attempts`. If no candidate can provide a verdict, the job records that it skipped judging. See `job.verdict` and `job.verdict_evidence`. |
| `require_evidence` | Default `true` (`jobs.json` `require_evidence`). When an agent job (any executor except one-shot command executors) ends with a reply that has no `EVIDENCE:` line, the same session is asked once more per attempt to add `EVIDENCE:` (file:line, command and result, commit SHA or URL) and `UNVERIFIED:` lines. If attempts run out, the job goes to `input-required`. A passing `verify` command is recorded as the evidence line, so verified completions are not asked again. The stored reply shows `evidence` (`present`, `weak` or `missing`). |
| `hold_lease` / `-hold-lease` | While the job runs, renews the coordinator lease of the delegating agent before it expires. Renewal stops when the job ends. |
| `prompt_contract` (`jobs.json`) | `enforce` (default) | Enforces the delegation-prompt contract (#98). A write delegation must state 목표, 근거 자료, 범위, 금지 구역, 검증, 보고 형식; a review delegation additionally needs 대상 커밋 and 관점. Items are recognised as `## 목표` headers or `목표:` line prefixes. `enforce` rejects the delegation and lists the missing items, `warn` lets it through with a warning on the reply (`BoardWarning`), and `off` skips the check. The orchestrator also appends the verify command and the EVIDENCE/UNVERIFIED report contract to the worker prompt (all backends), and `contract` artifacts on the job record the check result. Missing items are listed in Korean with `dok3orchestrator prompt-template task|review|investigate` as the empty-frame reference. |

Defaults live in `~/.local/share/dok3orchestrator/jobs.json` (override `A2A_JOBS_FILE`), for example `{"default_fallback":["agy","codex","claude"],"max_attempts":3,"judge":"auto","prompt_contract":"enforce"}`. Without `fallback`, a delegation uses `default_fallback` minus its own agent and any agent that cannot run; `fallback: "none"` turns it off. `judge_agents` defaults to `default_fallback`. Usage-limit errors (429, rate limit, quota, usage limit) do not use an attempt: the agent cools down for 30 minutes (board `cooldowns`), hand-offs skip agents that are cooling down, and with nowhere to go the job is suspended until `job.not_before` and resumed by the watcher.

## Delegation prompt template

`dok3orchestrator prompt-template task|review|investigate` prints an empty-frame prompt that satisfies the delegation-prompt contract. `task` covers the six write items, `review` adds 대상 커밋 and 관점 for read-only review delegations, and `investigate` is the read-only variant without commit/perspective. Fill in each frame before delegating; under `prompt_contract: enforce` the orchestrator rejects a delegation whose prompt misses a frame and lists what is missing.

Set `stall_timeout` in `jobs.json` to a positive duration such as `10m` (the default). During an ACP, Codex or Pi turn, each progress event resets this timer. For Claude, it caps the whole turn because its result arrives as one JSON object. A turn timeout uses the existing runtime-error retry and fallback policy. The job-level deadline and explicit cancellation keep their own behavior.

| `jobs.json` key | Default | Effect on ACP jobs |
|---|---|---|
| `close_session_on_done` | `true` | Releases the worker when the job reaches `done`, provided no other request is using it. Named sessions and jobs with `resume=session` keep their reloadable session. The board keeps the job's session ID. |
| `session_idle_ttl` | `"30m"` | Stops workers after the configured idle duration. `"0"` disables idle eviction. Active and queued ACP requests are protected. An evicted worker's session can be loaded again when the runtime supports it. |
| `message_contract` | `"warn"` | Board message contract (#102). `delegate` needs goal, sources, ask, constraints and reply format labels. `review` and `reply` need a concrete `EVIDENCE:` block and an `UNVERIFIED:` line, must continue the asker's thread (`thread`), and need `DECISION:` when the question asked for one (`decision`). `warn` records `contract_missing` and returns `warnings`; `enforce` rejects those messages; `off` skips checks and scoring. `chat` and `sync` are never checked. |
| `require_evidence` | `true` | See the `require_evidence` job option. |
| `review_quorum` | `2` | Minimum distinct workers for automatic review groups, `a2a_delegate_group` default quorum, and parallel `judge` verification (#97). Set to `1` to allow single-reviewer mode. Conflicting verdicts/stances escalate to the delegator with `EVIDENCE:` lines. |
| `review_agents` | `default_fallback` | Candidate reviewer order for automatic review groups (#97). Falls back to `default_fallback` when omitted. |
| `parallel_split` | `"warn"` | Single-delegation guard for prompts containing multiple independent items (2+ checklists, 2+ distinct issues, or 3+ list items) (#97). `warn` attaches a warning and artifact recommending `a2a_delegate_group` with current free slots; `enforce` rejects the single delegation; `off` skips checks. |
| `handoff_thresholds` | `20%` ctx / `85%` acct | Preemptive handoff thresholds before hitting context or account quota limits (#106). |
| `work_assignment` | `auto_request_work: false` | Two-way work assignment settings (`idle_threshold`, `response_timeout`) for worker pull requests and coordinator rollcall (#112). |
| `notify` | disabled | Sends job status notifications (`completed`, `failed`, `input-required`, `suspended`, `coordinator`) via registered backends (`notify_queue`, `discord`, `telegram`, `kakao`, `webhook`, `command`) (#93·#101). Delivery retries once on failure and logs errors without blocking job state transitions. Shutdown waits up to 5 seconds for pending notifications and cancels any remaining deliveries. |

Example `jobs.json` notification configuration (`notify_queue` inserts into `doksamlabs.public.notify_queue` over `ssh pig` using base64-encoded values and routes to `discord:<project>` resolved from `git-common-dir` when `<project>` is a valid 1–32 character lowercase slug (`[a-z0-9_-]{1,32}`), falling back to `discord` otherwise; no webhook URLs or DB credentials are stored in `dok3orchestrator`):

```json
{
  "notify": {
    "enabled": true,
    "backend": "notify_queue",
    "states": ["completed", "failed", "input-required", "suspended"],
    "host": "pig",
    "source": "dok3orchestrator"
  }
}
```

Omit `states` to receive all four states, or restrict it (for example `["failed", "input-required"]`) to alert only when intervention is needed.

| Job phase | What happens |
|---|---|
| `running` | The agent runs a turn. The default completion contract requires `DOK3_DONE`. When a write job has no `verify` command, `judge=auto` can check the result. Missing completion, a CONTINUE verdict, or a retryable error can trigger another turn. |
| `verifying` | The job runs its `verify` command and retries if the check fails with attempts remaining. |
| `settling` | After exhausting attempts, an eligible job records progress before handing off to the next `fallback` agent or reporting a final status such as `input-required`. |
| `suspended` | The deadline or usage limit paused the job. The watcher can resume it when eligible. |
| `reconnecting` | After the old runner exits or a turn must be retried, the runner tries to attach to the recorded session. |
| `interrupted` | The task needs input. The board records the reason in `job.last_error`. |
| `done` | The task is completed, failed, or canceled. The board retains its history. ACP cleanup follows the settings above. After publication, `cleanup-worktree --merged` can remove the clean checkout. |

When a writable job uses all its attempts and has a session, it enters `settling`. Up to two extra turns in that session can write `.dok3-settlement-<task-id>-<agent-id>.md` in the working directory. Each turn has a 90-second ceiling, and the regular attempt count stays the same. The handoff or final reply includes the filename when the file was saved. Archive any untracked settlement note you want to keep before running `cleanup-worktree`; the cleanup check protects it like other untracked files. With `resume=session`, recovery continues an interrupted settlement and uses any note already saved.

`job.phase` is `running`, `settling`, `verifying`, `reconnecting`, `suspended`, `interrupted` or `done`. Jobs do not stop before the work is finished: a runtime error (worker exit, RPC failure) is retried after a back-off in the same session while attempts remain, and hitting the execution time limit (CLI `-timeout`, `AsyncTimeout`) suspends the job instead of cancelling it, even when the deadline fires before a runtime session ID is recorded (recovery then starts a fresh session with the original request). A suspended job stays `working`; when its process ends or cooldown expires, recovery continues it. Only an explicit cancel (`a2a_task_status` with `state: "canceled"`) or completion ends a job.

### Resident Daemon Mode (Recommended, #100)

To keep delegated workers alive even when the caller session (Claude Code, Codex, AGY) disconnects or exits, run `serve-a2a` as a resident daemon and configure MCP clients in thin-client mode (`A2A_SERVER_URL` + `A2A_SERVER_TOKEN_FILE`):

```sh
# 1. Install and start the resident launchd daemon (macOS, RunAtLoad + KeepAlive)
scripts/launchd-serve-a2a.sh install
scripts/launchd-serve-a2a.sh status

# 2. Register MCP clients to route delegation, status, and cancel through the daemon
claude mcp add dok3orchestrator \
  -e A2A_AGENT_ID=claude \
  -e A2A_SERVER_URL=http://127.0.0.1:8765 \
  -e A2A_SERVER_TOKEN_FILE=$HOME/.local/share/dok3orchestrator/serve-a2a.token \
  -- ~/.local/bin/dok3orchestrator mcp

codex mcp add \
  --env A2A_AGENT_ID=codex \
  --env A2A_SERVER_URL=http://127.0.0.1:8765 \
  --env A2A_SERVER_TOKEN_FILE=$HOME/.local/share/dok3orchestrator/serve-a2a.token \
  dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp

agy mcp add \
  --env A2A_AGENT_ID=agy \
  --env A2A_SERVER_URL=http://127.0.0.1:8765 \
  --env A2A_SERVER_TOKEN_FILE=$HOME/.local/share/dok3orchestrator/serve-a2a.token \
  dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
```

- **Thin-client fallback**: When `A2A_SERVER_URL` is configured, MCP forwards delegation (`a2a_delegate_to_*`, `acp_delegate_to_agy`, `a2a_delegate_group`), status/cancel (`a2a_task_status`, `a2a_group_status`), and `acp_session_control` to `serve-a2a` so worker processes belong to the daemon. If the daemon is unreachable, MCP logs a warning, attaches `daemon_warning`, and falls back to in-process execution. (Pass `A2A_PRIVILEGED_WRITE_TOKEN` on both daemon and client when delegating with `worktree_base` or `a2a_delegate_group` over HTTP.)
- **Detached workers (`setsid`)**: Worker subprocesses run in their own Unix session/process group (`Setsid: true`), isolating them from parent terminal signals while explicit cancellation still terminates the entire worker group.
- **Mission survivorship, stale recovery & coordinator handoff**:
  - `a2a_delegate_group` supports `mission: true` (CLI `-mission`) so surviving group members automatically take over failed, killed, or rate-limited tasks under the same task ID and checkout.
  - When all candidates are in quota cooldown, the job stays `suspended` (not counted as stale in `pool status`) and `serve-a2a` auto-resumes with the first candidate whose cooldown expires.
  - If only one agent survives and no independent judge is available, completion appends an `UNVERIFIED` quorum notice and notifies the operator.
  - When the original delegator is no longer the active coordinator (`coord.json`), completion/interruption results are delivered both as a `reply` to the original delegator (visible via `inbox`/`watch` on reconnect) and as a `sync` handoff to the active coordinator.
  - `serve-a2a` recovery (`-recover-interval`, default 30s) claims orphan and stale `working` jobs (including live-PID heartbeat-stale ghosts), hands them off to surviving fallbacks, or transitions unrecoverable/jobless stale tasks to `input-required` with notification so stale ghosts do not accumulate.
- **Reconnect check**: Run `dok3orchestrator status --mine` (or MCP `a2a_task_status({"mine": true})`) to view a single summary (`working`, `suspended`, `completed`, `input_required`, `failed`, `canceled`) and task list for all tasks you delegated.

### Web Dashboard UI, Queue Scheduler, Preemptive Handoff & Interactive Sessions

- **Web Dashboard UI**: `serve-a2a` serves built-in HTML dashboards at `/`, `/ui`, `/v1/ui`, `/v2/ui`, `/v3/ui`, and `/v4/ui` without requiring a token for the static HTML, while `/monitor/snapshot` and `/a2a` remain protected by `RequireToken`.
- **Auto-dispatch Queue Scheduler (#108)**: Manage approved pending tasks with `dok3orchestrator queue` (and MCP scheduler tools) so idle executable agents automatically pick up ready tasks within `pool.json` limits without duplicate assignment.
- **Two-way Work Assignment (#112)**: Idle workers can pull work (`work` / `request_work`), and the coordinator can run `rollcall` checks to verify active work, remaining quota, and idle status before assigning tasks.
- **Preemptive Handoff (#106)**: `dok3orchestrator handoff` (and `a2a_handoff`) transfers in-flight work—and coordinator leadership if the caller is the active leader—to a healthy candidate before hitting `handoff_thresholds`.
- **Interactive Sessions & Long-Poll (#89·#91)**: Register live interactive sessions (`dok3orchestrator session` / `dialog`), target messages to a specific session (`to_session`), and receive push/long-poll updates via `dok3orchestrator wait` without manual polling.

Async jobs run in the server process and do not depend on the request connection. `serve-a2a` recovers jobs when it starts and then every `-recover-interval` (default 30s). To keep it running at all times on macOS, install it as a launchd user agent with `scripts/launchd-serve-a2a.sh install` (RunAtLoad, KeepAlive, token file `~/.local/share/dok3orchestrator/serve-a2a.token`, log `~/Library/Logs/dok3orchestrator/serve-a2a.log`, health check `GET /healthz` without a token); `status` and `uninstall` are also available. The MCP server does so when `A2A_RECOVER_JOBS=1`. `dok3orchestrator recover` runs recovery once and waits for resumed jobs. Recovery takes over `working` jobs whose process is gone or whose heartbeat has gone stale. A job with `resume=session` and a recorded session reconnects to that ACP session and continues under the same task ID with a prompt that tells the agent to check prior progress and skip finished steps. A job stopped in the `verifying` phase reruns the check before it sends another turn. Recovery reconnects in the background, so it does not delay server start. A job that cannot reconnect, has `resume=manual`, or has used all attempts becomes `input-required` with phase `interrupted` and the reason in `job.last_error`. Recovery never takes over a job actively running in the same process or freshly heartbeating in a live runner, and every board change checks that the current process owns the job and that the task has not ended. Cancelled turns end as `canceled`, failed checks end as `failed`, and an empty reply without a check ends as `input-required`. `job.verified` is `true` only when the `verify` command passed. `hold_lease` requires the delegating agent to match the host-configured `A2A_AGENT_ID`. Codex, Claude and Pi resume by their session or thread ID; command executors have no session, so they are retried with the original request and cannot be resumed after a restart (they hand off to `fallback` instead). A host that is powered off cannot run jobs; recovery starts when the server starts again.

## 1. Architecture & Protocols

```
┌────────────────┐ ┌────────────────┐ ┌────────────────┐ ┌────────────────┐
│      AGY       │ │     Codex      │ │  Claude Code   │ │ Human · Script │
└────────────────┘ └────────────────┘ └────────────────┘ └────────────────┘
     MCP stdio          MCP stdio          MCP stdio       CLI · A2A HTTP
         │                  │                  │                  │
         ▼                  ▼                  ▼                  ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ dok3orchestrator (Single Go Binary) · internal/ packages               │
│ cli ─▶ mcp · a2a ─▶ dispatch (tool routing & coordinator lease)         │
│                                                                         │
│ ┌───────────────┐ ┌───────────────┐ ┌───────────────┐ ┌───────────────┐ │
│ │ acp           │ │ codex/claude  │ │ pi            │ │ board         │ │
│ │ SessionPool   │ │ exec / -p     │ │ -p --mode json│ │ tasks/msgs    │ │
│ │ cancel/resume │ │ JSONL / JSON  │ │ auto-recover  │ │ flock atomic  │ │
│ └───────────────┘ └───────────────┘ └───────────────┘ └───────────────┘ │
└─────────────────────────────────────────────────────────────────────────┘
```

- **State & locking**: Tasks, messages, and named sessions are stored in `~/.local/share/dok3orchestrator/a2a_board.json`; coordinator leases in `coord.json`. Each file is protected by its own `flock` and atomic temp-file replacement.
- **Pi deterministic session & crash recovery**: Before starting `pi`, `dok3orchestrator` pre-assigns a deterministic `session_id` (`a2a-pi-<hash/task_id>`) and persists it to the board. If `pi` exits abnormally mid-turn (`ctx.Err() == nil`), it automatically retries once with the same `--session-id` (`recovered: true`).

---

## 2. MCP Tools

| Tool | Purpose | Required | Optional |
| :--- | :--- | :--- | :--- |
| `a2a_discover_agents` | List current coordinator (`coordinator`/`coordinator_status` at the top), agent cards (`executable`, `executor`), named sessions, alive interactive sessions (5m heartbeat, `agent_sessions`), recent tasks, and warnings | — | `cwd`, `agent_id` |
| `a2a_register_session` | Register or refresh (heartbeat) an interactive agent window (`agent`, `name`, `cwd`/`workspace`, `repo_root`, `last_seen_at`) | `agent_id` | `session_id`, `name`, `cwd`, `workspace`, `from_agent` |
| `a2a_list_sessions` | List interactive agent sessions, optionally filtered by `cwd` (or git toplevel), `agent_id`, and `alive_only` | — | `include_closed`, `alive_only`, `agent_id`, `cwd` |
| `a2a_close_session` | Mark an interactive session closed | `session_id` | — |
| `a2a_wait_message` | Long-poll for messages addressed to `session_id` (plus agent broadcasts) | — | `session_id`, `agent_id`, `timeout_ms`, `timeout_seconds`, `unread_only`, `mark_read`, `from_agent` |
| `a2a_pool` | Inspect or set per-family concurrency bounds (`status` \| `set`) | `action` | `family`, `min`, `max`, `max_total` |
| `a2a_coordinator_lease` | Manage coordinator lease & succession (`status` \| `assign` \| `claim` \| `renew` \| `heartbeat` \| `handoff` \| `set_deputy` \| `set_succession` \| `check_absence`); `coord.json` is the single source of truth (`dok3orchestrator coord status`). Broadcasts `sync` notices + `coordinator` notify events on `assign`/`claim`/`handoff`/expiry, auto-fills/warns `active_agents`, and enforces `coordinator_capable` unless `force`+`reason` (#103·#105) | `action` | `agent_id`, `expected_term`, `ttl_seconds`, `reason`, `to_agent`, `active_agents`, `succession`, `availability`, `resume_at`, `status_reason`, `force` |
| `a2a_delegate_to_agent` | Delegate to any registered agent (`pi`, `hermes`, `codex`, `claude`, `agy`, etc.). Passing `from_session` (or `A2A_SESSION_ID`) routes completion `reply` to `to_session` | `agent_id`, `prompt` | `session_name`, `session_id`, `thread_id`, `sandbox`, `permission_mode`, `mode`, `model`, `async`, `cwd`, `from_agent`, `from_session` |
| `acp_delegate_to_agy` | Delegate directly to AGY (`agy acp`) | `prompt` | `session_name`, `session_id`, `mode`, `model`, `async`, `cwd`, `from_agent`, `from_session` |
| `a2a_delegate_to_codex` | Delegate directly to Codex (`codex exec`) | `prompt` | `agent`, `session_name`, `thread_id`, `sandbox`, `async`, `cwd`, `from_agent`, `from_session` |
| `a2a_delegate_to_claude` | Delegate directly to Claude Code (`claude -p`) | `prompt` | `session_name`, `session_id`, `permission_mode`, `async`, `cwd`, `from_agent`, `from_session` |
| `a2a_agent_role` | List, set, or clear agent role labels | `action` | `agent`, `role` |
| `acp_session_control` | Control live ACP sessions (`status` \| `cancel` \| `set_mode` \| `set_model` \| `close`) | `action` | `session`, `mode`, `model`, `cwd` |
| `a2a_send_message` | Post a message to the shared board (`delegate` \| `review` \| `reply` \| `chat` \| `sync`). Optional `to_session` targets a registered interactive window (deriving `to_agent` if omitted, rejecting mismatches). `reply_to` threads an answer into the original message's task; only the original recipient may reply (the operator `user` may reply to any message), and the answer always goes back to the original sender; replies are scored on four items (same task, `DECISION`, concrete `EVIDENCE`, `UNVERIFIED`) and the result is stored as `score`. Messages to finished tasks do not reopen them | `content` | `to_agent`, `to_session`, `from_agent`, `intent`, `task_id`, `reply_to` |
| `a2a_receive_messages` | Read inbox messages for an agent, `user`, or interactive `session_id` (returns session-addressed messages plus agent-wide broadcasts, refreshes heartbeat). Returns at most 20 messages, the newest 20 by default (`order: "oldest"` picks the oldest), sorted oldest first, with `total` and `truncated` | — | `agent_id`, `session_id`, `unread_only`, `mark_read`, `order` |
| `a2a_task_status` | Query task status/history, filter delegated tasks (`mine=true`, `creator`, `assignee`, `state`), or update/cancel state (`state: "canceled"` stops active workers immediately) | — | `task_id`, `state`, `mine`, `creator`, `assignee`, `from_agent`, `limit` |

### Interactive Session Collaboration (#89 · #91)

When multiple interactive terminals (e.g., Claude Code and AGY) work in the same repository:
1. Register each terminal with `a2a_register_session` (or `dok3orchestrator session register -agent claude -name main -cwd .`).
2. Find peers touching the same repo via `a2a_discover_agents({"cwd": "."})` or `a2a_list_sessions({"cwd": ".", "alive_only": true})` (matches exact `cwd` or `git rev-parse --show-toplevel`).
3. Send directly to one terminal with `a2a_send_message({"to_session": "<id>", ...})` or `dok3orchestrator send -to-session <id> "..."`.
4. Receive own session messages plus agent broadcasts via `a2a_receive_messages({"session_id": "<id>"})`, `a2a_wait_message({"session_id": "<id>"})`, or `dok3orchestrator watch -session <id>` (which also sends periodic heartbeats).
5. Pass `from_session` (CLI `-from-session` or `A2A_SESSION_ID`) when delegating so the task records `creator_session` and delivers completion `reply` messages to that session (`to_session`).

---

## 3. Build & Test

```sh
gofmt -l .
go vet ./...
go test -race ./...
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator
```
