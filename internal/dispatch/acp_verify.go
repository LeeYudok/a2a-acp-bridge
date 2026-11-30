package dispatch

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// verifyJob 은 작업 폴더에서 완료 조건 명령을 실행하고 출력 끝부분을 돌려준다
func (d *Dispatcher) verifyJob(ctx context.Context, taskID, cwd, command string) (string, error) {
	if _, err := d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
		t.Job.Phase = board.JobVerifying
		t.Job.VerifyRuns++
		return nil
	}); err != nil {
		return "", err // 끝났거나 넘겨준 작업에서는 검증 명령을 돌리지 않는다
	}
	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(vctx, "sh", "-c", command)
	cmd.Dir = cwd
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if len(out) > verifyOutputLimit {
		out = out[len(out)-verifyOutputLimit:]
	}
	if err != nil {
		_, _ = d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
			t.Job.LastError = "verify: " + err.Error()
			return nil
		})
	}
	return out, err
}

func verifyRetryPrompt(original, command, output string) string {
	return fmt.Sprintf("완료 조건 검증 명령 `%s` 이 실패했다. 출력 끝부분:\n\n%s\n\n이 명령이 통과하도록 작업을 마저 고쳐라. 원래 요청:\n\n%s", command, output, original)
}
