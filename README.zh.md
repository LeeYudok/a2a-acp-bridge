[English](README.md) | [한국어](README.ko.md) | **中文** | [日本語](README.ja.md)

# dok3orchestrator

由 [LeeYudok](https://github.com/LeeYudok) 开发，采用 [Apache License 2.0](LICENSE) 发布。原作者署名见 [NOTICE](NOTICE)。

`dok3orchestrator` 是一个**单二进制 Go 编排器与 MCP/A2A/ACP 桥接器**，让多种 AI 编程智能体（`agy`、`codex`、`claude`、`hermes`、`pi` 以及在 `agents.json` 中注册的动态 CLI）能够互相委派任务并通过共享看板协作。

- **内置执行器**：`agy`（ACP 常驻会话池）、`codex`（`codex exec --json`）、`claude`（`claude -p --output-format json`）
- **动态执行器（`agents.json`）**：`pi`（`pi -p --mode json --session-id` 多轮对话与会话恢复）、`hermes`（`hermes acp --accept-hooks` ACP 常驻会话）、通用 `command` CLI
- **接口**：MCP stdio 服务器（`dok3orchestrator mcp`）、A2A HTTP 服务器（`serve-a2a`）、CLI（`ask-agent`、`ask-agy`、`ask-codex`、`ask-claude`、`coord`、`pool`、`cards`、`credentials`、`audit`）

### 按代理身份验证、权限控制与审计日志

设置 `A2A_AGENT_CREDENTIALS_FILE` 可在回环地址上的 `serve-a2a`、MCP stdio 与 CLI 启用严格认证。可通过 `dok3orchestrator credentials issue|rotate|revoke|list` 签发、轮换或吊销单个代理与会话凭据，权限为 `0600` 的 JSON 文件仅保存 SHA-256 摘要（`admin` 仅限 `agent_id: "user"`）。

严格模式下，服务器绑定消息发件人，将收件箱、任务、委派、取消和检查点操作限定在参与范围内；指挥权仅允许用户直接指定（`assign`）、两阶段交接（`handoff`→`accept`）、副指挥指定（`set_deputy`）以及缺席继任（`succeed`），禁止任意自升；存储目录与文件按所有者独占（`0700`/`0600`）隔离，并在 `audit.jsonl` 中记录注册、吊销、权限拒绝与指挥权变更（不含凭据和消息正文）。普通代理禁止直接执行本地 CLI 命令。

MCP stdio 并发执行工具，因此可以在委派期间发送消息。`notifications/cancelled` 会取消指定 ID 的请求。服务器在提交消息或角色更改前检查请求是否已取消。已提交的更改仍然有效。同一个 MCP 会话内重复发送请求 ID，消息也只记录一次。
- **零外部依赖**：仅使用 Go 1.22+ 标准库（无需 Node.js、Python 或第三方 Go 包）。只需复制单个二进制文件即可在离线 Linux 或 SSH 环境中直接运行。

```sh
# 1. 构建并安装
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator

# 2. 在 AGY、Codex、Claude Code 中注册 MCP 服务器
agy mcp add --env A2A_AGENT_ID=agy dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
codex mcp add --env A2A_AGENT_ID=codex dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
claude mcp add dok3orchestrator -e A2A_AGENT_ID=claude -- ~/.local/bin/dok3orchestrator mcp

# 3. 通过 ask-agent 向 Pi 委派多轮开发任务
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "为认证中间件添加单元测试"
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "运行新增测试并确认通过"

# 4. 使用命名会话（-s）向 AGY 或 Claude Code 委派任务
dok3orchestrator ask-agy -s backend -mode auto "检查中间件的错误处理结构"
dok3orchestrator ask-claude -s review "检查最近提交是否遗漏错误包装"
```

---

## 0. 智能体快速上手指南

任何 AI 智能体（Codex、Claude Code、AGY、Hermes 等）都可以通过 `dok3orchestrator` MCP 按以下 **4 步循环** 编排其他智能体：

### 第 1 步：发现可用智能体与租约（`a2a_discover_agents`）
```json
{}
```
- 在 `agents[]` 中查看 `executable: true` 的智能体及 `executor.type`（`acp` | `codex` | `claude` | `pi` | `command`）。
- 查看 `coordinator_lease`，确认当前是否已有协调者持有租约。

### 第 2 步：抢占协调者租约（`a2a_coordinator_lease`）
先获取唯一的协调者租约，防止多个智能体互相覆盖工作（`vacant` 时传 `expected_term: 0`）。
```json
{"action": "claim", "agent_id": "codex", "expected_term": 0}
```

### 第 3 步：委派任务（`a2a_delegate_to_agent`）
使用统一工具 `a2a_delegate_to_agent` 向任意已注册智能体委派任务。并行任务请务必为每个工作目录分配独立的 `cwd`（git worktree）。

- **向 Pi 委派开发任务（允许写入 + `session_name` 多轮对话）**：
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "feat-auth",
    "sandbox": "workspace-write",
    "cwd": "/path/to/worktree",
    "prompt": "实现范围、目标文件以及需要通过的测试命令..."
  }
  ```
- **向 Pi 委派只读代码审查（默认为 `read-only`）**：
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "review-auth",
    "sandbox": "read-only",
    "cwd": "/path/to/worktree",
    "prompt": "检查变更文件中的边界条件遗漏与测试覆盖率"
  }
  ```
