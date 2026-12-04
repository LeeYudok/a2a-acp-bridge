package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// 리뷰(읽기 전용) 위임 실행 모드(#96).
//
// 예전에는 읽기 전용 리뷰가 `go test` 조차 돌리지 못해 "테스트는 임시 디렉터리 쓰기 제한으로
// 실행하지 못했습니다" 같은 근거 없는 답으로 끝났다. 그래서 리뷰 작업은 다음 세 가지를 한다.
//
//  1. TMPDIR·GOTMPDIR·GOCACHE 를 작업별 임시 폴더로 열어 준다. 작업 폴더는 그대로 읽기 전용이고,
//     실행기가 명령을 돌릴 수 있는 샌드박스일 때 테스트가 작업 폴더를 더럽히지 않는다.
//  2. 오케스트레이터가 검증 명령을 직접 실행해 그 출력을 리뷰 프롬프트에 근거로 붙인다. 샌드박스가
//     쓰기를 전면 금지하는 실행기(Codex read-only)라도 실제 테스트 출력을 근거로 받는다.
//  3. PR 코멘트 게시처럼 네트워크가 필요한 단계는 위임자(지휘자)가 한다는 것을 프롬프트에 적는다.
//
// 근거를 못 만든 채 끝난 리뷰는 시도 횟수를 다 쓰지 않고 input-required 로 멈춘다(#96 할 일 3).

// 리뷰 작업에서 verify 는 완료 조건이 아니라 근거 수집 수단이다. 테스트가 실패해도 리뷰는
// 성립하므로(실패 자체가 근거다) runJobTurn 은 리뷰에 verify 게이트를 걸지 않는다.

// reviewEvidenceLimit 은 리뷰 프롬프트에 붙이는 검증 출력의 최대 길이(바이트)다.
const reviewEvidenceLimit = 6000

// reviewScratch 는 리뷰 작업의 임시 폴더와 공유 GOCACHE 폴더를 만든다. 보드 옆 review/ 아래 둔다.
func (d *Dispatcher) reviewScratch(taskID string) (string, error) {
	root, err := d.reviewRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, taskID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("리뷰 임시 폴더 생성 실패(%s): %w", dir, err)
	}
	cache := filepath.Join(root, "gocache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return "", fmt.Errorf("리뷰 캐시 폴더 생성 실패(%s): %w", cache, err)
	}
	return dir, nil
}

func (d *Dispatcher) reviewRoot() (string, error) {
	boardRoot, err := d.Board.WorktreeRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(boardRoot), "review"), nil
}

// reviewEnv 는 리뷰 자식 프로세스에 넘길 임시 폴더 환경변수다. 작업 폴더는 건드리지 않는다.
// GOCACHE 는 review/gocache 로 공유해 리뷰마다 콜드 빌드가 나지 않게 한다.
func reviewEnv(dir string) []string {
	return []string{
		"TMPDIR=" + dir,
		"GOTMPDIR=" + dir,
		"GOCACHE=" + filepath.Join(filepath.Dir(dir), "gocache"),
	}
}

// reviewEvidenceBlock 은 오케스트레이터가 직접 실행한 검증 명령의 출력을 프롬프트 근거로 만든다.
func reviewEvidenceBlock(command, output string, err error) string {
	status := "종료 코드 0"
	if err != nil {
		status = "실패: " + err.Error()
	}
	out := strings.TrimSpace(output)
	if out == "" {
		out = "(출력 없음)"
	}
	if len(out) > reviewEvidenceLimit {
		out = out[len(out)-reviewEvidenceLimit:]
	}
	return "## 오케스트레이터가 직접 실행한 검증(리뷰 근거)\n\n" +
		"명령: `" + command + "` — " + status + "\n\n```\n" + out + "\n```\n"
}

