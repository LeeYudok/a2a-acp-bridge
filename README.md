**English** | [한국어](README.ko.md) | [中文](README.zh.md) | [日本語](README.ja.md)

# dok3orchestrator

Created by [LeeYudok](https://github.com/LeeYudok). Released under [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) for attribution.

`dok3orchestrator` is a single-binary Go orchestrator and MCP/A2A/ACP bridge. Multiple AI coding agents (`agy`, `codex`, `claude`, `hermes`, `pi`, and any CLI registered in `agents.json`) delegate work to one another and coordinate through a shared board.

- **Built-in executors**: `agy` (persistent ACP session pool), `codex` (`codex exec --json`), `claude` (`claude -p --output-format json`)
- **Dynamic executors (`agents.json`)**: `pi` (`pi -p --mode json --session-id` multi-turn and resume), `hermes` (`hermes acp --accept-hooks`), and generic `command` CLIs
- **Interfaces**: MCP stdio (`dok3orchestrator mcp`), A2A HTTP + Web UI (`serve-a2a`), and CLI (`ask-agent`, `ask-agy`, `ask-codex`, `ask-claude`, `coord`, `pool`, `queue`, `handoff`, `cards`, `credentials`, `audit`)
- **Zero external dependencies**: Built with Go 1.22+ standard library only. Copy one binary to run anywhere, including air-gapped Linux or SSH hosts.

> **Module rename:** The project, Go module, binary, and data folder were renamed from `dok3-orchestrator` to `dok3orchestrator`. On first start, an existing `~/.local/share/dok3-orchestrator` directory moves to `~/.local/share/dok3orchestrator` with no symlink left behind. Update MCP client configs to run `dok3orchestrator mcp`.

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

## 0. Agent Quick-Start Guide

Any AI agent (Codex, Claude Code, AGY, Hermes, Pi) orchestrates other agents via `dok3orchestrator` MCP in four steps.

### Step 1: Discover agents and coordinator (`a2a_discover_agents`)

- Check `agents[]` for `executable: true` and `executor.type` (`acp` | `codex` | `claude` | `pi` | `command`).
- Check `coordinator` / `coordinator_status` at the top of the response (or run `dok3orchestrator coord status`). `coord.json` is the single source of truth for leadership.

### Step 2: Claim or transfer leadership (`a2a_coordinator_lease`)

Only one coordinator holds the `coord.json` lease at a time. Claim the lease when it is vacant (`expected_term: 0`):

```json
{"action": "claim", "agent_id": "codex", "expected_term": 0}
```

- **Operator assignment**: `dok3orchestrator coord assign --by user -to codex -reason "Lead this batch"` (or HTTP `a2a/coord` with `A2A_PRIVILEGED_WRITE_TOKEN`) assigns leadership immediately and records `assigned_by: "user"`.
- **Grant-only handoff**: The active coordinator transfers leadership via `handoff` (`expected_term` CAS). Non-coordinator `claim` or `force` requests are rejected. Re-claiming an active own term only refreshes `active_agents`.
- **Absence revocation (180s) and succession**: The leader sends heartbeats (`renew`/`heartbeat`, recommended every 60s; `hold_lease` renews while delegating). If no heartbeat arrives for `coordinator_absent_after` in `jobs.json` (default `180s`), the lease is revoked as `absent` and announced to all agents and `user`. Succession picks: (1) the designated deputy (`coord deputy`) if registered, available, and `coordinator_capable: true`; (2) the first eligible agent in `coord succession --by user` (or `jobs.json` `coordinator_succession`); or (3) leaves leadership vacant with an operator alert while in-flight jobs continue.
- **Broadcasts and capability checks**: Every delegation prompt appends the active coordinator (`leader`, `term`, lease deadline) and reporting target (`from_agent`). Leadership changes broadcast a `sync` notice to every registered inbox and emit a `coordinator` notify event. Cards with `coordinator_capable: false` are rejected unless `force: true` and `reason` are provided.

### Step 3: Delegate work (`a2a_delegate_to_agent`)

Isolate parallel tasks by giving each worker its own git worktree (`worktree_base` or `cwd`):

```json
{
  "agent_id": "pi",
  "from_agent": "codex",
  "session_name": "feat-auth",
  "sandbox": "workspace-write",
  "cwd": "/path/to/worktree",
  "prompt": "## 목표\n...\n## 근거 자료\n...\n## 범위\n...\n## 금지 구역\n...\n## 검증\n...\n## 보고 형식\n..."
}
```

- Calling again with the same `session_name` resumes the previous `session_id` automatically.
- Pass `"async": true` for long tasks to receive a `task_id` immediately.

### Step 4: Collect results (`a2a_task_status` and `a2a_receive_messages`)

- `a2a_task_status({"task_id": "task-..."})`: Check `completed`, `failed`, or `canceled` state. Cancelled ACP turns record `canceled`, not `completed`.
- `a2a_receive_messages({"agent_id": "codex"})`: Read `reply` messages sent back to your inbox.

### Executor Comparison

| `executor.type` | Examples | Multi-turn & Resume | Read-only Sandbox | Crash Recovery |
| :--- | :--- | :--- | :--- | :--- |
| `acp` | `agy`, `hermes` | Persistent pool + `session/resume` | `mode: "plan"` | Auto-restarts dead worker once |
| `pi` | `pi` | `--session-id` (pre-assigned) | `read-only` (`--tools read,grep,find,ls`) | Auto-resumes once on crash (`recovered: true`) |
| `codex` | `codex` | `exec resume <thread_id>` | `sandbox: "read-only"` | Re-call with same `session_name` |
| `claude` | `claude` | `--resume <session_id>` | `permission_mode: "plan"` | Re-call with same `session_name` |
| `command` | Generic CLI | One-shot | Depends on CLI | Re-call |

---

## 1. Security, Auth & Audit

Set `A2A_AGENT_CREDENTIALS_FILE` to enable strict per-agent authentication across loopback `serve-a2a`, MCP stdio, and CLI. Manage credentials with `dok3orchestrator credentials issue|rotate|revoke|list` (`0600` JSON storing SHA-256 digests only; `admin` is reserved for `agent_id: "user"`).

In strict mode:
- The server binds message senders and scopes inbox, task, delegation, cancel, and checkpoint operations to participants.
- Arbitrary coordinator self-promotion is blocked; leadership changes require operator `assign`, two-step `handoff` → `accept`, or absence succession.
- Storage directories (`0700`) and state/credential/audit files (`0600`) enforce owner-only isolation.
- Sanitized audit entries are written to `audit.jsonl` (excluding tokens and message bodies). Direct agent CLI commands are denied; agents use MCP or loopback HTTP with `A2A_AGENT_TOKEN`.

MCP stdio tools run concurrently. Sending `notifications/cancelled` cancels the matching request ID before it commits, and repeating a request ID in the same MCP session never sends a message twice.

---

## 2. Resident Daemon, Web UI & Job Lifecycle

### Resident Daemon Mode (Recommended)

Run `serve-a2a` as a resident daemon and configure MCP clients in thin-client mode (`A2A_SERVER_URL` + `A2A_SERVER_TOKEN_FILE`) so delegated workers survive caller disconnects:

```sh
# 1. Install and start the resident launchd daemon (macOS, RunAtLoad + KeepAlive)
scripts/launchd-serve-a2a.sh install
scripts/launchd-serve-a2a.sh status

# 2. Register MCP clients to route through the daemon
claude mcp add dok3orchestrator \
  -e A2A_AGENT_ID=claude \
  -e A2A_SERVER_URL=http://127.0.0.1:8765 \
  -e A2A_SERVER_TOKEN_FILE=$HOME/.local/share/dok3orchestrator/serve-a2a.token \
  -- ~/.local/bin/dok3orchestrator mcp
```

- **Thin-client fallback**: When `A2A_SERVER_URL` is set, MCP forwards delegation, status, cancel, and `acp_session_control` to `serve-a2a`. If the daemon is unreachable, MCP attaches `daemon_warning` and falls back to in-process execution.
- **Detached workers (`setsid`)**: Worker subprocesses run in their own Unix process group (`Setsid: true`), isolated from parent terminal signals while explicit cancel stops the entire worker group.
- **Reconnect check**: Run `dok3orchestrator status --mine` (or `a2a_task_status({"mine": true})`) to inspect all tasks you delegated.

### Web Dashboard UI

`serve-a2a` serves built-in HTML dashboards at `/`, `/ui`, `/v1/ui`, `/v2/ui`, `/v3/ui`, and `/v4/ui` without requiring a token for the static HTML. `/monitor/snapshot` and `/a2a` remain protected by `RequireToken`.

### Task-Specific Git Worktrees, Groups & Checkpoints

- **Worktree isolation**: Pass `worktree_base` (CLI `-worktree`) to run a task in a dedicated checkout under `worktrees/` beside the board file. Uncommitted changes stay in the source checkout.
- **Group delegation**: `dok3orchestrator ask-group -agents codex,claude -worktree HEAD "..."` runs 2–16 workers against one commit. Read-only review delegations automatically expand into a parallel review group when `review_quorum >= 2` and peer candidates exist.
- **Checkpoints & cleanup**: `dok3orchestrator checkpoint <task-id>` saves tracked and non-ignored untracked files under `refs/dok3/checkpoints/`. After publishing to `main`, run `dok3orchestrator cleanup-worktree --merged` to remove clean merged checkouts.

### Queue Scheduler, Two-Way Work & Preemptive Handoff

- **Auto-dispatch queue scheduler**: Manage approved pending tasks with `dok3orchestrator queue` so idle executable agents pick up ready tasks within `pool.json` limits without duplicate assignment.
- **Two-way work assignment**: Idle workers can pull work (`work` / `request_work`), and the coordinator can run `rollcall` checks to verify active work, remaining quota, and idle status before assigning tasks.
- **Preemptive handoff**: `dok3orchestrator handoff` (and `a2a_handoff`) transfers in-flight work—and leadership if the caller is the active coordinator—to a healthy candidate before hitting `handoff_thresholds`.

### Managed Jobs & `jobs.json` Configuration

Every delegation runs through the same job loop and stores `task.job` on the board. Defaults live in `~/.local/share/dok3orchestrator/jobs.json` (override with `A2A_JOBS_FILE`).

| `jobs.json` key | Default | Purpose |
| :--- | :--- | :--- |
| `default_fallback` | `[]` | Ordered fallback agent IDs used when attempts exhaust, sessions drop, or quotas trigger |
| `max_attempts` | `3` | Turn limit (`1–10`) shared across `verify` retries and restart resumes |
| `judge` | `"auto"` | Read-only completion verification (`auto` \| `off`) for write jobs without `verify` |
| `require_evidence` | `true` | Re-prompts the session if final reply lacks `EVIDENCE:` and `UNVERIFIED:` lines |
| `prompt_contract` | `"enforce"` | Enforces `dok3orchestrator prompt-template task\|review\|investigate` frames (`enforce` \| `warn` \| `off`) |
| `message_contract` | `"warn"` | Checks board messages for required labels, `thread`, `DECISION:`, `EVIDENCE:`, and `UNVERIFIED:` |
| `review_quorum` | `2` | Minimum distinct workers for automatic review groups and parallel `judge` checks |
| `review_agents` | `default_fallback` | Candidate reviewer order for automatic review groups |
| `parallel_split` | `"warn"` | Warns or rejects single delegations containing multiple independent items |
| `stall_timeout` | `"10m"` | Turn progress timeout for ACP/Codex/Pi and total turn cap for Claude |
| `close_session_on_done` | `true` | Releases idle ACP workers when a job reaches `done` |
| `session_idle_ttl` | `"30m"` | Evicts idle ACP workers after the configured duration (`"0"` disables) |
| `handoff_thresholds` | `20%` ctx / `85%` acct | Preemptive handoff thresholds before hitting context or account quota limits |
| `work_assignment` | `auto_request_work: false` | Settings (`idle_threshold`, `response_timeout`) for worker pull requests and rollcall |
| `notify` | disabled | Sends status notifications (`completed`, `failed`, `input-required`, `suspended`, `coordinator`) via `notify_queue`, `discord`, `telegram`, `kakao`, `webhook`, or `command` |

### Recovery & `serve-a2a`

`serve-a2a` runs job recovery at startup and every `-recover-interval` (default `30s`):
- Reconnects `working` jobs whose runner exited or heartbeat went stale when `resume=session`.
- Reruns `verify` if the job stopped during verification.
- Moves unrecoverable jobs (no session, `resume=manual`, or exhausted attempts) to `input-required` with `job.last_error`.
- Pauses quota-limited jobs (`429` / rate limit / `hit your 5-hour limit`) for 30 minutes without consuming an attempt, and hands off to non-cooled-down fallbacks.

---

## 3. Architecture & Protocols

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

---

## 4. MCP Tools & Interactive Sessions

| Tool | Purpose | Required |
| :--- | :--- | :--- |
| `a2a_discover_agents` | List coordinator status, agent cards, named sessions, alive interactive sessions (5m heartbeat), and recent tasks | — |
| `a2a_register_session` | Register or refresh an interactive terminal session (`cwd`, `repo_root`, `last_seen_at`) | `agent_id` |
| `a2a_list_sessions` | List interactive sessions filtered by `cwd` (or git toplevel), `agent_id`, and `alive_only` | — |
| `a2a_close_session` | Mark an interactive session closed | `session_id` |
| `a2a_wait_message` | Long-poll for messages addressed to `session_id` plus agent broadcasts | — |
| `a2a_pool` | Inspect or set per-family concurrency bounds (`status` \| `set`) | `action` |
| `a2a_coordinator_lease` | Manage coordinator lease and succession (`status` \| `assign` \| `claim` \| `renew` \| `heartbeat` \| `handoff` \| `set_deputy` \| `set_succession` \| `check_absence`) | `action` |
| `a2a_delegate_to_agent` | Delegate to any registered agent (`pi`, `hermes`, `codex`, `claude`, `agy`, etc.) | `agent_id`, `prompt` |
| `acp_delegate_to_agy` | Delegate directly to AGY (`agy acp`) | `prompt` |
| `a2a_delegate_to_codex` | Delegate directly to Codex (`codex exec`) | `prompt` |
| `a2a_delegate_to_claude` | Delegate directly to Claude Code (`claude -p`) | `prompt` |
| `a2a_agent_role` | List, set, or clear agent role labels | `action` |
| `acp_session_control` | Control live ACP sessions (`status` \| `cancel` \| `set_mode` \| `set_model` \| `close`) | `action` |
| `a2a_send_message` | Post a message (`delegate` \| `review` \| `reply` \| `chat` \| `sync`), optionally targeting `to_session` or threading via `reply_to` | `content` |
| `a2a_receive_messages` | Read inbox messages for an agent, `user`, or `session_id` (max 20, refreshes heartbeat) | — |
| `a2a_task_status` | Query task status/history, filter delegated tasks (`mine=true`), or cancel active workers (`state: "canceled"`) | — |

### Interactive Session Collaboration

When multiple interactive terminals (such as Claude Code and AGY) work in the same repository:
1. Register each terminal with `a2a_register_session` (or `dok3orchestrator session register -agent claude -name main -cwd .`).
2. Find peers touching the same repo via `a2a_discover_agents({"cwd": "."})` or `a2a_list_sessions({"cwd": ".", "alive_only": true})`.
3. Message a specific terminal with `a2a_send_message({"to_session": "<id>", ...})` or `dok3orchestrator send -to-session <id> "..."`.
4. Receive session messages via `a2a_receive_messages({"session_id": "<id>"})`, `a2a_wait_message({"session_id": "<id>"})`, or `dok3orchestrator watch -session <id>`.
5. Pass `from_session` (CLI `-from-session` or `A2A_SESSION_ID`) when delegating so completion `reply` messages route back to that session.

---

## 5. Build & Test

```sh
gofmt -l .
go vet ./...
go test -race ./...
scripts/check-agents-yaml.sh
```
