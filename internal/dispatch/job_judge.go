package dispatch

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

const (
	judgeTimeout     = 10 * time.Minute
	judgeTextLimit   = 4000
	judgeGitTimeout  = 30 * time.Second
	verdictDone      = "DONE"
	verdictContinue  = "CONTINUE"
	judgeSkippedNote = "판정 생략"
)

var verdictLine = regexp.MustCompile(`(?i)^VERDICT:\s*(?:(DONE)|(CONTINUE)(?:\s*:\s*(.*))?)\s*$`)

// judgeSpec 은 완료 판정 모드와 판정자 후보를 정한다. 인자 judge 가 설정보다 앞선다.
func judgeSpec(args map[string]any, cfg jobsConfig) (string, []string, error) {
	mode := strArg(args, "judge", cfg.Judge)
	if mode == "" {
		mode = judgeAuto
	}
	if mode != judgeAuto && mode != judgeOff {
		return "", nil, fmt.Errorf("judge 는 %s 또는 %s 이어야 합니다: %q", judgeAuto, judgeOff, mode)
	}
	agentsList := cfg.JudgeAgents
	if len(agentsList) == 0 {
		agentsList = cfg.DefaultFallback
	}
	return mode, agentsList, nil
}

// judgeOrComplete 는 에이전트가 끝났다고 한 쓰기 작업을 다른 에이전트에게 판정받는다(#83).
// 판정이 CONTINUE 면 남은 일을 붙여 같은 세션에서 잇고, DONE 이거나 판정할 수 없으면 완료로 닫는다.
func (d *Dispatcher) judgeOrComplete(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn) turnOutcome {
	if oc, stopped := d.stopBeforeTurn(ctx, r, job, res); stopped {
		return oc
	}
	if r.evidenceRequired(job) && board.EvidenceLevel(res.Response) != board.EvidencePresent {
		reason := fmt.Sprintf("최종 답에 구체적인 EVIDENCE 가 없어 근거를 요구했지만 시도 %d/%d 회를 모두 씀", job.Attempts, job.MaxAttempts)
		return d.continueOrStop(r, job, res, evidenceRetryPrompt(r.t.prompt), reason)
	}
	note, evidence := "", ""
	quorumShortfall := ""
	if job.Judge != judgeOff && !job.ReadOnly && len(job.JudgeAgents) > 0 {
		judge, verdict, detail, err := d.judge(ctx, r, job, res)
		if oc, stopped := d.stopBeforeTurn(ctx, r, job, res); stopped {
			return oc
		}
		switch {
		case err != nil:
			note = judgeSkippedNote + ": " + err.Error()
			quorumShortfall = err.Error()
			res.Response = appendQuorumUnverified(res.Response, quorumShortfall)
		case verdict == verdictContinue:
			d.recordVerdict(r.t.taskID, judge+": CONTINUE: "+detail)
			reason := fmt.Sprintf("판정자 %s 가 미완료로 봄(%s), 시도 %d/%d 회를 모두 씀", judge, detail, job.Attempts, job.MaxAttempts)
			return d.continueOrStop(r, job, res, judgeContinuePrompt(r.t.prompt, judge, detail), reason)
		default:
			note, evidence = judge+": DONE", detail
		}
	}
	out, err := d.closeJob(r, res, "completed", res.Response, func(j *board.TaskJob) {
		j.LastError, j.Verdict, j.VerdictEvidence = "", note, evidence
	})
	if err == nil && quorumShortfall != "" {
		if cfg := d.resolveNotifyConfig(r.sessionPolicy); cfg != nil && cfg.Enabled && !cfg.AllowsState(notify.StateCompleted) {
			d.notifyJob(r.sessionPolicy, r.t.taskID, r.agentID, notify.StateInputRequired, r.t.cwd,
				"마지막 생존자 단독 완료(교차 리뷰 정족수 부족): "+quorumShortfall)
		}
	}
	return turnOutcome{done: true, out: out, err: err}
}

