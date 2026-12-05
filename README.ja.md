[English](README.md) | [한국어](README.ko.md) | [中文](README.zh.md) | **日本語**

# dok3orchestrator

開発者は [LeeYudok](https://github.com/LeeYudok) です。[Apache License 2.0](LICENSE) で配布しています。著作者の表記は [NOTICE](NOTICE) を参照してください。

`dok3orchestrator` は、複数の AI コーディングエージェント（`agy`、`codex`、`claude`、`hermes`、`pi`、および `agents.json` に登録した動的 CLI）が互いにタスクを委任し、共有ボードを通じて連携するための **単一バイナリ Go オーケストレーター＆MCP/A2A/ACP ブリッジ** です。

- **組み込みエグゼキューター**: `agy`（ACP 常駐セッションプール）、`codex`（`codex exec --json`）、`claude`（`claude -p --output-format json`）
- **動的エグゼキューター（`agents.json`）**: `pi`（`pi -p --mode json --session-id` マルチターン・セッション再開）、`hermes`（`hermes acp --accept-hooks` ACP 常駐セッション）、汎用 `command` CLI
- **インターフェース**: MCP stdio サーバー（`dok3orchestrator mcp`）、A2A HTTP サーバー（`serve-a2a`）、CLI（`ask-agent`、`ask-agy`、`ask-codex`、`ask-claude`、`coord`、`pool`、`cards`、`credentials`、`audit`）

### エージェントごとの認証・権限確認と監査ログ

`A2A_AGENT_CREDENTIALS_FILE` を指定すると、ループバック上の `serve-a2a`、MCP stdio、CLI で厳格な認証が有効になります。`dok3orchestrator credentials issue|rotate|revoke|list` でエージェント・セッションごとの資格情報を発行・ローテーション・失効でき、`0600` JSON ファイルには SHA-256 ダイジェストのみを保存します（`admin` は `agent_id: "user"` 専用）。

厳格モードでは送信者を認証主体に固定し、自身の受信箱や参加タスクの閲覧・委任・キャンセル・チェックポイントのみを許可します。指揮権はユーザー直接指定（`assign`）、2段階引き継ぎ（`handoff`→`accept`）、副指揮者指定（`set_deputy`）、不在時承継（`succeed`）に限定され、任意の昇格を拒否します。ストレージ（`0700`/`0600`）は所有者専用に隔離し、登録・失効・権限拒否・指揮権変更を `audit.jsonl`（資格情報・本文は除外）に記録します。一般エージェントの直接 CLI 実行は拒否されます。

MCP stdio はツールを並行して実行するため、委任中もメッセージを送信できます。`notifications/cancelled` は指定した ID の要求を取り消します。サーバーは、メッセージやロールの変更を確定する直前に取り消しを確認します。確定済みの変更は有効です。同じ MCP セッション内で要求 ID を再送しても、メッセージは一度だけ記録されます。
- **外部依存ゼロ**: Go 1.22+ 標準ライブラリのみでビルド可能（Node.js / Python / 外部 Go パッケージ不要）。単一バイナリをコピーするだけで閉域網 Linux や SSH 先でも即座に動作します。

```sh
# 1. ビルドとインストール
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator

# 2. AGY、Codex、Claude Code に MCP サーバーを登録
agy mcp add --env A2A_AGENT_ID=agy dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
codex mcp add --env A2A_AGENT_ID=codex dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
claude mcp add dok3orchestrator -e A2A_AGENT_ID=claude -- ~/.local/bin/dok3orchestrator mcp

# 3. ask-agent で Pi にマルチターン開発を委任
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "認証ミドルウェアの単体テストを追加して"
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "追加したテストを実行してパスすることを確認して"

# 4. 名前付きセッション (-s) で AGY や Claude Code に委任
dok3orchestrator ask-agy -s backend -mode auto "ミドルウェアのエラー処理構造を確認して"
dok3orchestrator ask-claude -s review "直近コミットでエラーラップ漏れがないか確認して"
```

---

## 0. エージェント向けクイックスタートガイド

どの AI エージェント（Codex、Claude Code、AGY、Hermes など）でも、`dok3orchestrator` MCP を使って以下の **4 ステップループ** で他のエージェントを指揮できます。

### ステップ 1: 利用可能なエージェントとリースの確認（`a2a_discover_agents`）
```json
{}
```
- `agents[]` から `executable: true` のエージェントと `executor.type`（`acp` | `codex` | `claude` | `pi` | `command`）を確認します。
- `coordinator_lease` で現在の指揮者リースの有無を確認します。

### ステップ 2: 指揮者リースの取得（`a2a_coordinator_lease`）
複数エージェントが同時に作業を上書きしないよう、まず単一の指揮者リースを取得します（`vacant` の場合は `expected_term: 0`）。
```json
{"action": "claim", "agent_id": "codex", "expected_term": 0}
```

### ステップ 3: タスクの委任（`a2a_delegate_to_agent`）
共通ツール `a2a_delegate_to_agent` で任意の登録済みエージェントに委任します。並列作業では必ずエージェントごとに `cwd`（git worktree）を分離してください。

- **Pi に開発を委任（書き込み許可 + `session_name` マルチターン）**:
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "feat-auth",
    "sandbox": "workspace-write",
    "cwd": "/path/to/worktree",
    "prompt": "実装範囲、対象ファイル、パスすべきテストコマンド..."
  }
  ```
- **Pi に読み取り専用コードレビューを委任（デフォルトは `read-only`）**:
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "review-auth",
    "sandbox": "read-only",
    "cwd": "/path/to/worktree",
    "prompt": "変更ファイルの例外処理漏れとテストカバレッジを確認して"
  }
  ```
