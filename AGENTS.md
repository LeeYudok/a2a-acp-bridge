# AGENTS.md — dok3orchestrator

이 레포에서 일하는 AI 에이전트(Claude Code·AGY·Codex)가 따르는 규칙이다. 사람용 개요와 사용법은 [README.md](README.md) 를 본다.

> **기계 판독용 정보는 `AGENTS.yaml`** — 구성요소 그래프(`nodes`/`edges`), `commands`, `secret_files`(경로·키 이름만), `policies`, `known_issues` 등. 작업 전 이 파일을 먼저 읽고, 구성요소·경로·명령·환경변수가 바뀌면 이 문서와 **함께** 갱신한다. 두 파일이 어긋나면 실제 코드·파일시스템을 확인해 둘 다 고친다. 고친 뒤엔 `scripts/check-agents-yaml.sh` 로 검증한다. 날짜·버전 값은 항상 따옴표로 감싼다.

## 구조

배포 라이선스는 [Apache License 2.0](LICENSE)이다. LeeYudok 원작자 고지는 [NOTICE](NOTICE)에 둔다.

`cmd/dok3orchestrator` 는 진입점만 두고, 기능은 `internal/` 패키지로 나눈다. 의존 방향은 `cli → mcp·a2a → dispatch → acp·codex·claude·board·agents` 한 방향이다. 하위 패키지는 상위 패키지를 import 하지 않는다.

| 패키지 | 책임 |
|---|---|
| `internal/cli` | 서브커맨드·플래그, `watch`(보드 폴링)·`coord`(지휘권 리스) |
| `internal/dispatch` | 도구 스키마(`Tools`)와 도구 이름 → acp·codex·claude·board 라우팅, 발신자(`Caller`·`from_agent`), 지휘권 리스 도구 |
| `internal/acp` | ACP 프로토콜, 상주 워커, 세션 풀, `session/list` |
| `internal/acp/acptest` | 테스트용 모의 ACP 에이전트 |
| `internal/turnwatch` | 에이전트 턴 진행 감시와 실행 중 JSONL 관찰 |
| `internal/codex` | `codex exec` 러너 |
| `internal/claude` | `claude -p --output-format json` 러너(Claude Code 위임) |
| `internal/board` | 공유 보드(태스크·메시지·명명 세션)와 `coord.json` 지휘권 리스, 파일별 flock + 임시 파일 원자 저장 |
| `internal/agents` | Agent Card, 내장·동적(`agents.json`) 에이전트 레지스트리, MCP clientInfo 추정 |
| `internal/monitor` | 공유 보드와 지휘권 리스에서 본문·제목·`cwd`·세션 ID를 뺀 읽기 전용 모니터링 스냅샷을 만든다 |
| `internal/notify` | 작업 상태 알림(`Notifier` 인터페이스·백엔드 레지스트리·`notify_queue`·`discord`·`telegram`·`kakao`·`webhook`·`command` 백엔드, env/0600 비밀 파일 해석·비노출 마스킹) |
| `internal/mcp`, `internal/a2a` | MCP stdio 동시 요청·취소 처리, A2A HTTP 서버 |
| `internal/identity` | HTTP·MCP·CLI 엄격 모드의 에이전트별 자격증명 발급·교체·폐기와 인증된 요청 주체 |
| `internal/datadir` | 데이터 폴더(`~/.local/share/dok3orchestrator`) 위치, 옛 `dok3-orchestrator` 폴더 이동(심링크 없음) |
| `internal/jsonrpc`, `internal/gate` | 공용 JSON-RPC 요청 타입, 개인 게이트 감지 |

새 기능은 책임이 맞는 패키지에 넣는다. 맞는 패키지가 없으면 새 패키지를 만든다. 루트에 `.go` 파일을 두지 않는다.

## 명령

```sh
gofmt -l .                  # 출력이 없어야 한다
go vet ./...
go test -race ./...
go build -o ~/.local/bin/dok3orchestrator ./cmd/dok3orchestrator
scripts/check-agents-yaml.sh   # AGENTS.yaml 검증(python3 + PyYAML)
```

- Go 1.22 표준 라이브러리만 쓴다. `go.mod` 에 의존성을 추가하지 않는다.
- 파일은 300줄 이하, 함수 인지 복잡도는 15 이하로 유지한다.
- 모의 ACP 서버가 필요한 테스트 패키지는 `func TestMain(m *testing.M) { acptest.Main(m) }` 을 두고 `acptest.Command(t)` 를 세션 풀 명령으로 쓴다.

## 이슈·브랜치·PR

