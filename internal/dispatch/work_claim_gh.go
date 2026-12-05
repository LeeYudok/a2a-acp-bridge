package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// WorkClaimResult 는 미응답 뒤 팀원이 담당 없는 우선순위 이슈를 스스로 집은 결과다(#112).
type WorkClaimResult struct {
	Request       board.WorkRequest `json:"request"`
	Issue         board.OpenIssue   `json:"issue"`
	PriorityLabel string            `json:"priority_label"`
	Announcement  board.Message     `json:"announcement"`
}

func (d *Dispatcher) handleClaimWork(ctx context.Context, args map[string]any) (WorkClaimResult, error) {
	agentID := d.caller(args)
	if actor := d.PrivilegedActor(ctx); actor != "" {
		agentID = actor
	}
	cwd := strArg(args, "cwd", d.DefaultCwd)
	candidates, err := d.resolveClaimCandidates(ctx, args, cwd)
	if err != nil {
		return WorkClaimResult{}, fmt.Errorf("a2a_request_work claim: %w", err)
	}
	policy, err := d.Board.GetClaimPolicy()
	if err != nil {
		return WorkClaimResult{}, err
	}
	chosen, prioLabel, ok := board.SelectSelfClaimIssue(candidates, policy)
	if !ok {
		return WorkClaimResult{}, fmt.Errorf("a2a_request_work claim: 담당자 없고 우선순위 표시가 있으며 금지 범위에 걸리지 않는 열린 이슈가 없습니다")
	}
	reqID := strArg(args, "request_id", "")
	issueRef := fmt.Sprintf("#%d", chosen.Number)
	announce := fmt.Sprintf("자율 착수 공지(#112): 지휘자 미응답으로 담당 없는 우선순위(%s) 이슈 %s (%s) 를 owner:%s 로 스스로 잡았습니다.", prioLabel, issueRef, chosen.Title, agentID)
	req, msg, err := d.Board.ClaimWorkRequest(reqID, agentID, issueRef, "", announce)
	if err != nil {
		return WorkClaimResult{}, fmt.Errorf("a2a_request_work claim: %w", err)
	}
	claimer := d.IssueClaimer
	if claimer == nil && args["candidates"] == nil {
		claimer = defaultGHIssueClaimer
	}
	if claimer != nil {
		if err := claimer(ctx, cwd, chosen.Number, agentID, strArg(args, "branch", "")); err != nil {
			return WorkClaimResult{}, fmt.Errorf("a2a_request_work claim: GitHub 담당 등록 실패(%s): %w", issueRef, err)
		}
	}
	return WorkClaimResult{
		Request:       req,
		Issue:         chosen,
		PriorityLabel: prioLabel,
		Announcement:  msg,
	}, nil
}

func (d *Dispatcher) resolveClaimCandidates(ctx context.Context, args map[string]any, cwd string) ([]board.OpenIssue, error) {
	if raw, ok := args["candidates"]; ok && raw != nil {
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("candidates 직렬화 실패: %w", err)
		}
		var out []board.OpenIssue
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("candidates 형식 오류: %w", err)
		}
		return out, nil
	}
	lister := d.IssueLister
	if lister == nil {
		lister = defaultGHIssueLister
	}
	return lister(ctx, cwd)
}

func defaultGHIssueLister(ctx context.Context, cwd string) ([]board.OpenIssue, error) {
	cmd := exec.CommandContext(ctx, "gh", "issue", "list", "--state", "open", "--limit", "50", "--json", "number,title,labels,body")
	if cwd != "" {
		cmd.Dir = cwd
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh issue list 실행 실패: %w", err)
	}
	var raw []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("gh issue list 파싱 실패: %w", err)
	}
	issues := make([]board.OpenIssue, 0, len(raw))
	for _, r := range raw {
		labels := make([]string, 0, len(r.Labels))
		for _, l := range r.Labels {
			labels = append(labels, l.Name)
		}
		issues = append(issues, board.OpenIssue{Number: r.Number, Title: r.Title, Body: r.Body, Labels: labels})
	}
	return issues, nil
}

func defaultGHIssueClaimer(ctx context.Context, cwd string, issueNumber int, agentID, branch string) error {
	num := strconv.Itoa(issueNumber)
	edit := exec.CommandContext(ctx, "gh", "issue", "edit", num, "--add-label", "owner:"+agentID)
	if cwd != "" {
		edit.Dir = cwd
	}
	if out, err := edit.CombinedOutput(); err != nil {
		return fmt.Errorf("gh issue edit 실패: %s: %w", strings.TrimSpace(string(out)), err)
	}
	commentBody := fmt.Sprintf("담당: %s\n브랜치: %s\n워크트리: %s\n상태: 착수 (지휘자 미응답 자율 집기 #112)", agentID, branch, cwd)
	comment := exec.CommandContext(ctx, "gh", "issue", "comment", num, "--body", commentBody)
	if cwd != "" {
		comment.Dir = cwd
	}
	if out, err := comment.CombinedOutput(); err != nil {
		return fmt.Errorf("gh issue comment 실패: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}
