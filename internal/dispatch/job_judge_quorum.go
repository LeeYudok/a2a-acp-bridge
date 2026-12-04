package dispatch

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

type judgeCandidate struct {
	id      string
	backend jobBackend
	mode    string
}

type judgeVote struct {
	id, verdict, detail, evidence string
}

func (d *Dispatcher) eligibleJudges(r *jobRun, job board.TaskJob) []judgeCandidate {
	view := job
	view.ReadOnly, view.Mode, view.Model, view.Sandbox, view.PermissionMode = true, "", "", "", ""
	seen := map[string]bool{r.agentID: true}
	var out []judgeCandidate
	for _, id := range job.JudgeAgents {
		if seen[id] || d.Board.CooldownUntil(id) > 0 {
			continue
		}
		seen[id] = true
		backend, mode, err := d.backendFor(id, view)
		if _, isCommand := backend.(commandBackend); err != nil || isCommand {
			continue // command 실행기는 읽기 전용을 강제할 수 없어 판정자로 쓰지 않는다
		}
		out = append(out, judgeCandidate{id: id, backend: backend, mode: mode})
	}
	return out
}

func (d *Dispatcher) collectJudgeVotes(
	ctx context.Context, r *jobRun, job board.TaskJob, prompt string, candidates []judgeCandidate, target int,
) ([]judgeVote, error) {
	var votes []judgeVote
	var lastErr error
	for idx := 0; idx < len(candidates) && len(votes) < target && ctx.Err() == nil; {
		batchSize := min(target-len(votes), len(candidates)-idx)
		batch := candidates[idx : idx+batchSize]
		idx += batchSize
		results := make([]judgeVote, len(batch))
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, cand := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i], errs[i] = d.runSingleJudge(ctx, r, job, prompt, cand)
			}()
		}
		wg.Wait()
		for i := range batch {
			if errs[i] != nil {
				lastErr = errs[i]
				continue
			}
			votes = append(votes, results[i])
		}
	}
	return votes, lastErr
}

func (d *Dispatcher) runSingleJudge(ctx context.Context, r *jobRun, job board.TaskJob, prompt string, cand judgeCandidate) (judgeVote, error) {
	jctx, cancel := context.WithTimeout(ctx, judgeTimeout)
	defer cancel()
	t := agyTurn{cwd: r.t.cwd, mode: cand.mode}
	out, err := runWatchedTurn(jctx, cand.backend, &t, job, prompt, nil)
	if ab, ok := cand.backend.(acpBackend); ok && out.SessionID != "" {
		ab.pool.DiscardSession(out.SessionID) // 판정용 세션을 다시 쓰지 않는다
	}
	if err != nil {
		if isQuotaError(err) {
			_ = d.Board.SetCooldown(cand.id, float64(time.Now().Add(quotaCooldown).Unix()))
		}
		return judgeVote{}, fmt.Errorf("판정자 %s 오류: %w", cand.id, err)
	}
	verdict, detail, ok := parseVerdict(out.Response)
	if !ok {
		return judgeVote{}, fmt.Errorf("판정자 %s 응답에 VERDICT 줄이 없음", cand.id)
	}
	ev := extractEvidenceBlock(out.Response)
	if ev == "" && verdict == verdictDone {
		ev = detail
	}
	return judgeVote{id: cand.id, verdict: verdict, detail: detail, evidence: ev}, nil
}

func aggregateJudgeVotes(votes []judgeVote) (string, string, string) {
	if len(votes) == 1 {
		return votes[0].id, votes[0].verdict, votes[0].detail
	}
	ids := make([]string, len(votes))
	var doneCount, contCount int
	for i, v := range votes {
		ids[i] = v.id
		if v.verdict == verdictDone {
			doneCount++
		} else {
			contCount++
		}
	}
	joinedIDs := strings.Join(ids, "+")
	if doneCount > 0 && contCount > 0 {
		return joinedIDs, verdictDiverged, formatJudgeDivergence(votes)
	}
	parts := make([]string, len(votes))
	for i, v := range votes {
		parts[i] = fmt.Sprintf("[%s] %s", v.id, v.detail)
	}
	if doneCount == len(votes) {
		return joinedIDs, verdictDone, clip(strings.Join(parts, "\n"))
	}
	return joinedIDs, verdictContinue, clip(strings.Join(parts, "; "))
}

func formatJudgeDivergence(votes []judgeVote) string {
	var b strings.Builder
	b.WriteString("판정자 결과 불일치 에스컬레이션(#97): 판정 결과가 엇갈려 위임자 확인이 필요합니다.")
	for _, v := range votes {
		ev := v.evidence
		if ev == "" {
			ev = "(EVIDENCE 없음)"
		}
		fmt.Fprintf(&b, "\n- %s(%s): %s | EVIDENCE: %s", v.id, v.verdict, v.detail, ev)
	}
	return b.String()
}
