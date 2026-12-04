package cli

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

// jobFlags 는 ACP 위임의 작업 관리 옵션(#60) 플래그다
type jobFlags struct {
	verify, resume, fallback, judge *string
	maxAttempts                     *int
	holdLease, untilDone            *bool
}

func addJobFlags(fs *flag.FlagSet) jobFlags {
	return jobFlags{
		verify:      fs.String("verify", "", "완료 조건 검증 셸 명령. 실패하면 출력을 붙여 같은 세션에서 다시 시도한다"),
		resume:      fs.String("resume", "session", "재시작 후 재개 정책 (session|manual)"),
		untilDone:   fs.Bool("until-done", true, "완료 표시(DOK3_DONE)가 나올 때까지 같은 세션에서 계속한다"),
		maxAttempts: fs.Int("max-attempts", 3, "턴 시도 상한 (1~10, 안 주면 jobs.json 또는 3)"),
		fallback:    fs.String("fallback", "", "대체 에이전트 ID 목록(쉼표 구분). 시도를 다 쓰면 같은 작업 ID 로 넘긴다"),
		judge:       fs.String("judge", "", "완료 판정 (auto|off, 기본: jobs.json 또는 auto)"),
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
