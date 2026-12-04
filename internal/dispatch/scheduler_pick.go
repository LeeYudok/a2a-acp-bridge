package dispatch

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func (d *Dispatcher) pickAgentForTask(ctx context.Context, t board.Task, cards []agents.Card, cfg jobsConfig, eval *board.QueueEvalContext) (board.QueueAssignment, string, string) {
	candidates := candidateCards(t.Queue, cards)
	if len(candidates) == 0 {
		return board.QueueAssignment{}, board.ReasonNoCapableAgent, "조건에 맞는 등록 에이전트 없음"
	}
	var sawPool, sawQuota, sawPerm bool
	var poolDetail, quotaDetail, permDetail, capDetail string
	for _, card := range candidates {
		assign, reason, detail := d.checkCardEligibility(ctx, card, t, cfg, eval)
		if assign.Agent != "" {
			return assign, "", ""
		}
		switch reason {
		case board.ReasonPoolFull:
			sawPool, poolDetail = true, detail
		case board.ReasonQuotaLimited:
			sawQuota, quotaDetail = true, detail
		case board.ReasonPermissionDenied:
			sawPerm, permDetail = true, detail
		default:
			if capDetail == "" {
				capDetail = detail
			}
		}
	}
	switch {
	case sawPool:
		return board.QueueAssignment{}, board.ReasonPoolFull, poolDetail
	case sawQuota:
		return board.QueueAssignment{}, board.ReasonQuotaLimited, quotaDetail
	case sawPerm:
		return board.QueueAssignment{}, board.ReasonPermissionDenied, permDetail
	default:
		if capDetail == "" {
			capDetail = "실행 가능한 에이전트 없음"
		}
		return board.QueueAssignment{}, board.ReasonNoCapableAgent, capDetail
	}
}

func candidateCards(q *board.TaskQueue, cards []agents.Card) []agents.Card {
	byID := make(map[string]agents.Card, len(cards))
	for _, c := range cards {
		byID[c.ID] = c
	}
	if len(q.Agents) > 0 {
		out := make([]agents.Card, 0, len(q.Agents))
		for _, id := range q.Agents {
			if c, ok := byID[id]; ok {
				out = append(out, c)
			}
		}
		return out
	}
	out := append([]agents.Card(nil), cards...)
	sort.SliceStable(out, func(i, j int) bool {
		return availabilityRank(out[i].Availability) < availabilityRank(out[j].Availability)
	})
	return out
}

func availabilityRank(avail string) int {
	switch avail {
	case "available":
		return 0
	case "unknown", "":
		return 1
	case "limited":
		return 2
	default:
		return 3
	}
}

func (d *Dispatcher) checkCardEligibility(ctx context.Context, card agents.Card, t board.Task, cfg jobsConfig, eval *board.QueueEvalContext) (board.QueueAssignment, string, string) {
	if !card.Executable || card.Executor == nil || len(card.Executor.Command) == 0 {
		return board.QueueAssignment{}, board.ReasonNoCapableAgent, fmt.Sprintf("%s 실행기 미설정", card.ID)
	}
	if reason, detail := checkAvailability(card, eval); reason != "" {
		return board.QueueAssignment{}, reason, detail
	}
	for _, capName := range t.Queue.RequiredCapabilities {
		if !card.Capabilities[capName] {
			return board.QueueAssignment{}, board.ReasonNoCapableAgent, fmt.Sprintf("%s 역량 부족(%s)", card.ID, capName)
		}
	}
	spec, permErr := d.buildQueuedJobSpec(ctx, card, t, cfg)
	if permErr != nil {
		return board.QueueAssignment{}, board.ReasonPermissionDenied, fmt.Sprintf("%s 권한 불가", card.ID)
	}
	if _, _, err := d.backendFor(card.ID, spec); err != nil {
		return board.QueueAssignment{}, board.ReasonNoCapableAgent, fmt.Sprintf("%s 실행기 준비 불가", card.ID)
	}
	if eval.IsBusy(card.ID) {
		return board.QueueAssignment{}, board.ReasonPoolFull, fmt.Sprintf("%s 작업 실행 중(유휴 슬롯 대기)", card.ID)
	}
	if !eval.HasSlot(card.ID) {
		return board.QueueAssignment{}, board.ReasonPoolFull, fmt.Sprintf("%s 풀 상한 도달", card.ID)
	}
	return board.QueueAssignment{Agent: card.ID, Job: spec}, "", ""
}

