package cli

import (
	"flag"
	"fmt"
	"os"

	"github.com/LeeYudok/dok3-orchestrator/internal/dispatch"
)

// jobFlags 는 ACP 위임의 작업 관리 옵션(#60) 플래그다
type jobFlags struct {
	verify, resume *string
	maxAttempts    *int
	holdLease      *bool
}

func addJobFlags(fs *flag.FlagSet) jobFlags {
	return jobFlags{
		verify:      fs.String("verify", "", "완료 조건 검증 셸 명령. 실패하면 출력을 붙여 같은 세션에서 다시 시도한다"),
		resume:      fs.String("resume", "manual", "재시작 후 재개 정책 (manual|session)"),
		maxAttempts: fs.Int("max-attempts", 3, "턴 시도 상한 (1~10)"),
		holdLease:   fs.Bool("hold-lease", false, "위임자가 지휘자면 작업 중 리스를 갱신한다"),
	}
}

func (j jobFlags) apply(args map[string]any) map[string]any {
	args["verify"] = *j.verify
	args["resume"] = *j.resume
	args["max_attempts"] = float64(*j.maxAttempts)
	args["hold_lease"] = *j.holdLease
	return args
}

// logRecover 는 시작할 때 주인 잃은 작업을 넘겨받고 결과를 stderr 에 남긴다
func logRecover(d *dispatch.Dispatcher) {
	rep, err := d.RecoverJobs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "작업 복구 실패: %v\n", err)
		return
	}
	if len(rep.Resumed)+len(rep.Interrupted) > 0 {
		fmt.Fprintf(os.Stderr, "작업 복구: 재개 %v, 확인 필요 %v\n", rep.Resumed, rep.Interrupted)
	}
}