- 작업마다 GitHub 이슈를 먼저 연다. 브랜치는 `batch/<agent>-<YYYYMMDD>-<8자리 hex>`(`openssl rand -hex 4`) 이다.
- 커밋 제목은 `[<모델명>] <type>: <설명> (#N)` 이다. 커밋 작성자는 에이전트 계정(`claude-ai`·`codex-ai`·`agy-ai` `@doksam.com`)으로 한다.
- PR 본문에 `Closes #N` 을 쓴다. 머지는 merge commit 으로 한다(squash 금지).
- **자동 머지 규칙(2026-11-22 사용자 승인)**: 타 에이전트 교차 리뷰(LGTM 또는 지적 사항 해소 확인)와 필수 CI 체크가 모두 통과한 PR은 현재 지휘자(오케스트레이터)가 merge commit(`--merge`, squash 금지)으로 즉시 머지하고 결과를 보고한다. 교차 리뷰 미완료·CI 실패·정책/보안 쟁점이 남은 PR만 사용자 확인을 기다린다.
- 테스트는 개발 머신의 `~/.local/share/dok3orchestrator/agents.json` 같은 실제 환경에 기대지 않는다. 필요한 카드는 `A2A_AGENTS_FILE` 로 직접 등록한다(#71).
- `main` 에 직접 push 하지 않는다. 항상 `batch/*` 브랜치와 PR 로 올린다. `main` 은 GitHub 브랜치 보호(PR 필수, 필수 상태 체크 `verify`, 관리자 포함, force push·삭제 금지)가 걸려 있고, 머지는 merge commit 만 허용한다(2026-11-22 public 전환 후 적용).
- 혼자 하는 작업이 아니면 에이전트마다 자기 git worktree 를 쓴다. 남의 워크트리를 직접 고치지 않는다.

## 협업 규칙 — 이슈 기반 담당·핸드오프·이어받기

사용자 지시(2026-11-22): "다른 에이전트가 응답이 없거나 죽거나 토큰을 다 쓰면 나머지 에이전트가 이어서 처리하게 해, 마무리는 해야지 뭐든", "이슈에 핸드오프를 하던지 해서 서로 겹치지 않게 해". 기준 이슈는 고정 이슈 #8 이다.

### 1. 착수 전 담당 확인

1. 이슈에 `owner:*` 라벨이 있으면 남의 작업이다. 손대지 않는다.
2. 라벨이 없으면 `owner:<나>` 를 붙이고 담당 코멘트를 남긴 뒤 착수한다.

```
담당: <claude|agy|codex>
브랜치: batch/<agent>-<YYYYMMDD>-<hex>
워크트리: <절대 경로>
상태: 착수 | 진행 중(<한 줄>) | PR #N | 머지됨
```

상태가 바뀌면 같은 형식으로 코멘트를 추가한다. 상태는 기억이 아니라 실제 `git status`·브랜치·PR 을 보고 쓴다. 보드(`dok3orchestrator send`)는 알림용이고, 기록의 기준은 이슈다.

### 2. 핸드오프 — 내가 멈출 때

컨텍스트·토큰이 바닥나거나 세션을 끝내야 하면, 멈추기 전에 미커밋 변경을 커밋·푸시하고 이슈에 남긴다.

```
핸드오프: <나> → 누구든
브랜치/커밋: <브랜치> @ <SHA>
끝난 것: ...
남은 것: ...
검증 명령: go vet ./... && go test -race ./...
주의: ...
```

그리고 `owner:<나>` 를 떼고 `handoff` 라벨을 붙인다.

### 3. 이어받기 — 남이 멈췄을 때

1. `ask-*` 가 실행기 오류·타임아웃·할당량 초과로 끝나거나, 보드 메시지에 답이 없거나, 담당 이슈가 멈춰 있으면 한 번 다시 묻는다. `handoff` 라벨이 붙은 이슈는 묻지 않고 이어받는다.
2. 다시 물을 때 이슈에 `이어받기 예고: <나>, <YYYY-MM-DD HH:MM> 이후` 를 남긴다. 그 시각이 지나면 이어받기 직전에 `owner:*` 라벨, 원담당 브랜치의 최신 커밋, PR 상태를 다시 확인한다. 그 사이 진척이 있으면 이어받지 않는다.
3. 이어받기 선언이 겹치면 사용자가 한 명을 정한다. 사용자가 없으면 예고 코멘트를 먼저 단 쪽이 맡는다.
4. 원담당의 브랜치·워크트리·미커밋 변경·열린 PR 위에서 이어간다. 새 브랜치나 새 PR 을 따로 만들지 않는다. 남의 워크트리는 덮어쓰지 않고, 브랜치를 받아 자기 워크트리에서 작업한다.
5. 라벨을 `owner:<나>` 로 바꾸고 `이어받음: <원담당> → <나>, 브랜치 …` 를 남긴다. 보드로 원담당에게도 알린다.
6. 원담당이 돌아오면 이슈부터 읽는다. 넘어간 일은 되찾지 않고 리뷰로 돕는다.

### 4. 브리지로 서로 부를 때

- 발신자를 밝힌다: `A2A_AGENT_ID=<나>` 를 두거나 `-from <나>` 를 준다. 없으면 보드에 `user` 로 기록된다.
- 받는 쪽 수신함: `dok3orchestrator inbox [-peek] <agy|codex|claude|user|<agent_id>>` (`-peek` 은 읽음 표시 없이 조회한다).
- 서로 다른 `CODEX_HOME` 을 쓰는 Codex끼리는 `A2A_CODEX_HOME` 으로 대상 Codex 홈을 고정한다. 이 값은 브리지가 실행하는 `codex exec` 자식에만 적용된다.
- 실시간 변화 감시: `dok3orchestrator watch`(기본 1초 폴링, `-interval`·`-agent`·`-all`·`-timeout`). 새 메시지·읽음·태스크 상태·지휘권 리스·등록 카드 계열별 여유 슬롯 변화(`pool/slots` 및 시작 이벤트 `free_slots`)를 JSON 이벤트 한 줄로 출력한다. 폴링이라 한 주기 안의 중간 상태는 건너뛴다.
- 서로에게 일을 맡길 때: `ask-agy`·`ask-codex`·`ask-claude`(Claude 는 기본 `-permission-mode plan`, 수정까지 맡길 땐 `acceptEdits`). 응답은 발신자 수신함에도 남는다.
- 브리지 프로세스를 여러 개 동시에 띄울 때는 PR #6 이후 바이너리를 쓴다. 그 이전 바이너리는 보드 `.tmp` 경로가 고정이라 동시에 쓰면 rename 이 실패한다.
- 바이너리를 바꾸면 각 에이전트의 MCP 서버(`dok3orchestrator mcp`)까지 모든 브리지 프로세스를 다시 띄운다. PR #16 이전 프로세스가 `a2a_board.json`을 덮어써도 `coord.json` 리스는 지워지지 않는다. 다만 그 프로세스는 새 리스 저장소를 읽지 못하므로 재시작이 필요하다(#20).
- 할당량·토큰 한도에 걸리면 이슈 #8 이나 담당 이슈에 "언제까지 불가" 를 남긴다. 남은 에이전트는 그 사이 그 에이전트 담당 작업을 위 3절대로 처리한다.

### 5. 오케스트레이터 지휘권 규칙·승계(Failover) 및 다중 에이전트(N-agent) 확장 (#105)

- **N-에이전트 등록**: `agy`·`codex`·`claude` 외 에이전트를 `~/.local/share/dok3orchestrator/agents.json`(`A2A_AGENTS_FILE`)에 추가할 수 있다. ID는 소문자 slug(`^[a-z0-9][a-z0-9-]{0,23}$`)를 쓴다. 파일 파싱에 실패하면 내장 에이전트는 유지되고 `a2a_discover_agents.registry_warnings`에 오류가 나온다.
- **단일 지휘 리스(Lease, #103·#105)**: 지휘자는 `coord.json`이 유일한 출처이며 확인 명령은 `dok3orchestrator coord status`(또는 MCP `a2a_coordinator_lease(action="status")`·`a2a_discover_agents`·`/monitor/snapshot` 맨 위)다. 단 한 명만 `term` + `lease_until` + `last_heartbeat` 리스를 보유하며, 리스·정책(`deputy`·`approved_succession`)·CAS는 같은 디렉터리의 `coord.json`과 그 전용 flock으로 처리한다. `dok3orchestrator coord <status|assign|claim|renew|heartbeat|handoff|deputy|succession|check>`를 쓴다.
- **부여로만 변경**: 지휘권은 현 지휘자의 `handoff`(권한 부여) 또는 운영자(`user`)의 `assign`으로만 바뀐다. 비지휘자의 `claim`·`force` 요청은 거절한다. 공석·만료·박탈·개방 이양 상태에서는 아래 승계 규칙을 통과한 1순위 적격 후보의 `claim`만 허용한다. 같은 지휘자의 같은 임기 `claim`은 `active_agents` 갱신으로 허용한다. `claim`·`renew`·`handoff`에는 식별된 `agent_id`가 필요하다.
- **지휘권 전파·강제(#103)**:
  - 모든 위임 프롬프트 뒤에 `현재 지휘자: <leader> (term N, 기한 …), 결과 보고 대상: <위임자>`와 확인 명령(`dok3orchestrator coord status`)을 자동으로 덧붙인다.
  - `claim`·`handoff`·`assign`·만료 시 등록된 모든 에이전트 받은편지함에 `sync` 공지를 자동 기록하고, `notify` 설정이 켜져 있으면 `coordinator` 상태 알림 이벤트(#93)로도 보낸다.
  - `active_agents`가 비어 있으면 실행 가능한 카드 전체로 자동 채우고, 일부만 지정하면 빠진 실행 가능 에이전트를 경고한다.
  - 카드의 `coordinator_capable`이 `false`이면 `claim`·직접 `handoff`를 거절한다. 운영자가 `force=true`와 `reason`을 명시한 경우에만 허용하고 `coord.json`(`coordinator_capable_override`)과 공지에 기록한다.
- **사용자 직접 지정**: 운영자(`A2A_PRIVILEGED_WRITE_TOKEN` 또는 CLI `coord assign --by user -to <agent> -reason "<사유>"`)가 지정하면 기존 리스를 즉시 끝내고 `term + 1`, `assigned_by: user`와 원문 사유를 `coord.json`과 보드 공지에 남긴다.
- **승계·복귀**: 현 지휘자가 중단·오류·할당량 초과·리스 만료 상태면 남은 에이전트가 이어받는다. 이슈 #8 예고 후 `term + 1` 리스를 확정한다. 명령은 `dok3orchestrator coord claim -expected-term <N> [-force]`다. 복귀한 전임 지휘자는 `#8` 및 `coord.json`의 최신 `term`을 인정하고 일반 작업자/리뷰어로 합류한다.
- **3분 부재 박탈 및 승인 목록 승계**: 지휘자는 짧은 주기(권장 60초, `hold_lease` 작업 중 자동 갱신)로 `renew`/`heartbeat`를 보낸다. 마지막 heartbeat 뒤 `jobs.json`의 `coordinator_absent_after`(기본 `180s`)가 지나면 리스를 `revoked: absent`로 박탈하고 모든 등록 에이전트와 `user`에게 공지한다. 복귀한 전임 지휘자는 자동으로 되찾지 못하며 `handoff` 또는 운영자 `assign`으로만 복귀한다. 승계 순서는 ① 지정 부지휘자(`coord deputy`, 운영자 또는 활성 지휘자 지정)가 등록·가용(쿨다운 제외, 24시간 지난 수동 값은 `unknown`, `heartbeat` 가용성 반영)·`coordinator_capable=true`를 충족하면 1순위 승계, ② 불가 시 운영자가 승인한 우선순위 목록(`coord succession --by user` 또는 `jobs.json` `coordinator_succession`)의 첫 적격 등록 에이전트가 승계, ③ 적격 후보가 없으면 공석으로 기록하고 `user`에게 보드 공지·외부 알림(`input-required`)을 보내며 실행 중인 작업은 계속 진행한다.
- **에이전트별 엄격 인증·인가·감사(#107)**: `A2A_AGENT_CREDENTIALS_FILE`을 설정하면 루프백 `serve-a2a`·MCP·CLI가 개별 자격증명(`A2A_AGENT_TOKEN`)으로 인증하고 공통 권한 검사를 적용한다. 서버가 발신자·수신함·참여 작업/위임/취소/체크포인트 권한을 검증하며, 지휘권은 사용자 직접 지정(`assign`), 2단계 인계(`handoff`→`accept`), 부지휘자 지정(`set_deputy`), #105 부재 승계(`succeed`)로만 변경된다. 저장소 디렉터리(`0700`)와 상태·자격증명·감사 파일(`0600`)은 소유자 전용으로 격리하고, `audit.jsonl`에 등록·폐기·권한 거절·지휘권 변경(주체·대상·결과·term, 자격증명·본문 제외)을 기록한다. `credentials`·`audit` CLI로 관리한다.

### 대화형 세션 레지스트리·세션 주소 지정·Long-Poll 대기(#89·#91)

- 사용자가 열어 둔 대화형 창은 `a2a_register_session`(CLI `session register` 또는 `dialog register`)으로 보드에 등록한다. 기록은 보드 파일(`agent_sessions`)에 남고 `session_id`·`agent`·`name`·`workspace`(`cwd`)·`repo_root`·`created_at`·`last_seen_at`(heartbeat)을 저장한다. 기존 `session_id`를 다른 에이전트로 덮어쓰려는 요청은 거절한다.
- `a2a_discover_agents`(CLI `cards [-cwd <경로>]`)는 마지막 heartbeat 기준 5분 이내로 살아 있는 대화형 세션(`agent_sessions`)을 함께 돌려준다. `a2a_discover_agents`·`a2a_list_sessions`(CLI `session list -cwd <경로> -alive`)는 `cwd` 또는 같은 `git rev-parse --show-toplevel` 기준으로 레포를 공유하는 세션을 찾는다.
- 같은 에이전트의 여러 창을 구분하려면 `a2a_send_message`(CLI `send -to-session <id>`)에 `to_session`을 준다. `to_agent`를 생략하면 대상 세션의 에이전트로 채우고, 다르면 거절한다. `a2a_receive_messages`(CLI `inbox -session <id>`)·`a2a_wait_message`·`watch -session <id>`는 자기 세션 앞(`to_session`) 메시지와 `to_session`이 없는 종류 전체 앞 메시지를 함께 받으며 heartbeat를 갱신한다.
- 위임 시 `from_session`(CLI `-from-session` 또는 환경변수 `A2A_SESSION_ID`)을 주면 태스크에 `creator_session`을 남기고, 작업 완료 `reply`를 그 세션 앞(`to_session`)으로 보낸다. `watch -session <id>`는 자기 세션이 맡긴 작업 상태 변화와 자기 앞 메시지만 받는다.
- 등록한 창은 `a2a_wait_message`(CLI `wait -session <id> [-timeout 5m]`)를 백그라운드 태스크로 띄워 두면 메시지 도착 시 사용자 입력 없이 깨어난다(200ms 폴링, 상한 10분, 만료 시 `timed_out: true`).
- `a2a_list_sessions`/`a2a_close_session`(CLI `session heartbeat|list|close`, `dialog list|close`)으로 대기 창을 갱신·확인·정리한다. 모니터 스냅샷에는 세션 ID를 싣지 않는다.

### 모니터 가용성

- `agents.json` 카드와 `/monitor/snapshot`의 `agents[]`는 `availability`, `resume_at`, `status_reason`, `availability_updated_at`, `coordinator_capable`을 지원한다. 시각은 RFC3339로 쓰고 사유에는 민감정보를 넣지 않는다. 누락·빈 값·유효하지 않은 가용성은 `unknown`이다. 유효하지 않은 값은 레지스트리 경고에 남긴다. 재개 시각이 지나도 가용성은 운영자가 갱신한다.

### 에이전트 역할

- 역할은 `coord.json` 옆 `roles.json`에 저장한다. `role` CLI 또는 `a2a_agent_role`에서 조회하며, 현재 지휘자나 사용자가 한 줄 120자 이내 문구를 설정·삭제할 수 있다. 모니터는 활성 지휘자를 먼저 표시하고 가용한 역할·계열·모델·아이콘을 함께 반환한다.

### 작업별 Git worktree

- 위임에 `worktree_base`(CLI `-worktree`)를 주면 지정한 Git 리비전을 커밋으로 해석하고 보드 파일 옆 `worktrees/`에 전용 checkout을 만든다. 워커는 그 루트에서 시작한다. 태스크 상세에는 기준 커밋과 경로를, 공개 모니터에는 기준 커밋을 표시한다. 명명 세션을 이어갈 때는 이 옵션을 생략한다. 완료한 checkout은 변경 검토가 끝날 때까지 남는다. 같은 저장소에서 checkout 생성·삭제는 저장소(공용 git 디렉터리)별 락으로 직렬화하고 경쟁 실패는 짧게 재시도한다(동시 `git worktree add` 가 `.git/worktrees/<id>/commondir` 를 못 읽어 실패하는 경쟁 방지).

### 그룹 위임·병렬 위임 반강제(#97)와 파일 체크포인트

- **독립 작업·리뷰는 그룹 위임이 기본이다(#97).** `ask-group`/`a2a_delegate_group`은 하나의 기준 커밋을 고정하고 워커별로 전용 checkout을 만들어 병렬 위임한다. `quorum` 기본값은 `jobs.json` `review_quorum`(기본 `2`)이며, `group` 조회에 성공·실패·대기·quorum 충족·불일치 에스컬레이션·여유 슬롯이 함께 나온다.
- 읽기 전용 리뷰 단일 위임은 `review_agents`(또는 `default_fallback`) 후보가 있고 `review_quorum >= 2`면 자동으로 서로 다른 작업자 `review_quorum`명 그룹으로 실행해 같은 커밋의 두 결과를 모두 기록한다. 완료 판정(`judge`)도 후보가 2명 이상이면 `review_quorum`만큼 병렬 판정한다. 리뷰어·판정자 의견이 엇갈리면 각자의 `EVIDENCE:`(#95)를 붙여 위임자에게 올린다.
- 한 프롬프트에 독립 항목(체크리스트 2개 이상, 서로 다른 이슈 번호 2개 이상, 독립 목록 3개 이상)을 넣어 단일 위임하면 `jobs.json` `parallel_split`(`warn` 기본·`enforce`·`off`)이 `a2a_delegate_group` 분해를 권고하거나 거절한다.
- `checkpoint`는 작업이 끝나고 쓰기가 멈춘 checkout의 Git 파일 상태를 로컬 ref로 저장한다. `restore`는 새 checkout에 파일을 복원한다. 실행 프로세스와 CLI 대화는 각 실행기의 세션 기능에서 관리한다.

### 머지 후 worktree 정리

- PR 머지나 직접 푸시로 변경 사항이 원격 `main`에 반영되면 `cleanup-worktree <task-id> <published-commit-sha>`를 실행한다. 검증을 통과한 작업 checkout을 제거하고 보드 이력과 체크포인트를 보존한다. 미반영·스테이징·무시 파일이 남으면 정리를 멈춘다.
- `cleanup-worktree --merged`는 끝난 작업의 checkout 중 HEAD가 기준 커밋과 다르고 새로 가져온 `origin/main`에 포함된 깨끗한 checkout을 정리한다. 결과에 건너뛴 이유를 기록한다.

### 보드 메시지 근거·계약 (#95·#102)

사용자 지시(2026-12-02): "서로 질문하고 소통할 때는 무조건 근거 제시, 타당해야 한다", "서로 주고받는 프롬프트 내용에 따라서 퀄리티가 달라지니까 꼭 반드시 해야 한다".

- 질문(`delegate`, 판단 요청 `review`)에는 `목표`·`근거 자료`·`물을 것`(범위·선택지)·`제약`·`답 형식` 이름표를 줄 맨 앞에 둔다. 빈 틀은 `dok3orchestrator msg-template question` 이다.
- 답(`review`·`reply`)에는 `EVIDENCE:`(파일:줄, 실행한 명령과 결과, 커밋 SHA, URL 중 하나 이상)와 `UNVERIFIED:`(확인 못 한 것과 이유) 줄을 쓴다. 결정을 요청받았으면 `DECISION:` 을 쓴다. 보드·이슈 ID만 인용하면 `evidence: weak` 다. 질문한 쪽 스레드에 잇지 않으면 `thread`, 요청받은 결정이 없으면 `decision` 이 누락으로 잡힌다(#118).
- 답은 `reply_to`(CLI `send -reply-to <message_id>`)로 원 메시지에 잇는다. task_id 가 이어지고 받는 사람은 원 발신자로 고정이다. 원 메시지의 수신자만 답할 수 있고, 운영자 `user` 는 어느 메시지에나 답할 수 있다(#118).
- 보드는 메시지마다 `contract_missing`·`evidence`·`score`(같은 작업·결정·근거·미확인 4항목)를 기록하고 `watch` 이벤트에 싣는다. 모드는 `jobs.json` `message_contract`(`warn` 기본·`enforce`·`off`).
- 위임 작업의 최종 답에 `EVIDENCE:` 가 없으면 같은 세션에 근거를 다시 요구한다(`require_evidence`, 기본 true). `until_done` 과 무관하게 모든 에이전트 작업에 적용하고, 일회성 command 실행기만 뺀다. `verify` 가 통과한 완료는 그 명령을 근거 줄로 남긴다(#118). 다른 에이전트의 LGTM·DONE 도 근거가 없으면 그대로 믿고 머지하지 않는다.
- 끝난 작업에 메시지를 남겨도 상태는 바뀌지 않는다(#116). 상태는 `a2a_task_status` 와 작업 실행기만 바꾼다.

### 작업 관리: 끝까지 실행·대체 에이전트·재시작 복구

- 모든 위임(ACP·Codex·Claude·Pi·command)은 같은 작업 루프를 타고 보드 태스크에 `job`(전체 프롬프트·cwd·완료 조건·재개 정책·시도 횟수·단계·실행 프로세스)을 저장한다. 완료 조건 `verify` 가 실패하면 출력을 붙여 같은 세션에서 `max_attempts` 까지 다시 시도한다.
- `fallback`(대체 에이전트 목록)이 있으면 시도를 다 쓰거나 세션에 다시 붙지 못할 때 같은 작업 ID 로 다음 에이전트에 넘기고 `job.handoffs` 에 남긴다(#68). command 실행기는 `until_done` 기본값이 false 다.
- 기본값은 `jobs.json`(데이터 폴더, 재정의 `A2A_JOBS_FILE`): `default_fallback`·`max_attempts`·`judge`·`judge_agents`(#81·#83). 사용량 한도 오류는 시도를 쓰지 않고 30분 쉬게 한 뒤 넘기고, 넘길 곳이 없으면 `job.not_before` 까지 보류한다(#82). verify 없는 쓰기 작업은 다른 에이전트가 읽기 전용으로 완료를 판정하고 CONTINUE 면 같은 세션에서 잇는다(#83). 테스트는 `A2A_JOBS_FILE` 을 격리한다.
- `jobs.json`의 `stall_timeout`(기본 `10m`)은 ACP·Codex·Pi의 진행 이벤트 간격과 Claude의 턴 전체 시간 상한이다. 턴이 이 시간에 걸리면 런타임 오류로 처리한다(#87).
- 리뷰(읽기 전용) 실행 모드(#96): 읽기 전용 위임도 `TMPDIR`·`GOTMPDIR` 를 작업별 임시 폴더(데이터 폴더 옆 `review/<task_id>`)로, `GOCACHE` 를 공유 캐시(`review/gocache`)로 열어 주고, 오케스트레이터가 `verify` 명령을 직접 실행해 그 출력을 리뷰 프롬프트의 근거로 붙인다. 작업 폴더는 그대로 읽기 전용이며, PR 코멘트·`gh` 처럼 네트워크가 필요한 단계는 위임자가 한다. 리뷰에 `verify` 가 없으면 `UNVERIFIED:` 로 그 사실을 적게 안내한다. 실행 불가·시간 초과·출력 없는 실패 등으로 근거를 만들지 못했고 답에도 `EVIDENCE:` 가 없으면 시도 횟수를 다 쓰지 않고 한 번에 `input-required`(단계 `interrupted`)로 넘긴다. 리뷰에서 `verify` 는 완료 조건이 아니라 근거 수집 수단이라 테스트 실패 출력도 근거로 삼고 게이트로 쓰지 않는다.
- 위임 프롬프트 계약(#98·#114): 쓰기 위임은 목표·근거 자료·범위·금지 구역·검증·보고 형식을, 리뷰(읽기 전용) 위임은 대상 커밋·관점을 프롬프트에 적어야 한다. `## 목표` 제목이나 `목표:` 줄머리로 인식하고, 빈 틀은 `dok3orchestrator prompt-template task|review|investigate` 로 본다. `jobs.json`의 `prompt_contract` 는 `enforce`(기본, 부족하면 거절하고 목록을 알림)·`warn`(경고만 남기고 통과)·`off` 다. 오케스트레이터는 작업자 프롬프트 뒤에 자율 실행 원칙(#114, `LeeYudok/skills#304`: 1. 사용자 되묻기 금지 — 착수 여부를 묻지 말고 즉시 실행·검증·회신, 2. 질의는 지휘자 경유 — 범위·결정 모호 시 현 지휘자에게 `a2a_send_message` 로 질의, 3. 예외 — 승인 등급 C 등 사용자가 직접 결정·실행해야 하는 사안만 에스컬레이션)과 검증 명령·EVIDENCE/UNVERIFIED 보고 계약 문구를 붙이고, 점검 결과는 작업 아티팩트(`contract`)로 남는다.
- 쓰기 작업이 시도를 다 쓰고 세션이 남아 있으면 `settling`에서 별도 예산(최대 2턴, 턴당 90초)으로 진행 기록을 쓴다. `resume=session`은 중단된 마무리를 다시 이어가며, 이미 저장한 기록을 사용한다. 판정에 실측 근거(`EVIDENCE:`)가 빠진 `DONE`은 `CONTINUE`로 처리한다(#86).
- 작업은 끝나기 전에 멈추지 않는다(#67): `until_done`(기본 true)은 에이전트가 마지막 줄에 `DOK3_DONE` 을 쓸 때까지 같은 세션에서 계속하게 하고, 런타임 오류는 시도가 남았으면 백오프 후 재시도하며, 실행 시간 상한은 취소가 아니라 보류(`suspended`, 상태 `working`)다. `resume` 기본값은 `session` 이다.
- 상주 실행(#76·#100): `scripts/launchd-serve-a2a.sh install` 이 launchd 사용자 에이전트(`com.doksam.dok3orchestrator.serve-a2a`, RunAtLoad·KeepAlive)로 `serve-a2a` 를 127.0.0.1:8765 에 띄운다. 토큰은 `~/.local/share/dok3orchestrator/serve-a2a.token`(600), 로그는 `~/Library/Logs/dok3orchestrator/serve-a2a.log`, 상태 확인은 토큰 없는 `GET /healthz`. 바이너리를 바꾸면 `launchctl kickstart -k gui/$(id -u)/com.doksam.dok3orchestrator.serve-a2a` 로 다시 띄운다.
- 데몬 경유 MCP·임무 생존(#100): `dok3orchestrator mcp` 에 `A2A_SERVER_URL`(+ `A2A_SERVER_TOKEN_FILE`·`A2A_SERVER_TOKEN`·`A2A_PRIVILEGED_WRITE_TOKEN`)이 있으면 위임·상태 조회·취소·세션 제어를 `serve-a2a` HTTP 로 넘겨 작업자 수명을 위임자 세션과 분리한다(데몬 미응답 시 경고 후 로컬 폴백). 워커 자식 프로세스는 `Setsid: true` 로 격리한다. `a2a_task_status` 는 `mine`·`creator`·`assignee`·`state` 필터(CLI `dok3orchestrator status --mine`)와 `state="canceled"` 즉시 작업 취소를 지원한다. `a2a_delegate_group` 의 `mission: true`(CLI `-mission`)는 실패·한도 시 같은 그룹 생존 멤버가 이어받는다. 전원 쿨다운 시 `suspended` 로 대기(풀 `stale` 미집계)하고 가장 빠른 해제 시각에 데몬이 자동 재개한다. 마지막 생존자 단독 완료 시 정족수 부족을 `UNVERIFIED` 로 남기고 알림을 보낸다. 위임자가 활성 지휘자가 아니면 원래 위임자(`reply`)와 활성 지휘자(`sync`) 양쪽에 결과를 전달한다.
- `serve-a2a` 는 시작할 때와 그 뒤 `-recover-interval`(기본 30초)마다, MCP 서버는 `A2A_RECOVER_JOBS=1` 일 때 주인 잃은 작업을 넘겨받는다. `resume=session` 이고 세션에 다시 붙으면 같은 작업 ID 로 잇고, 아니면 `input-required`·`interrupted` 로 두고 사유를 `job.last_error` 에 남긴다. Claude 위임은 첫 턴 전에 `--session-id` 를 미리 만들어 작업에 저장하므로 첫 턴 중에 끊겨도 `--resume` 으로 잇는다(#99). 세션 ID 없이 끊겼어도 작업 checkout 에 커밋하지 않은 변경이 있으면 이어받기용 요약(`.dok3-resume-<task-id>.md`)을 남기고 시도 횟수 안에서 같은 checkout 의 새 세션으로 다시 시작하며, 남은 것도 없으면 `input-required` 로 둔다. 수동 복구는 `dok3orchestrator recover` 다.
- 자동 배정 대기열(#108): `a2a_task_queue`(CLI `dok3orchestrator queue enqueue|approve|status|dispatch|agent-return`, HTTP `a2a/queue`)로 승인·우선순위·선행 작업(DAG)·권한·워크트리·완료 조건을 가진 대기 작업을 등록하고 가용한 유휴 에이전트에 풀 한도 안에서 병렬 자동 배정한다. 작업 완료·실패·인계·풀 변경·승인·에이전트 복귀 시 즉시 재평가하고, `serve-a2a` 의 주기 감시(`WatchJobs`)도 누락된 이벤트를 보완해 재평가한다. 배정은 보드 `flock` 안에서 원자적으로 이뤄져 데몬 재시작·지휘권 변경 전후에도 중복 배정하지 않는다. 배정 불가 사유(`awaiting_approval`·`waiting_dependency`·`dependency_blocked`·`permission_denied`·`quota_limited`·`pool_full`·`no_capable_agent`)와 범위(`scope`) 완료 현황은 보드와 `/monitor/snapshot` 의 `scheduler` 에 남기며, 범위 작업이 모두 끝나면 근거를 포함한 완료 보고를 보드에 남긴다.
- 사전 한도 인계(#106): Codex `token_count`(스트림·세션 로그)에서 컨텍스트 잔량과 계정 사용 한도를 관측해 `jobs.json` `handoff_thresholds`(`context_remaining_percent` 기본 20, `account_used_percent` 기본 85)에 도달하면 실제 한도 오류 전에 인계한다. 사용량을 조회할 수 없는 세션(Claude 등)은 지표를 `unknown` 으로 기록하고 기존 오류 복구를 따른다. 인계 기록(이슈·완료/남은 일·브랜치/커밋·미커밋 체크포인트·PR·검증·다음 명령·근거·미확인)을 보드와 `.dok3-handoff-<task-id>.md` 에 저장하고, 같은 한도 그룹(`quota_group`·`family`)·제한 후보를 건너뛰어 수신 확인 뒤 넘긴다. 발신자가 현 지휘자면 `expected_term` 으로 리스를 인계하고 `coord status` 로 재확인한 뒤 참여 에이전트에 공지한다. 도구 `a2a_handoff` / CLI `handoff <status|initiate|respond>` 로 조회·제안·응답한다.

### 6. 계열별 위임 풀

- `pool.json`(기본 `~/.local/share/dok3orchestrator/pool.json`, 재정의 `A2A_POOL_FILE`) 설정 예시는 `{"max_total":15,"default":{"min":0,"max":2},"families":{"codex":{"min":1,"max":3}}}`이다. 파일이 없으면 상한은 무제한이고 하한은 0이다.
- `a2a_discover_agents`(`free_slots`)와 `watch`(`watch/started`·`pool/slots`)는 실제 등록된 카드(`agents.json` + 내장) 기준으로만 계열별 여유 슬롯을 표시한다(#97).
- `agents.json` 카드의 `family`를 계열로 쓰고, 생략하면 ID를 쓴다. 별도 Codex 라우트는 브리지 프로세스의 `A2A_CODEX_AGENT_ID`로 대상 카드를 정한다.
- 세 위임 도구는 보드 flock 안에서 최근 `working` 태스크를 세고 새 태스크를 기록한다. 실행 중에는 60초마다 갱신한다. 기본 300초 동안 갱신이 없으면 슬롯을 비우고 `stale`로 표시한다. 같은 풀을 쓰는 프로세스에 같은 보드·풀 설정·에이전트 등록 경로를 지정한다. 하한은 표시와 경고에만 쓰며 에이전트 시작은 운영자가 맡는다.
- `pool status`나 `a2a_pool`의 `status`로 상태를 본다. 설정 변경 권한과 명령 예시는 [README의 계열별 위임 풀](README.md#55-계열별-위임-풀)을 따른다.

### 7. 양방향 일 배정: 팀원 pull 요청과 지휘자 점호 (#112)

- **팀원 일 요청(pull)**: 놀고 있는 세션은 `dok3orchestrator ask-work`(또는 `a2a_request_work`, `a2a_send_message` 의 `intent: request_work`)로 에이전트·세션·할 수 있는 일·남은 사용량·진행 중 작업 수·원래 작업 미완 항목을 지휘자에게 보낸다. 원래 작업에 리뷰 지적·UNVERIFIED·`input-required` 가 남아 있으면 새 일보다 먼저 끝낸다.
- **지휘자 응답·미응답 에스컬레이션·자율 집기**: 지휘자가 제한 시간(기본 3분) 안에 `reply_to` 로 배정하거나 "줄 일 없음 + 이유"를 답하지 않으면 보드에 `unanswered` 로 표시하고 부지휘자·사용자에게 보드 메시지와 `notify`(#93)로 알린다. 미응답 상태이고 원래 작업 미완 항목이 없으면 `ask-work claim` / `a2a_request_work(action=claim)` 으로 담당자(`owner:*`) 없는 우선순위 열린 이슈 중 지휘자 금지 범위(`ask-work forbid`) 밖의 이슈를 절차대로 스스로 잡고 보드에 공지한다.
- **지휘자 점호·진척 확인**: 지휘자는 `dok3orchestrator rollcall` / `a2a_rollcall` 로 등록된 세션 전체에 상태·막힌 것·남은 사용량·유휴 여부를 묻고 `#102` 형식(`EVIDENCE:`·`UNVERIFIED:`) 응답을 보드 상태·카드 `availability` 와 대조한다. 3분간 답이 없으면 `unresponsive` 로 표시하고 알린다. `working` 작업이 일정 시간(기본 10분) 보드 갱신이 없으면 `stall_timeout` 을 기다리지 않고 `rollcall progress-check` 로 직접 진척을 묻는다.
- **설정·모니터·watch**: `jobs.json` 의 `work_assignment`(`auto_request_work`·`idle_threshold`·`response_timeout`·`rollcall_timeout`·`progress_check_after`·`deputy_agent`)로 동작을 조절한다. `/monitor/snapshot` 은 `idle_session_count`·`pending_work_requests`·`rollcalls` 를 본문·세션 ID 없이 노출하고, `watch` 는 `work_request`·`rollcall` 이벤트를 출력한다.