func checkAvailability(card agents.Card, eval *board.QueueEvalContext) (string, string) {
	if card.Availability == "unavailable" {
		return board.ReasonQuotaLimited, fmt.Sprintf("%s 비가용 상태", card.ID)
	}
	if card.Availability == "limited" && card.ResumeAt != "" {
		if resumeAt, err := time.Parse(time.RFC3339, card.ResumeAt); err == nil && float64(resumeAt.UnixNano())/1e9 > eval.Now() {
			return board.ReasonQuotaLimited, fmt.Sprintf("%s 사용량 제한 중", card.ID)
		}
	}
	if eval.CooldownUntil(card.ID) > 0 {
		return board.ReasonQuotaLimited, fmt.Sprintf("%s 사용량 한도(쿨다운) 대기 중", card.ID)
	}
	return "", ""
}

func (d *Dispatcher) buildQueuedJobSpec(ctx context.Context, card agents.Card, t board.Task, cfg jobsConfig) (board.TaskJob, error) {
	q := t.Queue
	if q.HoldLease {
		if actor := d.PrivilegedActor(ctx); actor == "" || actor == "user" || actor != t.Creator {
			return board.TaskJob{}, fmt.Errorf("hold_lease 권한 없음")
		}
	}
	if card.Executor.Type == "codex" {
		if err := d.checkCodexSandbox(ctx, q.Sandbox); err != nil {
			return board.TaskJob{}, err
		}
	}
	cwd := q.Cwd
	if cwd == "" {
		cwd = d.DefaultCwd
	}
	resume := q.Resume
	if resume == "" {
		resume = board.ResumeSession
	}
	attempts := resolveQueuedAttempts(q.MaxAttempts, cfg.MaxAttempts)
	untilDone := card.Executor.Type != "command"
	if q.UntilDone != nil {
		untilDone = *q.UntilDone
	}
	requireEv := cfg.requireEvidence()
	if q.RequireEvidence != nil {
		requireEv = *q.RequireEvidence
	}
	judgeMode, judgeAgents := resolveQueuedJudge(q.Judge, cfg)
	spec := board.TaskJob{
		Agent:          card.ID,
		Prompt:         q.Prompt,
		Cwd:            cwd,
		Mode:           q.Mode,
		Sandbox:        q.Sandbox,
		PermissionMode: q.PermissionMode,
		ReadOnly:       q.ReadOnly || q.Sandbox == "read-only" || q.PermissionMode == "plan" || q.Mode == "plan",
		Model:          q.Model,
		Verify:         q.Verify,
		Resume:         resume,
		HoldLease:      q.HoldLease,
		UntilDone:      untilDone,
		StallTimeout:   cfg.StallTimeout,
		Phase:          board.JobRunning,
		MaxAttempts:    attempts,
		Judge:          judgeMode,
		JudgeAgents:    slices.Clone(judgeAgents),
		SkipEvidence:   !requireEv,
		Fallback:       d.queuedFallback(card.ID, q.Fallback, cfg),
	}
	if card.Executor.Type != "acp" {
		spec.Mode = ""
	}
	return spec, nil
}

func resolveQueuedAttempts(explicit, cfgMax int) int {
	if explicit > 0 {
		return explicit
	}
	if cfgMax > 0 {
		return cfgMax
	}
	return defaultJobAttempts
}

func resolveQueuedJudge(explicit string, cfg jobsConfig) (string, []string) {
	mode := explicit
	if mode == "" {
		mode = cfg.Judge
	}
	if mode == "" {
		mode = judgeAuto
	}
	agentsList := cfg.JudgeAgents
	if len(agentsList) == 0 {
		agentsList = cfg.DefaultFallback
	}
	return mode, agentsList
}

func (d *Dispatcher) queuedFallback(agentID string, explicit []string, cfg jobsConfig) []string {
	src := explicit
	if len(src) == 0 {
		src = cfg.DefaultFallback
	}
	var out []string
	for _, id := range src {
		if id == agentID || id == "none" || id == "off" || slices.Contains(out, id) {
			continue
		}
		if _, _, err := d.backendFor(id, emptyJob); err == nil {
			out = append(out, id)
		}
	}
	return out
}