// withReviewAppendix 는 리뷰 작업 프롬프트에 실행 모드 설명과 검증 근거를 붙인다(#96).
// evidence 가 비어 있으면 검증 명령을 못 돌렸다는 사실을 UNVERIFIED 로 적게 한다.
func withReviewAppendix(prompt, evidence string) string {
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\n---\n리뷰 실행 모드(#96): 작업 폴더는 읽기 전용이다. 임시 폴더(TMPDIR·GOTMPDIR·GOCACHE)만 쓰기가 열려 있다." +
		" PR 코멘트 게시·`gh` 처럼 네트워크가 필요한 단계는 위임자(지휘자)가 한다. 리뷰 답에는 고친 내용 대신 `EVIDENCE:` 로 근거를 남겨라.")
	if evidence != "" {
		b.WriteString("\n\n" + evidence)
		b.WriteString("위 출력을 근거로 판정하고, `EVIDENCE:` 줄에 인용하라. 출력에 없는 내용을 실행했다고 쓰지 마라.")
	} else {
		b.WriteString("\n검증 명령이 주어지지 않아 오케스트레이터가 대신 돌린 테스트가 없다. 테스트 실행 근거가 필요하면 `UNVERIFIED:` 줄에 그 사실과 이유를 적어라.")
	}
	return b.String()
}

// prepareReviewTurn 은 리뷰 작업 턴을 준비한다. 임시 폴더 환경변수를 정하고, 첫 턴에만
// 검증 명령을 오케스트레이터가 직접 실행해 근거를 만든다. 실패해도 턴은 계속한다.
func (d *Dispatcher) prepareReviewTurn(ctx context.Context, r *jobRun, job board.TaskJob) {
	if dir, err := d.reviewScratch(r.t.taskID); err == nil {
		r.t.env = reviewEnv(dir)
	} else {
		r.reviewErr = err.Error()
	}
	if r.reviewProbed {
		return
	}
	r.reviewProbed = true
	if strings.TrimSpace(job.Verify) == "" {
		return
	}
	out, err := runEvidenceCommand(ctx, r.t.cwd, job.Verify, r.t.env)
	if err != nil && ctx.Err() != nil {
		return
	}
	r.reviewEvidence = reviewEvidenceBlock(job.Verify, out, err)
	if reason := evidenceCollectionFailure(out, err); reason != "" {
		r.reviewErr = reason
	}
}

// evidenceCollectionFailure 는 검증 명령의 오류가 "근거 수집 실패"인지 판별한다.
// 테스트가 실패해 출력을 남긴 경우(종료 코드 1 등)는 그 출력 자체가 리뷰 근거이므로 빈 문자열을 돌려준다.
// 실행 불가(비-ExitError·126·127), 시간 초과, 출력 없는 실패만 근거 수집 실패로 본다(#96).
func evidenceCollectionFailure(out string, err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "검증 명령 중단: " + err.Error()
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return "검증 명령 실행 불가: " + err.Error()
	}
	if code := exitErr.ExitCode(); code == 126 || code == 127 {
		return "검증 명령 실행 불가: " + err.Error()
	}
	if strings.TrimSpace(out) == "" {
		return "검증 명령 실패(출력 없음): " + err.Error()
	}
	return ""
}

// runEvidenceCommand 는 리뷰 근거로 쓸 검증 명령을 실행한다. 보드 상태(단계·횟수)는 건드리지 않는다.
func runEvidenceCommand(ctx context.Context, cwd, command string, env []string) (string, error) {
	ectx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ectx, "sh", "-c", command)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = verifyWaitDelay
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// reviewEvidenceSummary 는 리뷰 작업의 근거 상태를 완료 답장에 덧붙일 한 줄로 만든다.
func reviewEvidenceSummary(r *jobRun) string {
	switch {
	case r.reviewErr != "":
		return "리뷰 근거 수집 실패: " + r.reviewErr
	case r.reviewEvidence == "":
		return "리뷰 근거 수집: 검증 명령이 주어지지 않음"
	}
	return ""
}