- **多轮续接与异步执行**：
  - 使用相同的 `session_name` 再次调用时，会自动沿用之前的 `session_id`。
  - 耗时较长的任务可传 `"async": true` 立即获取 `task_id`，随后在第 4 步回收结果。

### 第 4 步：回收结果（`a2a_task_status` 与 `a2a_receive_messages`）
- `a2a_task_status({"task_id": "task-..."})`：检查 `completed` / `failed` 状态。
- `a2a_receive_messages({"agent_id": "codex"})`：读取发回自己收件箱的 `reply` 消息。

### 执行器能力对比

| `executor.type` | 示例 | 多轮对话与恢复 | 只读沙箱 | 异常退出恢复 |
| :--- | :--- | :--- | :--- | :--- |
| `acp` | `agy`, `hermes` | 常驻池 + `session/resume` | `mode: "plan"` | 自动重启崩溃的 worker 一次 |
| `pi` | `pi` | `--session-id`（预分配） | `read-only`（`--tools read,grep,find,ls`） | 崩溃时使用同一 `session_id` 自动恢复一次（`recovered: true`） |
| `codex` | `codex` | `exec resume <thread_id>` | `sandbox: "read-only"` | 使用同一 `session_name` 重新调用 |
| `claude` | `claude` | `--resume <session_id>` | `permission_mode: "plan"` | 使用同一 `session_name` 重新调用 |
| `command` | 通用 CLI | 单次执行 | 取决于命令本身 | 重新调用 |