- **マルチターン継続と非同期実行**:
  - 同じ `session_name` で再度呼び出すと、前回の `session_id` を自動的に引き継ぎます。
  - 長時間タスクは `"async": true` を指定して即座に `task_id` を受け取り、ステップ 4 で結果を回収します。

### ステップ 4: 結果の回収（`a2a_task_status`・`a2a_receive_messages`）
- `a2a_task_status({"task_id": "task-..."})`: `completed` / `failed` 状態を確認します。
- `a2a_receive_messages({"agent_id": "codex"})`: 自分の受信箱に届いた `reply` メッセージを読み取ります。

### エグゼキューター別機能比較

| `executor.type` | 対象例 | マルチターン・再開 | 読み取り専用サンドボックス | 異常終了時の復旧 |
| :--- | :--- | :--- | :--- | :--- |
| `acp` | `agy`, `hermes` | 常駐プール + `session/resume` | `mode: "plan"` | 停止ワーカーを自動で 1 回再起動 |
| `pi` | `pi` | `--session-id`（事前割り当て） | `read-only`（`--tools read,grep,find,ls`） | クラッシュ時に同一 `session_id` で 1 回自動再開（`recovered: true`） |
| `codex` | `codex` | `exec resume <thread_id>` | `sandbox: "read-only"` | 同じ `session_name` で再呼び出し |
| `claude` | `claude` | `--resume <session_id>` | `permission_mode: "plan"` | 同じ `session_name` で再呼び出し |
| `command` | 汎用 CLI | ワンショット | コマンド自体に依存 | 再呼び出し |

### `agents.json` 動的登録例（`~/.local/share/dok3orchestrator/agents.json`）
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

`jobs.json` の `stall_timeout` の既定値は `10m` です。ACP・Codex・Pi は進捗イベントごとにタイマーをリセットします。Claude にはターン全体の上限を適用します。時間切れになったターンは実行エラーとして処理し、既存のポリシーに従って再試行または引き継ぎを行います。

| `jobs.json` のキー | 既定値 | ACP ジョブでの動作 |
|---|---|---|
| `close_session_on_done` | `true` | ジョブが `done` に達し、他のリクエストが使っていないワーカーを終了します。名前付きセッションと `resume=session` のセッションは再読み込みできるように保持し、ジョブの記録にはセッション ID を残します。 |
| `session_idle_ttl` | `"30m"` | 指定時間アイドル状態が続いたワーカーを終了します。`"0"` で無効になります。実行中や待機中の ACP リクエストがあるワーカーは保持します。 |
| `message_contract` | `"warn"` | ボードメッセージ契約（#102）。`delegate` は目標・根拠資料・質問・制約・回答形式、`review`・`reply` は具体的な `EVIDENCE:` と `UNVERIFIED:` に加え、質問者のスレッドへの接続（`thread`）と、決定を求められた場合の `DECISION:`（`decision`）が必要です。`warn` は `contract_missing` を記録し `warnings` で知らせ、`enforce` は拒否し、`off` は検査・採点をしません。`chat`・`sync` は検査しません。 |
| `require_evidence` | `true` | エージェントのジョブ（単発 command 実行器を除く）の最終回答に `EVIDENCE:` がなければ、同じセッションで根拠と `UNVERIFIED:` を再要求します（#95）。試行を使い切ると `input-required` です。`verify` が通れば、そのコマンドを根拠行として残します。 |
| `review_quorum` | `2` | レビュー自動グループ委任・`a2a_delegate_group` 既定 quorum・並列 `judge` の最小人数（#97）。意見が割れた場合は各 `EVIDENCE:` を添えて委任者へエスカレーションします。 |
| `review_agents` | `default_fallback` | レビュー自動グループの候補順序（#97）。未設定時は `default_fallback` を使用します。 |
| `parallel_split` | `"warn"` | 独立項目が複数ある単一委任へのガード（#97）。`warn` は `a2a_delegate_group` 推奨と空きスロットを警告し、`enforce` は拒否し、`off` は無効化します。 |
| `notify` | 無効 | ジョブの状態変化（`completed`・`failed`・`input-required`・`suspended`）を登録済みバックエンド（現在は `notify_queue`）で通知します。失敗時は 1 回だけ再試行し、ログのみに記録して状態遷移を妨げません。終了時は進行中の通知を最大 5 秒待機し、残りの送信をキャンセルします。 |

