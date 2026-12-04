package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

// jobFlags 는 ACP 위임의 작업 관리 옵션(#60) 플래그다
type jobFlags struct {
	verify, resume, fallback, judge, fromSession *string
	maxAttempts                                  *int
	holdLease, untilDone                         *bool
}

func addJobFlags(fs *flag.FlagSet) jobFlags {
	return jobFlags{
		verify:      fs.String("verify", "", "완료 조건 검증 셸 명령. 실패하면 출력을 붙여 같은 세션에서 다시 시도한다"),
		resume:      fs.String("resume", "session", "재시작 후 재개 정책 (session|manual)"),
		untilDone:   fs.Bool("until-done", true, "완료 표시(DOK3_DONE)가 나올 때까지 같은 세션에서 계속한다"),
		maxAttempts: fs.Int("max-attempts", 3, "턴 시도 상한 (1~10, 안 주면 jobs.json 또는 3)"),
		fallback:    fs.String("fallback", "", "대체 에이전트 ID 목록(쉼표 구분). 시도를 다 쓰면 같은 작업 ID 로 넘긴다"),
		judge:       fs.String("judge", "", "완료 판정 (auto|off, 기본: jobs.json 또는 auto)"),
		fromSession: fs.String("from-session", "", "위임하는 대화형 세션 ID(기본: A2A_SESSION_ID). 완료 reply 를 이 세션 앞으로 보낸다(#89)"),
		holdLease:   fs.Bool("hold-lease", false, "위임자가 지휘자면 작업 중 리스를 갱신한다"),
	}
}

// apply 는 작업 옵션을 인자에 넣는다. until_done 은 명령줄에서 직접 줬을 때만 넣어 실행기별 기본값을 따르게 한다.
func (j jobFlags) apply(fs *flag.FlagSet, args map[string]any) map[string]any {
	args["verify"] = *j.verify
	args["resume"] = *j.resume
	if explicitFlag(fs, "max-attempts", "set") != "" {
		args["max_attempts"] = float64(*j.maxAttempts) // 안 주면 jobs.json·내장 기본값을 따른다
	}
	args["hold_lease"] = *j.holdLease
	if explicitFlag(fs, "until-done", "set") != "" {
		args["until_done"] = *j.untilDone
	}
	if *j.judge != "" {
		args["judge"] = *j.judge
	}
	if *j.fallback != "" {
		args["fallback"] = *j.fallback
	}
	if *j.fromSession != "" {
		args["from_session"] = *j.fromSession
	}
	return args
}

// defaultRecoverInterval 은 상주 프로세스가 주인 잃은 작업을 넘겨받는 기본 주기다(#76)
const defaultRecoverInterval = 30 * time.Second

// minRecoverInterval 은 감시 주기 하한이다. 너무 짧으면 보드 잠금을 쉬지 않고 잡는다.
const minRecoverInterval = time.Second

// watchRecover 는 상주 프로세스에서 every 마다 고아 작업을 넘겨받고 결과를 stderr 에 남긴다(#67·#76).
// Dispatcher.Close 가 감시를 먼저 멈춘다.
func watchRecover(d *dispatch.Dispatcher, every time.Duration) {
	d.StartWatch(every, func(rep dispatch.RecoverReport, err error) {
		now := time.Now().Format("2006-01-02 15:04:05.000")
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s 작업 복구 실패: %v\n", now, err)
			return
		}
		if len(rep.Resumed)+len(rep.Interrupted)+len(rep.Scheduled) > 0 {
			fmt.Fprintf(os.Stderr, "%s 작업 감시: 재개 %v, 확인 필요 %v, 자동 배정 %v\n", now, rep.Resumed, rep.Interrupted, rep.Scheduled)
		}
	})
}

func hasTaskStatusFlags(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		trimmed := strings.TrimLeft(a, "-")
		if trimmed == a {
			continue
		}
		name, _, _ := strings.Cut(trimmed, "=")
		switch name {
		case "mine", "creator", "assignee", "state", "from", "limit", "task-id":
			return true
		}
	}
	return false
}

// runTaskStatusCmd 는 `dok3orchestrator status --mine` 등 태스크 상태 요약·필터 조회를 실행한다(#100).
func runTaskStatusCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	mine := fs.Bool("mine", false, "내가 맡긴 작업(살아 있음·보류·완료·확인 필요)을 한 번에 조회")
	creator := fs.String("creator", "", "위임자(creator) 필터")
	assignee := fs.String("assignee", "", "담당자(assignee) 필터")
	state := fs.String("state", "", "상태 필터 (working|suspended|completed|input-required|failed|canceled|active)")
	from := fs.String("from", "", "호출자 ID (기본: A2A_AGENT_ID 또는 user)")
	taskID := fs.String("task-id", "", "특정 태스크 ID 상세 조회")
	limit := fs.Int("limit", 20, "최대 출력 건수 (1~200)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	args := map[string]any{
		"mine":       *mine,
		"creator":    *creator,
		"assignee":   *assignee,
		"state":      *state,
		"from_agent": *from,
		"task_id":    *taskID,
		"limit":      float64(*limit),
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_task_status", args)
	return printResult(res, err)
}