func appendQuorumUnverified(reply, reason string) string {
	line := "UNVERIFIED: 독립 판정자·교차 리뷰 정족수 부족(마지막 생존자 단독 완료 — " + reason + ")"
	if strings.Contains(reply, line) {
		return reply
	}
	if strings.TrimSpace(reply) == "" {
		return line
	}
	return strings.TrimSpace(reply) + "\n\n" + line
}

func (d *Dispatcher) recordVerdict(taskID, verdict string) {
	_, _ = d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
		t.Job.Verdict, t.Job.VerdictEvidence = verdict, ""
		return nil
	})
}

// judge 는 판정자 후보 중 쓸 수 있는 첫 에이전트에게 읽기 전용 새 세션으로 판정을 맡긴다
func (d *Dispatcher) judge(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn) (string, string, string, error) {
	view := job
	view.ReadOnly, view.Mode, view.Model, view.Sandbox, view.PermissionMode = true, "", "", "", ""
	var lastErr error
	for _, id := range job.JudgeAgents {
		if ctx.Err() != nil {
			break // 작업 자체가 취소·만료됐으면 다음 판정자를 띄우지 않는다
		}
		if id == r.agentID || d.Board.CooldownUntil(id) > 0 {
			continue
		}
		backend, mode, err := d.backendFor(id, view)
		if _, isCommand := backend.(commandBackend); err != nil || isCommand {
			continue // command 실행기는 읽기 전용을 강제할 수 없어 판정자로 쓰지 않는다
		}
		jctx, cancel := context.WithTimeout(ctx, judgeTimeout)
		t := agyTurn{cwd: r.t.cwd, mode: mode}
		out, err := runWatchedTurn(jctx, backend, &t, job, judgePrompt(r.t.prompt, res.Response, gitSummary(jctx, r.t.cwd)), nil)
		cancel()
		if ab, ok := backend.(acpBackend); ok && out.SessionID != "" {
			ab.pool.DiscardSession(out.SessionID) // 판정용 세션을 다시 쓰지 않는다
		}
		if err != nil {
			if isQuotaError(err) {
				_ = d.Board.SetCooldown(id, float64(time.Now().Add(quotaCooldown).Unix()))
			}
			lastErr = fmt.Errorf("판정자 %s 오류: %w", id, err)
			continue // 다음 판정자 후보를 쓴다
		}
		verdict, detail, ok := parseVerdict(out.Response)
		if !ok {
			lastErr = fmt.Errorf("판정자 %s 응답에 VERDICT 줄이 없음", id)
			continue
		}
		return id, verdict, detail, nil
	}
	if lastErr != nil {
		return "", "", "", lastErr
	}
	return "", "", "", fmt.Errorf("쓸 수 있는 판정자 없음")
}

// parseVerdict 는 응답에서 마지막 VERDICT 줄을 찾는다
func parseVerdict(resp string) (string, string, bool) {
	lines := strings.Split(strings.TrimSpace(resp), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		m := verdictLine.FindStringSubmatch(strings.Trim(strings.TrimSpace(lines[i]), "`*_ "))
		if m == nil {
			continue
		}
		verdict := strings.ToUpper(m[1] + m[2])
		if verdict == verdictDone {
			evidence := verdictEvidence(lines[:i])
			if board.EvidenceLevel("EVIDENCE: "+evidence) != board.EvidencePresent {
				return verdictContinue, "완료를 확인할 실측 근거를 남겨야 함", true
			}
			return verdictDone, evidence, true
		}
		remaining := strings.TrimSpace(m[3])
		if remaining == "" {
			remaining = "(남은 일을 적지 않음)"
		}
		return verdict, remaining, true
	}
	return "", "", false
}

func verdictEvidence(lines []string) string {
	var evidence []string
	for _, line := range lines {
		line = strings.Trim(strings.TrimSpace(line), "`*_ ")
		if value, ok := strings.CutPrefix(line, "EVIDENCE:"); ok && strings.TrimSpace(value) != "" {
			evidence = append(evidence, strings.TrimSpace(value))
		}
	}
	return clip(strings.Join(evidence, "\n"))
}

