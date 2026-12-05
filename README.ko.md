[English](README.md) | **한국어** | [中文](README.zh.md) | [日本語](README.ja.md)

# dok3orchestrator

제작자는 [LeeYudok](https://github.com/LeeYudok)입니다. [Apache License 2.0](LICENSE)으로 배포합니다. 원작자 고지는 [NOTICE](NOTICE)에 있습니다.

`dok3orchestrator`는 여러 코딩 에이전트(`agy`, `codex`, `claude`, `hermes`, `pi` 및 `agents.json`에 등록한 동적 CLI)가 서로에게 작업을 맡기고 결과를 주고받게 하는 **중계 브리지(Go 단일 바이너리)** 다.

- **내장 실행기**: `agy`(ACP 상주 세션 풀), `codex`(`codex exec --json`), `claude`(`claude -p --output-format json`)
- **동적 실행기 (`agents.json`)**: `pi`(`pi -p --mode json --session-id` 멀티턴·세션 재개), `hermes`(`hermes acp --accept-hooks` ACP 상주 세션), 일반 `command` CLI
- **인터페이스**: MCP 서버(`dok3orchestrator mcp`), A2A HTTP 서버(`serve-a2a`), CLI(`ask-agent`, `ask-agy`, `ask-codex`, `ask-claude`, `coord`, `pool`, `cards`, `credentials`, `audit`)

### 에이전트별 인증·권한 검사 및 감사 기록

`A2A_AGENT_CREDENTIALS_FILE`을 지정하면 루프백 `serve-a2a`, MCP stdio, CLI에 에이전트별 엄격 인증을 켠다. `dok3orchestrator credentials issue|rotate|revoke|list`로 개별 에이전트·세션 자격증명을 발급·교체·폐기할 수 있으며, `0600` JSON 파일에는 SHA-256 해시만 저장한다(`admin` 역할은 `agent_id: "user"` 전용).

엄격 모드에서는 서버가 인증 주체로 발신자를 고정하고 자기 수신함·참여 작업·위임·취소·체크포인트만 허용한다. 지휘권은 사용자 직접 지정(`assign`), 2단계 인계(`handoff`→`accept`), 부지휘자 지정(`set_deputy`), #105 부재 승계(`succeed`)로만 바뀌며 임의 승격은 거절한다. 저장소 디렉터리(`0700`)와 보드·리스·감사 파일(`0600`)은 소유자 전용으로 격리하고, `audit.jsonl`에 등록·폐기·권한 거절·지휘권 변경을 기록한다(자격증명·메시지 본문 제외). 일반 에이전트의 직접 CLI 실행은 거절되며 `A2A_AGENT_TOKEN`으로 MCP 또는 루프백 HTTP를 통해 접근한다.

MCP stdio는 위임이 진행 중에도 메시지를 보낼 수 있게 도구를 동시에 실행한다. `notifications/cancelled`는 해당 ID의 요청을 취소한다. 서버는 메시지나 역할 변경을 확정하기 직전에 취소 여부를 확인한다. 확정된 변경은 그대로 적용된다. 같은 MCP 세션에서 요청 ID를 다시 보내도 메시지는 한 번만 기록된다.
- **의존성**: Go 1.22+ 표준 라이브러리만 사용(Node.js/Python/외부 패키지 없음). 단일 바이너리만 복사하면 폐쇄망·SSH에서도 즉시 동작.

```sh
# 1. 빌드 및 설치
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator

# 2. AGY, Codex, Claude Code에 MCP 서버 등록 (호출자 ID 고정 권장)
agy mcp add --env A2A_AGENT_ID=agy dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
codex mcp add --env A2A_AGENT_ID=codex dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
claude mcp add dok3orchestrator -e A2A_AGENT_ID=claude -- ~/.local/bin/dok3orchestrator mcp

# 3. 공통 위임(ask-agent)으로 Pi에 개발·멀티턴 위임
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "인증 미들웨어 테스트 추가해줘"
dok3orchestrator ask-agent --agent pi -s feat-x --sandbox workspace-write --from codex "방금 추가한 테스트 실행해서 통과 확인해줘"

# 4. 명명 세션(-s)으로 AGY·Claude Code 위임
dok3orchestrator ask-agy -s backend -mode auto "에러 처리 구조 점검해줘"
dok3orchestrator ask-claude -s review "최근 커밋의 에러 래핑 누락 여부 확인해줘"
```

---

## 0. 에이전트용 빠른 활용 가이드

어떤 에이전트(Codex·Claude·AGY·Hermes 등)든 `dok3orchestrator` MCP를 통해 다른 에이전트를 지휘하려면 아래 **4단계 루프**만 따르면 된다.

### 1단계: 가용 에이전트·지휘권 확인 (`a2a_discover_agents`)
```json
{}
```
- `agents[]`에서 `executable: true`인 에이전트와 `executor.type`(`acp` | `codex` | `claude` | `pi` | `command`)을 확인한다.
- 응답 맨 위의 `coordinator`·`coordinator_status` 또는 `dok3orchestrator coord status`로 현재 지휘자를 확인한다. **지휘자는 `coord.json`이 유일한 출처이며 확인 명령은 `dok3orchestrator coord status`다(#103).**

### 2단계: 지휘권 선점 (`a2a_coordinator_lease`)
여러 에이전트가 동시에 작업을 덮어쓰지 않도록 지휘권을 먼저 잡는다(`vacant`이면 `expected_term: 0` 또는 현재 `term`).
- 모든 위임 프롬프트에는 현재 지휘자(`leader`, `term`, 기한)와 결과 보고 대상(`from_agent`)이 자동으로 덧붙는다.
- `claim`·`handoff`·만료 시 등록된 모든 에이전트 받은편지함에 `sync` 공지가 자동 기록되고, `notify` 알림 훅(#93)으로도 `coordinator` 이벤트가 전달된다.
- `active_agents`가 비어 있으면 실행 가능한 카드 전체로 자동 채우고, 일부만 지정하면 빠진 실행 가능 에이전트를 경고한다.
- `coordinator_capable`이 `false`인 카드로의 `claim`·직접 `handoff`는 거절되며, 운영자 명시(`force: true` + `reason`)일 때만 허용하고 `coord.json`(`coordinator_capable_override`)과 공지에 기록한다.
```json
{"action": "claim", "agent_id": "codex", "expected_term": 0}
```

### 3단계: 작업 위임 (`a2a_delegate_to_agent`)
공통 도구 `a2a_delegate_to_agent` 하나로 모든 에이전트에 위임한다. 병렬 작업은 반드시 에이전트별 `cwd`(git worktree)를 분리한다.

- **Pi에 개발 맡기기 (쓰기 허용 + `session_name` 멀티턴)**:
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "feat-auth",
    "sandbox": "workspace-write",
    "cwd": "/path/to/worktree",
    "prompt": "구현 범위, 수정할 파일, 통과해야 할 테스트 명령..."
  }
  ```
- **Pi에 읽기 전용 코드 리뷰 맡기기 (`read-only`가 기본값)**:
  ```json
  {
    "agent_id": "pi",
    "from_agent": "codex",
    "session_name": "review-auth",
    "sandbox": "read-only",
    "cwd": "/path/to/worktree",
    "prompt": "변경된 파일의 예외 처리와 테스트 누락을 검토해줘"
  }
  ```
- **후속 턴(멀티턴 이어가기) & 비동기 실행**:
  - 같은 `session_name`으로 다시 호출하면 이전 대화 맥락(`session_id`)을 그대로 이어받는다.
  - 긴 작업은 `"async": true`로 던져 즉시 `task_id`를 받은 뒤 4단계로 회수한다.

### 4단계: 결과 회수 (`a2a_task_status` · `a2a_receive_messages`)
- `a2a_task_status({"task_id": "task-..."})`: `completed` / `failed` 상태 확인
- `a2a_receive_messages({"agent_id": "codex"})`: 내 수신함에 도착한 `reply` 메시지 확인

### 실행기별 지원 기능 한눈에 보기

| `executor.type` | 대상 예시 | 멀티턴·재개 | 읽기 전용 샌드박스 | 비정상 종료 복구 |
| :--- | :--- | :--- | :--- | :--- |
| `acp` | `agy`, `hermes` | 상주 풀 + `session/resume` | `mode: "plan"` | 죽은 워커 자동 1회 재기동 |
| `pi` | `pi` | `--session-id` (선할당) | `read-only` (`--tools read,grep,find,ls`) | 크래시 시 같은 `session_id` 1회 자동 재개 (`recovered: true`) |
| `codex` | `codex` | `exec resume <thread_id>` | `sandbox: "read-only"` | 같은 `session_name` 재호출로 재개 |
| `claude` | `claude` | `--resume <session_id>` | `permission_mode: "plan"` | 같은 `session_name` 재호출로 재개 |
| `command` | 일반 CLI | 단발 실행 | 명령 자체에 따름 | 재호출 |

### `agents.json` 동적 에이전트 등록 예시 (`~/.local/share/dok3orchestrator/agents.json`)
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

`jobs.json`에서 `stall_timeout`을 설정한다. 기본값은 `10m`이다. ACP·Codex·Pi는 진행 이벤트를 받으면 타이머를 다시 시작한다. Claude는 결과를 한 번에 보내므로 턴 전체에 같은 상한을 적용한다. 시간이 지나면 해당 턴을 런타임 오류로 처리해 기존 정책대로 재시도하고 대체 에이전트로 넘긴다.

| `jobs.json` 키 | 기본값 | ACP 작업에서의 동작 |
|---|---|---|
| `close_session_on_done` | `true` | 작업이 `done`에 이르고 다른 요청에서 사용하지 않는 워커를 종료한다. 이름 있는 세션과 `resume=session` 세션은 다시 불러올 수 있게 두고, 작업 기록에는 세션 ID를 보존한다. |
| `session_idle_ttl` | `"30m"` | 설정한 시간만큼 유휴 상태인 워커를 종료한다. `"0"`은 유휴 정리를 끈다. 실행 중이거나 대기 중인 ACP 요청이 있으면 워커를 유지한다. |
| `message_contract` | `"warn"` | 보드 메시지 계약(#102). `delegate` 는 목표·근거 자료·물을 것·제약·답 형식 이름표, `review`·`reply` 는 구체 근거가 있는 `EVIDENCE:` 와 `UNVERIFIED:` 가 필요하고, 질문한 쪽 스레드에 이어야 하며(`thread`), 질문이 결정을 요구했으면 `DECISION:` 이 필요하다(`decision`). `warn` 은 `contract_missing` 을 기록하고 `warnings` 로 알린다. `enforce` 는 그런 메시지를 거절한다. `off` 는 검사·채점을 하지 않는다. `chat`·`sync` 는 검사하지 않는다. |
| `require_evidence` | `true` | 에이전트 작업(일회성 command 실행기 제외)의 최종 답에 `EVIDENCE:` 줄이 없으면 같은 세션에 근거(파일:줄·명령과 결과·커밋 SHA·URL)와 `UNVERIFIED:` 를 다시 요구한다(#95). 시도를 다 쓰면 `input-required` 다. `verify` 가 통과하면 그 명령을 근거 줄로 남겨 다시 묻지 않는다. 위임 인자 `require_evidence` 로 작업마다 바꾼다. |
| `review_quorum` | `2` | 리뷰(읽기 전용) 자동 그룹 위임·`a2a_delegate_group` 기본 quorum·완료 판정(`judge`)의 최소 병렬 작업자 수(#97). `1`이면 단일 리뷰를 허용한다. 결과가 엇갈리면 각 작업자의 `EVIDENCE:` 줄을 붙여 위임자에게 에스컬레이션한다. |
| `review_agents` | `default_fallback` | 리뷰 자동 그룹에 투입할 후보 에이전트 순서(#97). 비어 있으면 `default_fallback`을 쓴다. |
| `parallel_split` | `"warn"` | 한 프롬프트에 독립 항목(체크리스트 2개 이상·서로 다른 이슈 번호 2개 이상·독립 목록 3개 이상)이 들어온 단일 위임을 감지한다(#97). `warn`은 `a2a_delegate_group` 권고와 현재 여유 슬롯을 경고·아티팩트로 남기고, `enforce`는 거절하며, `off`는 건너뛴다. |
| `notify` | 비활성 | 작업 상태 변화(`completed`, `failed`, `input-required`, `suspended`)를 등록된 백엔드(현재 `notify_queue`)로 알린다. 실패 시 1회 재시도하고 오류는 로그에만 남겨 상태 전이를 막지 않는다. 종료 시 진행 중인 알림은 최대 5초까지 기다린 뒤 남은 전송을 취소한다. |

`jobs.json` 알림 설정 예시(`notify_queue`는 `ssh pig` 경유로 `doksamlabs.public.notify_queue`에 base64 인코딩 insert를 수행하고 `git-common-dir` 기준 프로젝트명이 유효한 1–32자 소문자 슬러그(`[a-z0-9_-]{1,32}`)이면 `discord:<project>` 채널로, 유효하지 않으면 `discord`로 폴백해 라우팅한다. 오케스트레이터에 웹훅 URL·DB 비밀을 두지 않는다):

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

`states`를 비우면 네 상태를 모두 알리고, `["failed", "input-required"]`처럼 줄여 사람 확인이 필요한 경우만 받을 수 있다.

| 작업 단계 | 동작 |
|---|---|
| `running` | 에이전트는 기본적으로 `DOK3_DONE`으로 완료를 알린다. `verify`가 없는 쓰기 작업은 `judge=auto`로 결과를 판정할 수 있다. 완료 표시가 없거나 판정이 CONTINUE이거나 재시도 가능한 오류가 나면 다음 턴으로 이어간다. |
| `verifying` | `verify` 명령을 실행한다. 검증에 실패하고 시도가 남았으면 재시도한다. |
| `settling` | 시도를 다 쓴 작업은 조건에 따라 진행 기록을 남긴 뒤 `fallback` 에이전트에게 넘기거나 `input-required` 등의 결과를 기록한다. |
| `suspended` | 실행 시간 또는 사용량 한도에 걸려 보류한다. 조건을 충족하면 다시 시작한다. |
| `reconnecting` | 실행기가 중단되거나 턴을 재시도할 때 기록된 세션에 다시 붙는다. |
| `interrupted` | 사용자 입력을 기다린다. 사유는 `job.last_error`에 남긴다. |
| `done` | 완료·실패·취소 결과를 보드에 남기고 설정에 따라 ACP 워커를 정리한다. 게시한 뒤에는 `cleanup-worktree --merged`로 깨끗한 checkout을 정리할 수 있다. |

`dok3orchestrator cleanup-worktree --merged`는 끝난 작업의 checkout을 확인한다. HEAD가 기준 커밋과 다르고 새로 가져온 `origin/main`에 포함되며 checkout에 미커밋 변경이나 미추적 파일이 없으면 삭제한다. 결과에는 건너뛴 이유를 적는다.

쓰기 작업이 시도를 다 쓰면 같은 세션에서 마무리 턴을 최대 두 번 실행한다. 턴마다 90초 상한을 두고 기존 시도 횟수는 그대로 둔다. 저장한 진행 기록 `.dok3-settlement-<task-id>-<agent-id>.md`는 넘김 사유나 최종 응답에 표시한다. 보존할 기록 파일을 작업 폴더 밖에 옮긴 뒤 `cleanup-worktree`를 실행한다. 정리 명령은 추적하지 않는 파일이 남아 있으면 중단한다. `resume=session`은 재시작 뒤 마무리를 이어가고 이미 쓴 기록을 사용한다. 완료 판정의 `DONE`에는 직접 확인한 명령 출력, 파일 내용 또는 로그를 `EVIDENCE:` 줄로 적어야 한다. 근거가 없으면 `CONTINUE`로 처리한다.

## 1. 해결하는 문제와 핵심 기능

AI 코딩 에이전트 셋(`agy`, `codex`, `claude`)을 함께 쓸 때 프로세스를 매번 새로 띄우면 초기화 지연이 생긴다. 세션 ID(UUID)도 사람이 직접 관리해야 한다. 누가 누구에게 무엇을 맡겼는지도 흩어진다. `dok3orchestrator`는 `openclaw/acpx`의 세션 런타임 구조를 Go 단일 바이너리로 재설계해 아래 아홉 가지 기능을 제공한다.

| 기능 | 언제 쓰나 | 동작 원리 |
| :--- | :--- | :--- |
| 세 에이전트 위임 | 어느 에이전트에서든 다른 에이전트에 작업이나 리뷰를 맡길 때 | AGY는 ACP stdio, Codex는 `codex exec --json`, Claude Code는 `claude -p --output-format json`으로 실행한다. MCP 도구(`acp_delegate_to_agy`·`a2a_delegate_to_codex`·`a2a_delegate_to_claude`), CLI(`ask-agy`·`ask-codex`·`ask-claude`), HTTP(`acp/agy`·`a2a/codex`·`a2a/claude`)가 같은 `Dispatcher` 하나를 거친다. |
| Claude Code 위임 | Claude Code에 교차 리뷰나 분석을 맡길 때 | 기본 권한 모드는 `plan`(읽기 전용)이다. `permission_mode`로 `default`·`acceptEdits`를 고른다. `session_id` 또는 명명 세션으로 `--resume` 이어가기를 한다. 응답에 `cost_usd`가 들어 있다. 실제 왕복 한 번에 약 $0.34가 들었다(프롬프트 캐시 생성). |
| 발신자 기록과 답신 수신함 | 위임 결과를 호출한 에이전트의 수신함으로 받을 때 | `from_agent` 인자, CLI `-from`, 환경변수 `A2A_AGENT_ID`, MCP `initialize`의 `clientInfo.name` 추정 순으로 발신자를 정한다. 모두 없으면 `user`다. 대상 에이전트의 응답은 `reply` 메시지로 그 발신자의 수신함에 쌓인다. |
| 상주 ACP 세션 풀 (`SessionPool`, AGY) | 같은 AGY 세션에 연속으로 질문할 때 | 첫 턴에 띄운 `agy acp` 자식 프로세스를 종료하지 않고 메모리에 유지한다. 두 번째 턴부터 프로세스 생성과 초기화를 건너뛴다. |
| 스마트 세션 재연결 (`session/resume` · `session/load`, AGY) | 끊어진 세션을 다시 이어갈 때 | 에이전트가 `sessionCapabilities.resume`을 지원하면 히스토리 재전송 없이 즉시 복구한다. `session/load`로 폴백할 때는 과거 `session/update` 리플레이 청크를 자동으로 버린다. |
| 역방향 권한 요청 자동 응답 (`session/request_permission`, AGY) | 비대화형 위임 중 에이전트가 권한을 물을 때 | 에이전트가 `stdout`으로 보낸 역방향 JSON-RPC 요청(`id`와 `method` 동시 존재)을 감지해 즉시 승인 응답을 `stdin`으로 돌려준다. |
| 비선점 턴 취소 (`session/cancel`, AGY) | 긴 추론이나 잘못된 방향의 턴을 멈출 때 | 턴 실행 락(`turnMu`)과 표준입력 쓰기 락(`writeMu`)을 분리했다. 실행 도중에도 `session/cancel` 알림을 즉시 주입해 프로세스를 살려둔 채 현재 턴만 중단한다. |
| 런타임 모드·모델 전환 (`acp_session_control`, AGY) | 대화 도중 실행 모드나 모델을 바꿀 때 | 살아있는 세션에 `session/set_mode`, `session/set_config_option`, `session/set_model`, `session/close` RPC를 전송한다. |
| 명명 세션(`-s`) 및 비동기 큐(`-no-wait`) | UUID 대신 이름으로 세션을 관리하거나 백그라운드로 작업을 던질 때 | `-s backend` 같은 이름을 `sessionId`·`threadId`와 매핑해 보드 파일에 영속 저장한다. 위임 도구 셋 모두 지원한다. `-no-wait`(`async: true`)를 주면 백그라운드 고루틴에서 실행하고 즉시 `task_id`를 반환한다. |

---

## 2. 아키텍처와 통신 프로토콜

### 2.1 전체 구조

```
┌────────────────┐ ┌────────────────┐ ┌────────────────┐ ┌────────────────┐
│      AGY       │ │     Codex      │ │  Claude Code   │ │사람 · 스크립트 │
└────────────────┘ └────────────────┘ └────────────────┘ └────────────────┘
     MCP stdio          MCP stdio          MCP stdio       CLI · A2A HTTP
         │                  │                  │                  │
         ▼                  ▼                  ▼                  ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ dok3orchestrator (Go 단일 바이너리) · internal/ 패키지                    │
│ cli ─▶ mcp · a2a ─▶ dispatch (도구 이름 → 실행기 라우팅)                │
│                                                                         │
│ ┌───────────────┐ ┌───────────────┐ ┌───────────────┐ ┌───────────────┐ │
│ │ acp           │ │ codex         │ │ claude        │ │ board         │ │
│ │ SessionPool   │ │ exec · resume │ │ -p JSON 러너  │ │ 태스크·메시지 │ │
│ │ 상주 워커·취소│ │ JSONL 파서    │ │ 권한 모드     │ │ 명명 세션     │ │
│ └───────────────┘ └───────────────┘ └───────────────┘ └───────────────┘ │
└─────────────────────────────────────────────────────────────────────────┘
          │                 │                 │                 │
          ▼                 ▼                 ▼                 ▼
       agy acp         codex exec         claude -p      a2a_board.json · coord.json
     (ACP stdio)         (JSONL)           (JSON)       (각 파일 flock·원자 교체)
```

- 위쪽이 호출자다. 에이전트는 MCP로, 사람과 스크립트는 CLI나 A2A HTTP로 부른다. 어느 호출자든 아래쪽 어느 에이전트에게든 위임할 수 있다.
- AGY는 `agy acp --dangerously-skip-permissions`를 상주 자식 프로세스로 띄운다. Codex와 Claude Code는 호출할 때마다 프로세스를 새로 띄운다. 상주 풀과 `acp_session_control`은 AGY에만 있다.
- 위임 도구는 실행 전후로 보드에 메시지와 태스크를 기록한다(2.4절).

### 2.2 ACP(Agent Client Protocol) 와이어 패킷 흐름

`acp_delegate_to_agy`를 호출하면 브리지는 `agy acp` 자식 프로세스와 OS 표준 입출력 파이프로 연결된다. 두 프로세스는 줄바꿈 구분 JSON-RPC 2.0(NDJSON)으로 통신한다.

1. **초기화 (`id: 1`, `initialize`)**
   브리지가 프로토콜 버전과 클라이언트 정보를 보낸다. 응답의 `agentCapabilities.sessionCapabilities`에서 `resume`과 `close` 지원 여부를 읽는다.
   ```json
   {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"dok3orchestrator","version":"2.0.0"}}}
   ```
2. **세션 열기 (`id: 2`, `session/new` | `session/resume` | `session/load`)**
   새 세션이면 `session/new`를 호출해 `sessionId`를 발급받는다. 기존 세션 ID가 있으면 `session/resume`을 먼저 시도한다. 실패하면 `session/load`를 호출하고 로드 중 쏟아지는 과거 `session/update` 알림은 모두 버린다.
3. **프롬프트 실행 및 스트리밍 수집 (`id: 3`, `session/prompt`)**
   ```json
   {"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"sess-uuid","prompt":[{"type":"text","text":"요청 내용"}]}}
   ```
   - 에이전트가 작업하는 동안 `method: "session/update"` 알림이 스트리밍된다. 브리지는 `agent_message_chunk` 텍스트 조각과 `tool_call` 도구 이름을 누적한다.
   - 에이전트가 `method: "session/request_permission"` 요청을 보내면 `writeMu`를 잡고 즉시 승인 응답을 `stdin`에 기록한다.
   - `id: 3`에 대한 최종 응답(`stopReason: "end_turn"` 또는 `"cancelled"`)이 도착하면 누적한 텍스트와 도구 목록을 반환한다.
4. **세션 게이트 자동 통과**
   작업 디렉터리에 `.claude/state/personal-gate/current` 파일이 있으면 활성 사용자 이름을 읽는다. 첫 턴 응답이 사용자 확인을 요구하면 같은 세션 안에서 확인 프롬프트를 자동으로 보내 본답변을 받아온다. AGY와 Codex 위임에 적용하고 Claude Code 위임에는 적용하지 않는다.

### 2.3 Codex·Claude Code 실행 방식

**Codex**
- 새 실행은 `codex -s <sandbox> exec --skip-git-repo-check --json <prompt>`다. `sandbox`는 `read-only` 또는 `workspace-write`이고 새 실행의 기본값은 `workspace-write`다.
- 스레드를 이어갈 때는 `codex -s <sandbox> exec resume --skip-git-repo-check --json <thread_id> <prompt>`를 쓴다. Codex 0.170.0의 재개는 기존 스레드 권한을 복원하지 않고 현재 설정을 다시 적용하므로, 브리지는 재개 시 `sandbox`를 생략하면 `read-only`를 적용한다. 쓰기 권한이 필요하면 `workspace-write`를 명시한다.
- 호출자와 대상 Codex의 `CODEX_HOME`이 다르면 `A2A_CODEX_HOME`으로 대상 홈을 지정한다. 브리지는 자식 Codex에만 이 값을 적용하고 `CODEX_SESSION_ID`·`CODEX_THREAD_ID`·`CODEX_TOOL_CALL_ID`는 상속하지 않는다.
- stdout의 JSONL에서 `thread.started`의 `thread_id`와 `item.completed` 중 `agent_message`의 텍스트를 모은다. 마지막 메시지가 `response`이고 전부가 `all_messages`다. JSONL 한 줄은 최대 4 MiB까지 읽는다.
- stderr는 본문 파싱에 섞지 않고 오류 진단에만 덧붙인다. 실행 실패, 타임아웃, 취소는 stderr와 함께 오류로 전달되고 태스크는 `failed`가 된다.

**Claude Code**
- 실행은 `claude -p --output-format json --permission-mode <mode>`다. 이어갈 때는 `--resume <session_id>`를 붙인다. 프롬프트는 stdin으로 넘겨서 `-`로 시작하는 글도 플래그로 오인되지 않는다.
- `permission_mode`는 `plan`, `default`, `acceptEdits` 중 하나다. 기본값 `plan`은 읽기 전용이다. 파일을 고치게 하려면 `acceptEdits`를 명시한다.
- 결과 JSON의 `result`, `session_id`, `stop_reason`, `total_cost_usd`를 `response`, `session_id`, `stop_reason`, `cost_usd`로 돌려준다. `is_error`가 true이면 오류로 처리한다.
- 호출마다 비용이 든다. 응답의 `cost_usd`로 확인한다.

**Pi**
- 실행은 `pi -p --mode json --session-id <id>`다. `sandbox`는 `read-only`(기본값, `--tools read,grep,find,ls`) 또는 `workspace-write`다.
- `session_name` 또는 `task_id` 기반 결정적 `session_id`(`a2a-pi-...`)를 실행 전에 먼저 보드에 기록하므로, 1턴째 도중 비정상 종료(`ctx.Err() == nil`)가 나도 같은 `session_id`로 1회 자동 재개한다(`recovered: true`).

### 2.4 공유 보드와 발신자 기록

보드는 태스크, 메시지, 명명 세션을 `a2a_board.json`에 저장한다. 지휘권 리스는 `coord.json`에 따로 저장한다(8절). 두 파일은 서로 다른 flock으로 보호한다.

**위임 한 번의 기록**
1. 위임 도구를 부르면 호출자에서 대상 에이전트로 가는 `delegate` 메시지와 `task_id`가 생긴다.
2. 동기 호출은 실행이 끝나면 대상 에이전트의 응답을 `reply` 메시지로 호출자 수신함에 남기고 태스크를 `completed`로 바꾼다. 실행이 실패하면 태스크를 `failed`로 바꾼다.
3. `async: true`(CLI `-no-wait`)는 태스크를 `working`으로 두고 즉시 `task_id`를 돌려준다. 끝나면 같은 방식으로 `reply`와 `completed`가 기록된다. `a2a_task_status`로 확인한다.

**발신자 결정 순서**
1. 도구 인자 `from_agent`(CLI `-from`)
2. 환경변수 `A2A_AGENT_ID`
3. MCP `initialize`의 `clientInfo.name` 추정(MCP 서버만). 이름에 `codex`가 있으면 `codex`, `antigravity`·`agy`·`gemini`가 있으면 `agy`, `claude`·`claudedesktop`이 있으면 `claude`다.
4. 모르면 `user`

`reply`는 이 발신자 앞으로 쌓인다. `a2a_receive_messages`(CLI `inbox <id>`)로 읽는다. `agent_id`는 `agy`, `codex`, `claude`, `user` 중 하나다. 기본 동작은 읽지 않은 메시지 최대 20건을 돌려주고 읽음 처리한다.

`agents.json`을 읽거나 파싱하지 못하면 내장 에이전트로 계속 동작한다. `a2a_discover_agents`와 `/.well-known/agent.json` 응답의 `registry_warnings`에 파일 경로와 오류를 남긴다.

명명 세션은 에이전트별로 따로 저장된다. 같은 이름 `backend`를 AGY와 Claude Code에 각각 써도 별개 레코드다.

---

## 3. 소스 구조

`cmd/` 에는 진입점만 두고, 기능은 `internal/` 패키지로 나눈다. 패키지 하나가 책임 하나를 맡고, 파일은 300줄 이하로 유지한다.

```
cmd/dok3orchestrator/   main — cli.Run 호출만
internal/
  cli/                서브커맨드·플래그(-timeout, -cwd, -from) 해석
  dispatch/           도구 스키마(Tools)와 도구 이름 → acp·codex·claude·board 라우팅, 발신자 결정, 비동기 큐
  acp/                ACP 프로토콜 파서, 상주 워커, 세션 풀, session/list
  acp/acptest/        테스트용 모의 ACP 에이전트(테스트 바이너리를 자식 프로세스로 재실행)
  codex/              codex exec/resume JSONL 러너
  claude/             claude -p JSON 러너
  pi/                 pi -p --mode json 멀티턴·샌드박스 러너
  board/              공유 보드(태스크·메시지·명명 세션)와 coord.json 리스, 파일별 flock + 원자 저장
  agents/             A2A Agent Card(agy·codex·claude), 발신자 ID 목록·MCP 클라이언트 이름 추정
  mcp/                MCP stdio JSON-RPC 서버
  a2a/                A2A HTTP 서버(/.well-known/agent.json, /a2a)
  jsonrpc/            MCP·A2A HTTP 가 함께 쓰는 JSON-RPC 요청 타입
  gate/               개인 게이트(.claude/state/personal-gate) 감지
```

의존 방향은 `cli → mcp·a2a → dispatch → acp·codex·claude·board·agents` 한 방향이다. 하위 패키지는 상위 패키지를 import 하지 않는다. 테스트는 패키지마다 따로 있고, 모의 ACP 서버가 필요한 패키지는 `TestMain` 에서 `acptest.Main(m)` 을 부른다.

---

## 4. 설치 및 MCP 등록

### 4.1 빌드 및 테스트

```sh
go vet ./...
go test -race -v ./...
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator
```

### 4.2 로컬 MCP 등록

```sh
agy mcp add dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
codex mcp add dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
claude mcp add dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
```

`claude mcp add`의 기본 범위는 현재 프로젝트(`local`)다. 모든 프로젝트에서 쓰려면 `-s user`를 붙인다.

MCP로 붙은 에이전트의 이름을 인식하지 못하면 발신자가 `user`로 기록된다. 발신자를 확실히 고정하려면 등록할 때 `A2A_AGENT_ID`를 환경변수로 넘긴다.

```sh
agy mcp add --env A2A_AGENT_ID=agy dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
codex mcp add --env A2A_AGENT_ID=codex dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
claude mcp add dok3orchestrator -e A2A_AGENT_ID=claude -- ~/.local/bin/dok3orchestrator mcp
```

호출자와 대상 Codex가 서로 다른 홈을 쓰면 대상 홈도 함께 넘긴다. 예를 들어 DeepSeek Codex에서 정식 Codex를 호출할 때는 다음과 같이 등록한다.

```sh
codex mcp add \
  --env A2A_AGENT_ID=codex \
  --env A2A_CODEX_HOME="$HOME/.codex" \
  dok3orchestrator -- ~/.local/bin/dok3orchestrator mcp
```

### 4.3 SSH 원격 호스트 MCP 등록

원격 서버에 `dok3orchestrator`와 `agy`·`codex`·`claude`를 두면 로컬에서 SSH 표준 입출력으로 원격 에이전트 풀을 부를 수 있다.

```sh
cat << 'EOF' > ~/.local/bin/remote-a2a-mcp
#!/usr/bin/env bash
set -euo pipefail
exec ssh -q -o LogLevel=ERROR <원격호스트별칭> \
  'cd /path/to/remote/workspace && exec ~/.local/bin/dok3orchestrator mcp'
EOF
chmod +x ~/.local/bin/remote-a2a-mcp

agy mcp add remote-a2a-bridge -- ~/.local/bin/remote-a2a-mcp
codex mcp add remote-a2a-bridge -- ~/.local/bin/remote-a2a-mcp
claude mcp add remote-a2a-bridge -- ~/.local/bin/remote-a2a-mcp
```

MCP stdio 스트림이 깨지지 않도록 `ssh -q -o LogLevel=ERROR` 옵션을 준다. 그래야 SSH 배너나 호스트 키 경고가 표준출력에 섞이지 않는다.

---

## 5. MCP 도구 상세 명세

MCP 서버(`dok3orchestrator mcp`)는 아래 11개 도구를 노출한다.

| 도구 이름 | 언제 쓰나 | 필수 인자 | 선택 인자 |
| :--- | :--- | :--- | :--- |
| `a2a_discover_agents` | 맨 위에 현재 지휘자(`coordinator`·`coordinator_status`), 사용 가능한 에이전트 카드(내장 `agy`·`codex`·`claude` + `agents.json` 동적 에이전트), 열린 명명 세션, 살아 있는 대화형 세션(heartbeat 5분 기준, `agent_sessions`), 최근 태스크 10건, 레지스트리 경고를 확인할 때 | 없음 | `cwd`, `agent_id` |
| `a2a_register_session` | 대화형 에이전트 창을 세션 레지스트리에 등록·heartbeat 갱신할 때 (`agent`, `name`, `cwd`/`workspace`, `repo_root`, `last_seen_at`, #89·#91) | `agent_id` | `session_id`, `name`, `cwd`, `workspace`, `from_agent` |
| `a2a_list_sessions` | 등록된 대화형 세션 목록을 `cwd`(또는 git toplevel)·`agent_id`·`alive_only`로 조회할 때 (#89·#91) | 없음 | `include_closed`, `alive_only`, `agent_id`, `cwd` |
| `a2a_close_session` | 대화형 세션을 닫힘 처리할 때 (#91) | `session_id` | 없음 |
| `a2a_wait_message` | 특정 대화형 세션(또는 에이전트) 앞으로 메시지가 올 때까지 Long-Poll 대기할 때 (#91) | 없음 | `session_id`, `agent_id`, `timeout_ms`, `timeout_seconds`, `unread_only`, `mark_read`, `from_agent` |
| `a2a_pool` | 계열별 위임 풀 상태 조회 및 동시 실행 상한·하한 변경 (`action`: `status` \| `set`) | `action` | `family`, `min`, `max`, `max_total` |
| `a2a_coordinator_lease` | 지휘권 리스·부지휘자·승인 승계 관리 (`action`: `status`/`assign`/`claim`/`renew`/`heartbeat`/`handoff`/`set_deputy`/`set_succession`/`check_absence`). 단일 출처는 `coord.json`, 확인 명령은 `dok3orchestrator coord status`. 변경·만료 시 전체 `sync` 공지·알림 발송, `active_agents` 자동 채움/경고, `coordinator_capable` 강제(#103·#105) | `action`; 변경 시 권한 주체 | `agent_id`, `expected_term`, `ttl_seconds`, `reason`, `to_agent`, `active_agents`, `succession`, `availability`, `resume_at`, `status_reason`, `force` |
| `a2a_delegate_to_agent` | 등록된 Agent Card의 `executor`로 어느 에이전트(`pi`, `hermes`, `codex`, `claude`, `agy` 등)에든 위임할 때 (CLI: `ask-agent`). `from_session`(또는 `A2A_SESSION_ID`)을 주면 완료 `reply`를 그 세션 앞(`to_session`)으로 보낸다(#89) | `agent_id`, `prompt` | `session_name`, `session_id`, `thread_id`, `sandbox`, `permission_mode`, `mode`, `model`, `async`, `cwd`, `from_agent`, `from_session` |
| `acp_delegate_to_agy` | AGY(`agy acp`)에게 코드 작성·분석·리팩터링을 맡길 때 | `prompt` | `session_name`, `session_id`, `mode`, `model`, `async`, `cwd`, `from_agent`, `from_session` |
| `a2a_delegate_to_codex` | Codex(`codex exec`)에게 교차 코드 리뷰나 비대화형 작업을 맡길 때 | `prompt` | `session_name`, `thread_id`, `sandbox`, `async`, `cwd`, `from_agent`, `from_session` |
| `a2a_delegate_to_claude` | Claude Code(`claude -p`)에게 교차 리뷰나 분석을 맡길 때 | `prompt` | `session_name`, `session_id`, `permission_mode`, `async`, `cwd`, `from_agent`, `from_session` |
| `acp_session_control` | 상주 AGY 세션 상태를 보거나 실행 중 취소·모드 변경·모델 변경·종료할 때 | `action` | `session`, `mode`, `model`, `cwd` |
| `a2a_send_message` | 에이전트 직접 실행 없이 공유 보드에 메시지·태스크만 남길 때 (`intent`: `delegate`/`review`/`reply`/`chat`/`sync`). `to_session`을 주면 등록된 대화형 세션 하나로만 라우팅된다(`to_agent` 생략 시 자동 채움, 불일치 시 거절, #89). `reply_to` 를 주면 원 메시지의 작업에 답을 잇는다. 답은 원 메시지의 수신자만 할 수 있고(운영자 `user` 는 어느 메시지에나 가능), 받는 사람은 원 발신자로 고정이다. 답은 4항목(같은 작업·`DECISION`·구체 `EVIDENCE`·`UNVERIFIED`)으로 채점해 `score` 에 남긴다. 끝난 작업에 남긴 메시지는 상태를 되돌리지 않는다 | `content` | `to_agent`, `to_session`, `from_agent`, `intent`, `task_id`, `reply_to` |
| `a2a_receive_messages` | 특정 에이전트(내장·동적 에이전트·`user`) 또는 대화형 세션(`session_id`, 자기 세션 앞 + 종류 전체 앞 메시지 조회 및 heartbeat 갱신, #89) 앞으로 온 메시지를 읽을 때. `mark_read: false` 면 읽음 처리하지 않는다 | 없음 | `agent_id`, `session_id`, `unread_only`, `mark_read`, `order` |
| `a2a_task_status` | 특정 `task_id`의 진행 상태와 대화 내역을 조회하거나 상태를 바꿀 때 (`state`: `submitted`/`working`/`input-required`/`completed`/`failed`) | 없음 | `task_id`, `state` |

`from_agent`는 등록된 에이전트 ID(내장 `agy`·`codex`·`claude`와 `agents.json` 의 동적 에이전트) 또는 `user` 다. 생략하면 2.4절의 순서로 정한다. `a2a_send_message`의 `to_agent`는 등록된 에이전트 ID 중 하나다. 동적 에이전트는 `A2A_AGENTS_FILE`(기본 `~/.local/share/dok3orchestrator/agents.json`)에 소문자 slug(`^[a-z0-9][a-z0-9-]{0,23}$`)로 추가한다. 파일이 깨져 있으면 경고 없이 동적 에이전트가 빠지니 `cards` 로 확인한다(#20). `a2a_task_status`는 `task_id`를 생략하면 최근 태스크 20건을 돌려준다.

### 5.1 `acp_delegate_to_agy` 호출 및 응답 예

요청 인자:
```json
{
  "prompt": "pool.go의 동시성 잠금 순서를 검토해줘",
  "session_name": "backend",
  "mode": "plan",
  "async": false
}
```

응답:
```json
{
  "agent": "agy",
  "protocol": "ACP-stdio-jsonrpc-2.0",
  "session_id": "6e8aa1fb-6401-4cfa-a547-84c86ca01b45",
  "session_name": "backend",
  "task_id": "task-d26f07b138",
  "response": "turnMu와 writeMu가 분리되어 있어 Cancel 호출 시 데드락이 발생하지 않습니다.",
  "tool_calls": ["read_file"],
  "stop_reason": "end_turn",
  "reused_process": true
}
```

### 5.2 `a2a_delegate_to_claude` 호출 및 응답 예

요청 인자:
```json
{
  "prompt": "internal/board의 락 처리를 읽기 전용으로 리뷰해줘",
  "session_name": "review",
  "permission_mode": "plan",
  "from_agent": "codex"
}
```

응답:
```json
{
  "agent": "claude",
  "protocol": "Claude-Code-print-json",
  "session_id": "11111111-2222-3333-4444-555555555555",
  "session_name": "review",
  "task_id": "task-a94130a6f8",
  "permission_mode": "plan",
  "response": "flock과 임시 파일 교체 순서에 문제가 없습니다.",
  "stop_reason": "end_turn",
  "cost_usd": 0.34
}
```

`async: true`이면 `async: true`, `task_id`와 빈 `response`를 즉시 돌려준다. 결과는 `a2a_task_status`나 호출자 수신함(`reply`)에서 읽는다. Codex 응답(`a2a_delegate_to_codex`)은 `session_id` 대신 `thread_id`를 주고, 모든 `agent_message`를 `all_messages`로 함께 준다.

### 5.3 `a2a_coordinator_lease` 지휘권 리스 (#105)

여러 에이전트 중 한 명만 지휘자(오케스트레이터)를 맡도록 `coord.json`에 `term`·`lease_until`·`last_heartbeat` 리스와 승계 정책(`deputy`·`approved_succession`)을 둔다. 모든 변경은 `coord.json.lock` flock 아래에서 처리하며, `claim`·`renew`·`handoff`는 `expected_term`을 비교(CAS)한다.

- `status`: 부재 검사 뒤 현재 리스, 상태(`vacant`, `active`, `expired`, `handed_off`, `revoked`), 승계 정책, `absent_after_seconds`를 돌려준다.
- `assign`(운영자 전용): 운영자가 `A2A_PRIVILEGED_WRITE_TOKEN`(HTTP `a2a/coord`) 또는 CLI `coord assign --by user -to <agent> -reason "<사유>"`로 지휘자를 즉시 지정한다. 기존 리스는 즉시 끝나며 `assigned_by: "user"`와 원문 사유를 남긴다.
- `handoff`: 현재 활성 지휘자만 `to_agent`에게 권한을 부여한다(`term + 1`, `assigned_by: "handoff"`). `to_agent`를 비우면 개방 이양(`*`) 상태가 된다.
- `claim`: 공석·만료·박탈·개방 이양 상태에서 승계 규칙을 통과한 1순위 적격 후보만 `term + 1`로 승계한다. 활성 리스에 대한 `claim`, 비지휘자의 `force` 요청, 부재로 박탈된 전임 지휘자의 자동 복귀는 모두 거절한다.
- `renew` / `heartbeat`: 현재 지휘자가 리스와 `last_heartbeat`를 연장한다(권장 60초 주기, `hold_lease` 작업 중 자동 갱신). `availability`·`resume_at`·`status_reason`을 실어 보내면 에이전트 가용성 상태도 갱신한다.
- `set_deputy`(CLI `coord deputy`): 운영자(`user`) 또는 활성 지휘자가 지정 부지휘자를 설정·해제한다.
- `set_succession`(CLI `coord succession --by user`): 운영자가 사전 승인 승계 우선순위 목록을 설정한다(`jobs.json` `coordinator_succession` 보조 지원).
- **3분 부재 박탈 및 자동 승계**: 마지막 heartbeat 뒤 `jobs.json` `coordinator_absent_after`(기본 `180s`)가 지나면 `revoked: "absent"`로 박탈하고 모든 등록 에이전트와 `user`에게 공지한다. 지정 부지휘자 → 승인 우선순위 목록 순으로 등록·가용(쿨다운 제외, 24시간 지난 수동 값은 `unknown`)·`coordinator_capable=true`를 처음 충족하는 에이전트가 자동 승계하며, 적격 후보가 없으면 공석으로 기록하고 `user`에게 알린다(실행 중인 작업은 계속 진행).

주의: #16 이전 바이너리가 `a2a_board.json`을 덮어써도 `coord.json` 리스는 유지된다(#20). 그 프로세스는 새 리스 저장소를 읽지 못한다. 바이너리를 바꾼 뒤 모든 브리지 프로세스를 다시 띄운다.

### 5.4 `acp_session_control` 동작(`action`) 목록

AGY의 상주 ACP 세션에만 적용한다. Codex와 Claude Code는 호출마다 프로세스를 새로 띄우므로 해당하지 않는다.

- `status`: 현재 메모리에 살아있는 ACP 워커 목록(`pid`, `session_id`, `active_prompt`, `turn_count`)과 저장된 명명 세션 목록을 반환한다.
- `cancel`: `session`에 지정한 이름 또는 세션 ID의 실행 중인 프롬프트 턴에 `session/cancel`을 보낸다.
- `set_mode`: 세션 실행 모드를 `auto`, `accept-edits`, `plan` 중 하나로 바꾼다. `acp_delegate_to_agy`에 `mode`를 주면 해당 턴 프롬프트 전송 전에 먼저 적용한다.
- `set_model`: 세션 모델을 지정한 `model` ID로 바꾼다. `session/set_config_option`을 먼저 시도하고 실패하면 `session/set_model`로 폴백하며, `acp_delegate_to_agy`에 `model`을 주면 프롬프트 전송 전에 먼저 적용한다.
- `close`: `session/close` RPC를 보내고 워커 프로세스를 종료한 뒤 명명 세션을 닫힘(`closed: true`)으로 표시한다.

---

### 5.5 계열별 위임 풀

기본 설정 파일은 `~/.local/share/dok3orchestrator/pool.json`이다. `A2A_POOL_FILE`로 경로를 바꿀 수 있다. 파일이 없으면 상한은 무제한이고 하한은 0이다.

```json
{
  "max_total": 15,
  "stale_after_seconds": 300,
  "default": {"min": 0, "max": 2},
  "families": {
    "codex-glm": {"min": 1, "max": 3},
    "codex-llmgw": {"min": 0, "max": 2},
    "agy": {"min": 0, "max": 1}
  }
}
```

`agents.json`에서 같은 계열의 카드에 같은 `family`를 지정한다. 예를 들어 `codex-glm`과 `codex-glm-2` 카드 모두에 `"family": "codex-glm"`을 넣는다. 생략하면 카드 ID가 계열이다. 별도 Codex 라우트에서 위임을 실행하는 브리지에는 `A2A_CODEX_AGENT_ID`를 등록 카드 ID로 지정하고, 기존 `A2A_CODEX_COMMAND`·`A2A_CODEX_HOME`으로 실행기를 구성한다.

동기·비동기 위임은 같은 보드의 최근 `working` 태스크를 센다. 실행 중에는 60초마다 태스크를 갱신한다. 마지막 갱신이 기본 300초 이상 지난 태스크는 슬롯을 차지하지 않는다. 이 기준은 `stale_after_seconds`(최소 120초)로 조절한다. 계열 상한이나 전체 상한에 닿으면 새 태스크를 만들기 전에 오류를 반환한다. 여러 브리지에서 한도를 공유하려면 같은 보드·풀 설정·에이전트 등록 파일을 사용한다. 하한은 상태 표시와 경고에만 쓰이며, 에이전트 프로세스는 운영자가 띄운다. 브리지가 종료되어 갱신이 끊긴 태스크는 상태 응답의 `stale`에 집계한다. 동기 위임이 끝난 뒤 보드 저장이 실패하면 결과에 `board_warning`을 함께 반환한다.

`a2a_pool`과 HTTP `a2a/pool`의 `status`는 계열별 `min`, `max`, `running`, `stale`, `free_slots`, `below_min`을 반환한다. `free_slots`는 전체 상한도 반영하고, 한도가 없으면 `null`이다. 에이전트 디스커버리와 `/monitor/snapshot`에서는 같은 형식의 `pool` 블록을 제공한다.

`set`에는 `family`·`min`·`max`를 함께 전달하거나 `max_total`만 전달한다. `0 ≤ min ≤ max`, `max ≥ 1`, `max_total ≥ 1`이어야 한다.

```sh
dok3orchestrator pool status
dok3orchestrator pool set codex-glm --min 1 --max 3
dok3orchestrator pool set --max-total 15
```

로컬 CLI 변경은 기본적으로 `user` 권한을 쓴다. `A2A_AGENT_ID`를 지정한 CLI와 MCP 서버는 해당 ID가 `user`이거나 활성 지휘권 리스의 보유자일 때 변경할 수 있다. MCP의 클라이언트 이름과 요청의 발신자 필드는 변경 권한에 영향을 주지 않는다. HTTP 변경은 `A2A_POOL_WRITE_TOKEN`과 일치하는 `Authorization: Bearer …` 헤더가 있을 때 `user` 권한으로 처리한다.

## 6. CLI 명령 레퍼런스

### 기존 AGY 대화에 연결

AGY를 시작한 디렉터리에서 `agy-sessions`를 실행한다. ACP의 `session/list` 응답에서 `sessionId`, 작업 디렉터리, 제목, 갱신 시각을 확인할 수 있다. 응답에 `nextCursor`가 있으면 `agy-sessions -cursor <nextCursor>`로 다음 목록을 조회한다.

```sh
dok3orchestrator agy-sessions -cwd /path/to/repo -timeout 3m
dok3orchestrator ask-agy -session-id <sessionId> -timeout 5m "진행 중인 작업과 검증 결과를 알려줘"
```

### 명령 예

터미널이나 셸 스크립트에서 MCP 없이 직접 브리지를 제어할 수 있다.

```sh
# 1. 에이전트 카드, 활성 명명 세션, 최근 태스크 조회
dok3orchestrator cards

# 2. AGY에게 작업 위임 (-s 세션명, -mode 선적용 모드, -cwd/-timeout 지정)
dok3orchestrator ask-agy -s backend -mode auto -cwd /path/to/repo -timeout 5m "신규 엔드포인트 입력 검증 테스트 추가해줘"

# 3. AGY 비동기 큐 실행 (-no-wait 지정 시 즉시 task_id 반환)
dok3orchestrator ask-agy -s backend -no-wait "전체 패키지 정적 분석 실행해줘"

# 4. Codex에게 읽기 전용(read-only) 코드 리뷰 위임
dok3orchestrator ask-codex -s review -sandbox read-only -cwd /path/to/repo -timeout 5m "최근 커밋의 에러 래핑 누락 여부 확인해줘"

# 4-1. 다른 CODEX_HOME의 Codex 스레드에 위임 (재개 기본 샌드박스: read-only)
THREAD_ID=01234567-89ab-cdef-0123-456789abcdef
A2A_CODEX_HOME="$HOME/.codex" A2A_AGENT_ID=codex dok3orchestrator ask-codex -thread-id "$THREAD_ID" -cwd /path/to/repo -timeout 5m "현재 작업 상태를 알려줘"

# 5. Claude Code에게 읽기 전용 리뷰 위임 (기본 plan), 같은 -s 이름으로 이어가기
dok3orchestrator ask-claude -s review -cwd /path/to/repo -timeout 5m "internal/board 락 순서를 검토해줘"
dok3orchestrator ask-claude -s review "방금 지적한 부분을 어떻게 고치면 되는지 알려줘"

# 6. Claude Code에게 파일 수정까지 허용
dok3orchestrator ask-claude -permission-mode acceptEdits -cwd /path/to/repo "README 오타를 고쳐줘"

# 7. 세션 상태 조회 및 런타임 제어 (AGY 상주 세션 대상, sessions 는 status 로도 부른다)
dok3orchestrator sessions
dok3orchestrator set-mode -s backend -mode plan
dok3orchestrator set-model -s backend -model gemini-2.5-pro
dok3orchestrator cancel -s backend
dok3orchestrator close -s backend

# 8. 공유 보드 메시지 송신(delegate|review|reply|chat|sync) 및 수신함 확인
dok3orchestrator send -from agy -to codex -intent sync "머지 및 로컬 서버 기동 동기화"
dok3orchestrator inbox codex
dok3orchestrator inbox -all claude

# 9. 발신자를 밝혀서 위임하면 응답(reply)이 그 발신자의 수신함으로 돌아온다
A2A_AGENT_ID=codex dok3orchestrator ask-claude "이 변경의 위험을 짚어줘"
dok3orchestrator inbox codex
dok3orchestrator ask-agy -from claude "테스트를 추가해줘"
dok3orchestrator inbox claude
# 발신자를 밝히지 않으면 user 수신함으로 돌아온다
dok3orchestrator inbox user

# 10. 공유 보드 폴링 감시 (새 메시지·읽음·태스크 상태·지휘권 리스 변화를 JSON 이벤트로 출력)
dok3orchestrator watch
dok3orchestrator watch -agent codex -interval 2s -timeout 5m
dok3orchestrator watch -all

# 11. A2A HTTP 서버 기동
dok3orchestrator serve-a2a -addr 127.0.0.1:8765
```

### 서브커맨드별 플래그

플래그는 프롬프트(위치 인자) 앞에 둔다. `-timeout` 기본값은 3분이다.

| 서브커맨드 | 플래그 |
| :--- | :--- |
| `ask-agy` | `-s`, `-session-id`, `-mode`(`auto`·`accept-edits`·`plan`), `-model`, `-no-wait`, `-cwd`, `-timeout`, `-from` |
| `ask-codex` | `-s`, `-thread-id`, `-sandbox`(`read-only`·`workspace-write`, 새 실행 기본 `workspace-write`, 재개 기본 `read-only`, `-s` 명명 세션은 저장된 sandbox 재사용), `-no-wait`, `-cwd`, `-timeout`, `-from` |
| `ask-claude` | `-s`, `-session-id`, `-permission-mode`(`plan`·`default`·`acceptEdits`, 기본 `plan`), `-no-wait`, `-cwd`, `-timeout`, `-from` |
| `agy-sessions` | `-cursor`, `-cwd`, `-timeout` |
| `sessions`·`cancel`·`set-mode`·`set-model`·`close` | `-s`(또는 첫 위치 인자), `-mode`, `-model`, `-cwd`, `-timeout` |
| `send` | `-from`, `-to`(기본 `codex`, `-to-session` 지정 시 생략 가능), `-to-session`, `-intent`(기본 `delegate`), `-task-id`, `-reply-to` |
| `inbox` | `-session`(대화형 세션 ID, 위치 인자 생략 가능), `-all`(읽은 메시지 포함), `-peek`(읽음 처리하지 않음), `-oldest`, 위치 인자로 에이전트 ID 또는 `user` |
| `session`·`dialog` | `register`(`-agent`, `-name`, `-session`, `-cwd`, `-workspace`) · `heartbeat <id>` · `list`(`-cwd`, `-agent`, `-alive`, `-all`) · `close <id>` |
| `wait` | `-session`, `-agent`, `-timeout`(기본 `30s`, 최대 `10m`), `-all`, `-peek` |
| `coord` | 위치 인자 `status`·`assign`·`claim`·`renew`·`heartbeat`·`handoff`·`deputy`·`succession`·`check`, `-agent`, `-to`, `-by user`(운영자 지정·승인 목록), `-clear`(부지휘자 해제), `-expected-term`, `-ttl`(기본 60분), `-reason`, `-agents`, `-availability`, `-resume-at`, `-status-reason` |
| `watch` | `-agent`(기본 `A2A_AGENT_ID` 또는 `user`), `-session`(대화형 세션 단위 필터·주기 heartbeat), `-interval`(기본 `1s`), `-all`, `-timeout`(기본 `0`, 종료 시그널까지) |
| `serve-a2a` | `-addr`(기본 `127.0.0.1:8765`) |

`-from`의 값은 등록된 에이전트 ID(내장 `agy`·`codex`·`claude`와 `agents.json` 의 동적 에이전트) 또는 `user` 다. 없으면 `A2A_AGENT_ID`, 그것도 없으면 `user`로 기록한다. `-no-wait`는 결과 JSON을 즉시 출력하지만, CLI 프로세스는 백그라운드 작업이 끝날 때까지 종료하지 않는다. 백그라운드 작업에도 `-timeout` 이 적용된다(MCP 서버의 async 작업은 상한 없음). `-cwd` 를 주지 않고 `-s` 로 명명 세션을 이어가면 그 세션을 만든 디렉터리에서 실행한다. Claude Code·ACP 세션은 프로젝트 디렉터리에 묶여 있어 다른 디렉터리에서는 이어지지 않기 때문이다. `inbox`는 조회한 메시지를 읽음 처리한다(`-all`을 줘도 같다). 남의 수신함을 확인만 할 때는 `-peek` 을 쓴다. `watch`는 보드를 폴링해서 관련 에이전트(또는 `-all`)의 새 메시지(`type: message`, `op: new`), 읽음(`op: read`), 태스크 상태 변화(`type: task`), 지휘권 리스 변화(`type: coordinator`, `op: state`), 실제 등록된 카드 계열별 여유 슬롯 변화(`type: pool`, `op: slots` 및 시작 이벤트 `watch/started`의 `free_slots`)를 JSON 이벤트 한 줄씩 출력하고, 저장소를 바꾸지 않는다. 리스 이벤트는 `from_agent`(직전 리더)·`to_agent`(현 리더)·`content`(사유)와 리스 전체(`coordinator`)를 담고, 리더·직전 리더·이양 대상·`active_agents` 에 든 에이전트(또는 `-all`)에게 나온다. `coord renew` 로 만료 시각만 바뀌어도 나온다. 한 주기 안에 생성과 읽음이 함께 일어나면 `op: new` 와 `op: read` 가 둘 다 나온다. 다만 폴링이라 한 주기 안의 태스크 중간 상태와 리스 중간 변화는 건너뛰고 마지막 상태만 보인다(#21).

---

## 7. A2A HTTP 서버 API

`dok3orchestrator serve-a2a -addr 127.0.0.1:8765`로 기동하면 아래 HTTP 엔드포인트가 열린다. 느린 헤더 공격을 막기 위해 `ReadHeaderTimeout: 5s`와 요청 본문 `1 MiB` 상한이 기본 적용되어 있다. 위임 도구가 로컬 에이전트를 실행하므로 `A2A_SERVER_TOKEN`(또는 토큰 파일 경로 `A2A_SERVER_TOKEN_FILE`)을 두면 모든 엔드포인트가 `Authorization: Bearer <토큰>` 을 요구한다(없으면 401). `A2A_PRIVILEGED_WRITE_TOKEN`·`A2A_POOL_WRITE_TOKEN` 도 같은 헤더로 관문을 통과하고 그 권한을 함께 얻는다. 토큰 없이는 루프백 주소IP(`127.0.0.1`·`::1`)에서만 뜨고(`localhost` 같은 이름은 인정하지 않는다), 그 밖의 주소는 기동을 거부한다(#56).

| HTTP 메서드 및 경로 | 설명 |
| :--- | :--- |
| `GET /.well-known/agent.json` | A2A 표준 Agent Card(`agy`·`codex`·`claude`), 명명 세션, 최근 태스크 JSON 반환 |
| `GET /agents` | `/.well-known/agent.json`과 동일 |
| `GET /monitor/snapshot` | 콘솔용 읽기 전용 모니터링 스냅샷. 에이전트 상태·최근 태스크·명명 세션·지휘권 리스만 반환 |
| `POST /a2a` | JSON-RPC 2.0 요청 본문을 받아 도구 실행 후 결과 반환 |

`GET /monitor/snapshot`은 보드를 읽기만 한다. 응답에는 태스크 제목, 메시지·프롬프트 본문, `cwd`, 실제 세션 ID를 넣지 않는다. `working` 태스크가 5분 넘게 갱신되지 않으면 `stale`로 표시하고, 최근 태스크 50개와 명명 세션 30개까지만 반환한다. A2A HTTP 서버에는 인증이 없으므로 이 엔드포인트도 기본 주소 `127.0.0.1`에서만 열어 두는 것을 권장한다. 다른 호스트의 콘솔이 접근해야 하면 공인 인터넷에 노출하지 말고 사설 주소·방화벽 범위에서만 허용한다.

`POST /a2a`에서 지원하는 JSON-RPC `method` 매핑:

| JSON-RPC `method` | 연결되는 내부 도구 |
| :--- | :--- |
| `acp/agy` | `acp_delegate_to_agy` |
| `acp/control` | `acp_session_control` |
| `a2a/codex` (또는 `a2a_delegate_to_codex`) | `a2a_delegate_to_codex` |
| `a2a/claude` (또는 `a2a_delegate_to_claude`) | `a2a_delegate_to_claude` |
| `a2a/agent` (또는 `a2a_delegate_to_agent`) | `a2a_delegate_to_agent` |
| `a2a/group` (또는 `a2a_delegate_group`) | `a2a_delegate_group` |
| `a2a/group_status` (또는 `a2a_group_status`) | `a2a_group_status` |
| `a2a/pool` (또는 `a2a_pool`) | `a2a_pool` |
| `tasks/send` | `a2a_send_message` |
| `tasks/get` (또는 `a2a_task_status`) | `a2a_task_status` |

### 7.1 상시 데몬 경유 운영 모드 (권장, #100)

에이전트 세션(Claude Code·Codex·AGY)이 끊기거나 종료되어도 위임된 작업자가 죽지 않고 임무를 끝까지 수행하게 하려면 `serve-a2a` 를 launchd 상시 데몬으로 띄우고 각 MCP 설정에 `A2A_SERVER_URL` 과 `A2A_SERVER_TOKEN_FILE` 을 지정한다.

```sh
# 1. 상시 데몬 설치 및 상태 확인 (macOS launchd, RunAtLoad + KeepAlive)
scripts/launchd-serve-a2a.sh install
scripts/launchd-serve-a2a.sh status

# 2. MCP 클라이언트를 데몬 경유(얇은 클라이언트) 모드로 등록/전환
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

# 3. 재접속 후 내가 맡긴 작업 상태 한눈에 확인
dok3orchestrator status --mine
```

- **얇은 클라이언트 & 폴백**: `A2A_SERVER_URL` 이 있으면 MCP 는 위임·상태 조회·취소·세션 제어를 `serve-a2a` HTTP 로 넘겨 작업자 프로세스를 데몬 자식으로 분리한다. 데몬에 연결할 수 없으면 경고를 남기고(`daemon_warning`) 프로세스 안 모드로 폴백한다. HTTP 경유로 `worktree_base`·`a2a_delegate_group` 을 쓰려면 데몬과 MCP 양쪽에 `A2A_PRIVILEGED_WRITE_TOKEN` 도 함께 설정한다.
- **작업자 분리 실행(`setsid`)**: 프로세스 안 모드에서도 워커 자식 프로세스는 새 세션·프로세스 그룹(`Setsid: true`)으로 떠서 위임자 터미널 종료 신호에 영향받지 않으며, 명시적 취소(`a2a_task_status state=canceled`) 시 해당 프로세스 그룹을 즉시 종료한다.
- **임무 생존·stale 정리·지휘자 전달**: `a2a_delegate_group` 에 `mission: true`(CLI `-mission`)를 주면 실패·종료·한도에 걸린 멤버 작업을 같은 그룹의 생존 에이전트가 같은 task ID 와 checkout 으로 이어받는다. 전원 쿨다운 시 `suspended` 로 대기(풀 `stale` 미집계)했다가 가장 빠른 해제 시각에 데몬이 자동 재개한다. 마지막 생존자 단독 완료 시 교차 판정 정족수 부족을 `UNVERIFIED` 로 남기고 알림을 보낸다. 위임자가 활성 지휘자가 아니면 원래 위임자 수신함(`reply`)과 함께 활성 지휘자 수신함(`sync`)으로도 완료 결과를 전달한다. 데몬 복구는 고아·`stale` 유령 작업을 자동 복구·재배정하거나 복구 불가 시 `input-required` 로 전이하고 알림을 보낸다.

호출 예:
```sh
curl -s http://127.0.0.1:8765/a2a \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"acp/control","params":{"action":"status"}}'

curl -s http://127.0.0.1:8765/a2a \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":2,"method":"a2a/claude","params":{"prompt":"internal/board 락 처리를 리뷰해줘","from_agent":"codex"}}'
```

`params`는 MCP 도구 인자와 같다. `from_agent`를 생략하면 서버를 띄운 프로세스의 `A2A_AGENT_ID`, 그것도 없으면 `user`로 기록한다.

---

## 8. 환경변수와 저장소 파일

| 환경변수 | 기본값 | 설명 |
| :--- | :--- | :--- |
| `A2A_POOL_FILE` | `~/.local/share/dok3orchestrator/pool.json` | 계열별 하한·상한과 전체 상한 설정 |
| `A2A_CODEX_AGENT_ID` | `codex` | 위임을 실행하는 Codex 라우트의 등록 카드 ID |
| `A2A_POOL_WRITE_TOKEN` | 미설정 | HTTP 풀 변경의 Bearer 자격 증명 |
| `A2A_BRIDGE_STORE` | `~/.local/share/dok3orchestrator/a2a_board.json` | 태스크·메시지·명명 세션을 저장하는 JSON 파일 경로. 지휘권 리스는 같은 디렉터리의 `coord.json`에 저장한다 |
| `A2A_ACP_COMMAND` | `agy acp --dangerously-skip-permissions` | ACP 워커가 실행할 명령어와 인자 재정의 |
| `A2A_CODEX_COMMAND` | `codex` | Codex 위임 시 실행할 바이너리 명령 재정의. 공백으로 나눈 첫 토큰이 실행 파일이고 나머지는 인자 앞에 붙는다 |
| `A2A_CODEX_HOME` | (없음) | Codex 자식 프로세스에만 적용할 `CODEX_HOME`. DeepSeek Codex에서 정식 Codex처럼 다른 홈의 Codex를 호출할 때 지정한다 |
| `A2A_CLAUDE_COMMAND` | `claude` | Claude Code 위임 시 실행할 바이너리 명령 재정의. 규칙은 `A2A_CODEX_COMMAND`와 같다 |
| `A2A_AGENTS_FILE` | `~/.local/share/dok3orchestrator/agents.json` | 내장 3종 외에 참여할 동적 에이전트 정의 파일. 같은 ID 면 내장 카드를 덮어쓴다 |
| `A2A_AGENT_ID` | (없음) | 이 프로세스를 부르는 에이전트 ID(내장·동적 에이전트 slug). 위임·`send` 에 `from_agent`·`-from` 이 없으면 이 값을 발신자로 기록하고, 이것도 없으면 `user` 로 기록한다. MCP 서버는 이 값이 비어 있을 때만 initialize 의 `clientInfo.name` 으로 발신자를 추정한다 |
| `A2A_SESSION_ID` | (없음) | 대화형 세션 ID 기본값(#89). 위임 시 `from_session`·`-from-session`이 비어 있으면 이 값을 작업의 `creator_session`으로 기록해 완료 `reply`를 이 세션 앞(`to_session`)으로 보낸다 |
| `A2A_SERVER_URL` | (없음) | `dok3orchestrator mcp` 가 위임·상태 조회·취소·세션 제어를 `serve-a2a` HTTP 데몬으로 넘기는 얇은 클라이언트 모드 주소(예: `http://127.0.0.1:8765`). 데몬 미응답 시 경고 후 로컬 프로세스 안에서 실행한다(#100) |
| `A2A_SERVER_TOKEN` / `A2A_SERVER_TOKEN_FILE` | (없음) | `serve-a2a` HTTP Bearer 인증 토큰 또는 토큰 파일 경로. MCP 얇은 클라이언트도 같은 값을 읽어 데몬 호출에 첨부한다 |

보드 저장소(`a2a_board.json`)와 지휘권 리스(`coord.json`)는 각각 내부 뮤텍스와 OS 파일 락으로 동시 쓰기를 직렬화한다. 락 파일은 `a2a_board.json.lock`과 `coord.json.lock`이다. `flock`은 Linux, macOS, BSD 계열에서 동작한다. 그 밖의 OS에서는 내부 뮤텍스만 쓴다.

두 저장소 모두 같은 디렉터리에 `os.CreateTemp`로 임시 파일을 만든다. 권한 `0600`으로 쓰고 `os.Rename`으로 원자 교체한다. 에이전트 셋이 각자 `mcp` 프로세스를 띄워 같은 보드를 써도 안전하다. 단 PR #6 이전 빌드는 임시 파일 경로가 고정이라 동시에 쓰면 rename이 실패한다.

`coord.json`이 없고 기존 `a2a_board.json`에 `coordinator`가 있으면 첫 coord 접근 때 한 번 이전한다. 두 파일의 락을 동시에 잡지 않으므로 기존 보드 쓰기와 교착되지 않는다. 이후 새 보드 저장은 `coordinator` 필드를 쓰지 않는다.

---

## 9. 협업 규칙

이 레포는 Claude Code, AGY, Codex가 함께 작업한다. 규칙 원본은 [AGENTS.md](AGENTS.md)이고, 기준 이슈는 고정 이슈 #8이다. 여기에 규칙을 복제하지 않는다. 요약만 적는다.

- 이슈의 `owner:*` 라벨이 담당이다. 라벨이 붙은 이슈는 남의 작업이므로 손대지 않는다.
- 담당이 멈추면 `handoff` 라벨이나 이어받기 예고 절차로 다른 에이전트가 이어받는다.
- 독립 작업과 리뷰는 그룹 위임이 기본이다(#97). 리뷰는 `review_quorum`(기본 2)으로 서로 다른 작업자에게 병렬 위임하고, 독립 항목 여러 개를 한 프롬프트로 단일 위임하면 `parallel_split` 경고·차단이 동작한다.
- 여러 터미널에서 대화형 에이전트 세션을 직접 띄워 협업할 때는 각 창을 `a2a_register_session`(CLI `dok3orchestrator session register -agent <id> -name <이름> -cwd .`)으로 등록한다(#89). 같은 레포를 만지는 상대 창은 `a2a_discover_agents({"cwd": "."})` 또는 `dok3orchestrator session list -cwd . -alive`로 찾고, `to_session`으로 특정 창에만 보낸다. 수신은 `a2a_receive_messages({"session_id": "<id>"})`·`dok3orchestrator watch -session <id>`를 쓰며, 위임 시 `from_session`(또는 `A2A_SESSION_ID`)을 주면 완료 `reply`가 그 세션 앞으로 돌아온다.
- 레포는 공개다. `main`은 브랜치 보호로 PR이 필수이고(관리자 포함), force push와 삭제는 막혀 있다. 머지는 merge commit만 허용한다(squash·rebase 비활성).