`jobs.json` の通知設定例（`notify_queue` は `ssh pig` 経由で `doksamlabs.public.notify_queue` へ base64 で insert し、`git-common-dir` 基準のプロジェクト名が有効な 1–32 文字の小文字スラッグ（`[a-z0-9_-]{1,32}`）の場合は `discord:<project>` へ、無効な場合は `discord` へフォールバックして送ります。Webhook URL や DB 資格情報は保存しません）:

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

| ジョブの段階 | 動作 |
|---|---|
| `running` | エージェントは既定で `DOK3_DONE` を使って完了を示します。`verify` がない書き込みジョブは `judge=auto` で判定できます。完了の印がない場合や、判定が CONTINUE の場合、再試行できるエラーの場合は次のターンに進みます。 |
| `verifying` | `verify` コマンドを実行します。失敗し、試行回数が残っていれば再試行します。 |
| `settling` | 試行回数を使い切ったジョブは、条件に応じて進捗を記録し、`fallback` に引き継ぐか `input-required` などの結果を記録します。 |
| `suspended` | 実行時間や使用量の上限で保留します。条件を満たせば再開します。 |
| `reconnecting` | 実行プロセスが停止した場合やターンを再試行する場合に、記録されたセッションに再接続します。 |
| `interrupted` | ユーザーの入力を待ちます。理由は `job.last_error` に記録します。 |
| `done` | 完了・失敗・キャンセルの結果をボードに残し、設定に従って ACP ワーカーを終了します。公開後は `cleanup-worktree --merged` で変更のない作業ツリーを削除できます。 |

`dok3orchestrator cleanup-worktree --merged` は終了したタスクの作業ツリーを確認します。HEAD が基準コミットと異なり、取得し直した `origin/main` に含まれ、未コミットの変更や未追跡ファイルがなければ削除します。スキップした場合は理由を出力します。

書き込み可能なジョブが試行回数の上限に達すると、同じセッションで最大 2 回の記録用ターンを実行します。各ターンの上限は 90 秒です。保存された `.dok3-settlement-<task-id>-<agent-id>.md` は引き継ぎまたは最終応答に記載します。未追跡の記録ファイルは `cleanup-worktree` の前に作業ディレクトリの外へ保存します。`resume=session` では中断した記録処理を再開し、保存済みの記録を使用します。判定の `DONE` には、確認したコマンド出力・ファイル内容・ログを `EVIDENCE:` 行で示す必要があります。根拠がなければ `CONTINUE` として扱います。

## 1. MCP ツール一覧（11 ツール）

| ツール名 | 用途 | 必須引数 | 任意引数 |
| :--- | :--- | :--- | :--- |
| `a2a_discover_agents` | エージェントカード（`executable`、`executor`）、名前付きセッション、直近タスク、警告を確認 | — | — |
| `a2a_pool` | 系列別の同時実行上限・下限の照会および設定（`status` \| `set`） | `action` | `family`, `min`, `max`, `max_total` |
| `a2a_coordinator_lease` | 指揮者リースの管理（`status` \| `claim` \| `renew` \| `handoff`） | `action` | `agent_id`, `expected_term`, `ttl_seconds`, `force`, `reason`, `to_agent`, `active_agents` |
| `a2a_delegate_to_agent` | 登録済みエージェント（`pi`、`hermes`、`codex`、`claude`、`agy` など）へ `executor` 経由で委任 | `agent_id`, `prompt` | `session_name`, `session_id`, `thread_id`, `sandbox`, `permission_mode`, `mode`, `model`, `async`, `cwd`, `from_agent` |
| `acp_delegate_to_agy` | AGY（`agy acp`）へ直接委任 | `prompt` | `session_name`, `session_id`, `mode`, `model`, `async`, `cwd`, `from_agent` |
| `a2a_delegate_to_codex` | Codex（`codex exec`）へ直接委任 | `prompt` | `session_name`, `thread_id`, `sandbox`, `async`, `cwd`, `from_agent` |
| `a2a_delegate_to_claude` | Claude Code（`claude -p`）へ直接委任 | `prompt` | `session_name`, `session_id`, `permission_mode`, `async`, `cwd`, `from_agent` |
| `acp_session_control` | 稼働中の ACP セッション制御（`status` \| `cancel` \| `set_mode` \| `set_model` \| `close`） | `action` | `session`, `mode`, `model`, `cwd` |
| `a2a_send_message` | 共有ボードへメッセージ送信（`delegate` \| `review` \| `reply` \| `chat` \| `sync`）。`reply_to` で元メッセージのタスクに回答をつなぎ（回答できるのは元の受信者のみ、運用者 `user` は例外。宛先は元の送信者に固定）、回答は4項目で採点して `score` に残します | `content` | `to_agent`, `from_agent`, `intent`, `task_id`, `reply_to` |
| `a2a_receive_messages` | エージェントまたは `user` 宛てのメッセージを受信 | `agent_id` | `unread_only`, `mark_read` |
| `a2a_task_status` | タスク状態・履歴の照会または状態更新 | — | `task_id`, `state` |

---

## 2. ビルドとテスト

```sh
gofmt -l .
go vet ./...
go test -race ./...
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator
```