### `agents.json` 动态注册示例（`~/.local/share/dok3orchestrator/agents.json`）
```json
[
  {
    "id": "pi",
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

`jobs.json` 中的 `stall_timeout` 默认为 `10m`。ACP、Codex 和 Pi 每收到一条进度事件便重置计时器。Claude 使用整个轮次的时限。轮次超时按运行错误处理，并按现有策略重试或移交。

| `jobs.json` 设置项 | 默认值 | 对 ACP 任务的作用 |
|---|---|---|
| `close_session_on_done` | `true` | 任务进入 `done` 后，终止没有其他请求使用的工作进程。命名会话和 `resume=session` 会话可重新加载。任务记录保留会话 ID。 |
| `session_idle_ttl` | `"30m"` | 空闲达到指定时长时终止工作进程。`"0"` 禁用空闲清理。有正在执行或排队请求的进程会继续保留。 |
| `message_contract` | `"warn"` | 看板消息契约（#102）。`delegate` 需要目标、依据材料、要问的事、约束和回复格式，`review`/`reply` 需要具体的 `EVIDENCE:` 和 `UNVERIFIED:`，还要接在提问方的线程上（`thread`），被要求决定时需要 `DECISION:`（`decision`）。`warn` 记录 `contract_missing` 并返回 `warnings`，`enforce` 拒绝，`off` 不检查也不评分。`chat`/`sync` 不检查。 |
| `require_evidence` | `true` | 智能体任务（一次性 command 执行器除外）的最终回复没有 `EVIDENCE:` 时，在同一会话中再次要求依据和 `UNVERIFIED:`（#95）。尝试次数用完则为 `input-required`。`verify` 通过时把该命令记为依据行。 |
| `review_quorum` | `2` | 审查自动分组委派、`a2a_delegate_group` 默认 quorum 及并行 `judge` 的最小工作节点数（#97）。结论分歧时附带各方 `EVIDENCE:` 上报委派者。 |
| `review_agents` | `default_fallback` | 审查自动分组候选顺序（#97），留空时回退到 `default_fallback`。 |
| `parallel_split` | `"warn"` | 单次委派包含多个独立事项时的防护（#97）。`warn` 返回 `a2a_delegate_group` 建议与空闲槽位，`enforce` 拒绝，`off` 跳过。 |
| `notify` | 禁用 | 通过已注册的后端（当前为 `notify_queue`）发送任务状态通知（`completed`、`failed`、`input-required`、`suspended`）。失败后重试一次，仅记录日志，不阻塞任务状态转换。关闭时最多等待 5 秒让进行中的通知完成，超时后取消剩余发送。 |

`jobs.json` 通知配置示例（`notify_queue` 通过 `ssh pig` 以 base64 编码写入 `doksamlabs.public.notify_queue`，按 `git-common-dir` 解析的项目名为有效的 1–32 位小写 slug（`[a-z0-9_-]{1,32}`）时路由到 `discord:<project>`，无效时回退到 `discord`；编排器不保存 Webhook URL 或数据库凭据）：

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

| 任务阶段 | 行为 |
|---|---|
| `running` | 代理默认用 `DOK3_DONE` 标记完成。没有 `verify` 命令的写入任务可由 `judge=auto` 判定。缺少完成标记、收到 CONTINUE 判定或遇到可重试的错误时，可以继续下一轮。 |
| `verifying` | 运行 `verify` 命令。如果检查失败且还有尝试次数，就重试。 |
| `settling` | 用完尝试次数后，符合条件的任务会记录进度，再交给 `fallback` 代理或记录 `input-required` 等结果。 |
| `suspended` | 达到运行时间或用量上限时暂停，满足条件后可恢复。 |
| `reconnecting` | 运行进程退出或需要重试一轮时，重新连接记录中的会话。 |
| `interrupted` | 等待用户输入，原因记录在 `job.last_error` 中。 |
| `done` | 在看板中保留完成、失败或取消的结果，并按配置清理 ACP 工作进程。发布后可用 `cleanup-worktree --merged` 清理没有改动的工作区。 |

`dok3orchestrator cleanup-worktree --merged` 检查已结束任务的工作区。若 HEAD 与任务基准提交不同、已进入刚抓取的 `origin/main`，且工作区没有未提交的更改或未跟踪文件，则将其删除。输出会说明跳过的原因。

可写任务用尽尝试次数后，会在同一会话中执行最多两次记录轮次，每次最多 90 秒。移交信息或最终响应会列出已保存的 `.dok3-settlement-<task-id>-<agent-id>.md` 文件。运行 `cleanup-worktree` 前，将要保留的未跟踪记录移出工作目录。`resume=session` 会恢复中断的记录步骤并使用已有记录。判定为 `DONE` 时，须在 `EVIDENCE:` 行列出亲自核对的命令输出、文件内容或日志。缺少依据时按 `CONTINUE` 处理。

## 1. MCP 工具列表（11 个工具）

| 工具名称 | 用途 | 必填参数 | 可选参数 |
| :--- | :--- | :--- | :--- |
| `a2a_discover_agents` | 查看智能体卡片（`executable`、`executor`）、命名会话、最近任务与警告 | — | — |
| `a2a_pool` | 查询或设置按系列划分的并发上下限（`status` \| `set`） | `action` | `family`, `min`, `max`, `max_total` |
| `a2a_coordinator_lease` | 管理协调者租约（`status` \| `claim` \| `renew` \| `handoff`） | `action` | `agent_id`, `expected_term`, `ttl_seconds`, `force`, `reason`, `to_agent`, `active_agents` |
| `a2a_delegate_to_agent` | 通过 `executor` 向任意已注册智能体（`pi`、`hermes`、`codex`、`claude`、`agy` 等）委派任务 | `agent_id`, `prompt` | `session_name`, `session_id`, `thread_id`, `sandbox`, `permission_mode`, `mode`, `model`, `async`, `cwd`, `from_agent` |
| `acp_delegate_to_agy` | 直接向 AGY（`agy acp`）委派任务 | `prompt` | `session_name`, `session_id`, `mode`, `model`, `async`, `cwd`, `from_agent` |
| `a2a_delegate_to_codex` | 直接向 Codex（`codex exec`）委派任务 | `prompt` | `session_name`, `thread_id`, `sandbox`, `async`, `cwd`, `from_agent` |
| `a2a_delegate_to_claude` | 直接向 Claude Code（`claude -p`）委派任务 | `prompt` | `session_name`, `session_id`, `permission_mode`, `async`, `cwd`, `from_agent` |
| `acp_session_control` | 控制运行中的 ACP 会话（`status` \| `cancel` \| `set_mode` \| `set_model` \| `close`） | `action` | `session`, `mode`, `model`, `cwd` |
| `a2a_send_message` | 向共享看板发送消息（`delegate` \| `review` \| `reply` \| `chat` \| `sync`）。`reply_to` 把回复接到原消息的任务（只有原接收者可以回复，运维者 `user` 例外，收件人固定为原发送者），回复按4项评分并存为 `score` | `content` | `to_agent`, `from_agent`, `intent`, `task_id`, `reply_to` |
| `a2a_receive_messages` | 读取智能体或 `user` 收件箱中的消息 | `agent_id` | `unread_only`, `mark_read` |
| `a2a_task_status` | 查询任务状态/历史或更新状态 | — | `task_id`, `state` |

---

## 2. 构建与测试

```sh
gofmt -l .
go vet ./...
go test -race ./...
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator
```