// evidenceRequired 는 최종 답에 근거를 요구할 작업인지 알려 준다(#95·#118).
// command 실행기는 완료 계약을 모르는 일회성 CLI 라 묻지 않는다. 나머지는 until_done 과 무관하게 적용한다.
func (r *jobRun) evidenceRequired(job board.TaskJob) bool {
	if _, isCommand := r.backend.(commandBackend); isCommand {
		return false
	}
	return !job.SkipEvidence
}

// verifiedReply 는 verify 가 통과한 최종 답이다. 통과한 검증 명령을 EVIDENCE 줄로 남긴다(#118).
// 검증 명령 종료 코드 0 은 실행기가 직접 확인한 근거라 작업자에게 근거를 다시 묻지 않는다.
func verifiedReply(response, verify string) string {
	return "EVIDENCE: `" + strings.NewReplacer("\r", "\\r", "\n", "\\n", "`", "\\x60").Replace(verify) + "` 종료 코드 0(오케스트레이터가 직접 실행)\n\n" + response
}

// evidenceRetryPrompt 는 근거 없이 끝낸 작업자에게 같은 세션에서 근거를 요구한다(#95 할 일 2)
func evidenceRetryPrompt(original string) string {
	return original + "\n\n방금 최종 답에 근거가 없다. 한 일을 다시 하지 말고, 같은 답에 `EVIDENCE:` 줄(직접 확인한 파일:줄, 실행한 명령과 결과, 커밋 SHA, URL 중 하나 이상)과 `UNVERIFIED:` 줄(확인 못 한 것과 이유, 없으면 없음)을 붙여 다시 보고하라."
}

func judgePrompt(original, reply, git string) string {
	return "너는 완료 판정자다. 다른 에이전트가 아래 요청을 끝냈다고 보고했다. 작업 폴더를 읽기만 해서 요청이 실제로 다 끝났는지 판정하라. 파일은 고치지 마라.\n\n" +
		"## 원래 요청\n\n" + clip(original) + "\n\n## 에이전트의 마지막 응답\n\n" + clip(reply) + "\n\n## 작업 폴더 변경 요약\n\n" + git +
		"\n\n응답의 마지막 줄에 정확히 `VERDICT: DONE` 또는 `VERDICT: CONTINUE: <남은 일 한 줄>` 을 쓴다. DONE 을 쓰기 전 `EVIDENCE: <직접 확인한 명령 출력, 파일 경로와 내용 또는 로그 줄>`을 한 줄 이상 쓴다. 에이전트의 보고만 인용하지 마라. 직접 확인한 근거가 없거나 요구사항이 남으면 CONTINUE 로 판정한다."
}

func judgeContinuePrompt(original, judge, remaining string) string {
	return fmt.Sprintf("완료 판정자(%s)가 아직 끝나지 않았다고 봤다. 남은 일: %s\n이 세션의 진행 내용과 작업 폴더를 확인하고 남은 일을 끝내라. 이미 끝낸 단계는 반복하지 마라.\n\n원래 요청:\n\n%s", judge, remaining, original)
}

// gitSummary 는 작업 폴더의 git status·diff --stat 을 짧게 돌려준다. git 이 아니면 그렇게 적는다.
func gitSummary(ctx context.Context, cwd string) string {
	gctx, cancel := context.WithTimeout(ctx, judgeGitTimeout)
	defer cancel()
	out, err := exec.CommandContext(gctx, "git", "-C", cwd, "status", "--short").CombinedOutput()
	if err != nil {
		return "(git 저장소가 아니거나 상태를 읽지 못함)"
	}
	stat, _ := exec.CommandContext(gctx, "git", "-C", cwd, "diff", "--stat", "HEAD").CombinedOutput()
	return clip("git status --short:\n" + string(out) + "\ngit diff --stat HEAD:\n" + string(stat))
}

func clip(s string) string {
	if runes := []rune(s); len(runes) > judgeTextLimit {
		return string(runes[:judgeTextLimit]) + "…"
	}
	return s
}
