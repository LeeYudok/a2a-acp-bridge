package dispatch

import (
	"context"
	"fmt"
	"maps"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
)

// CommandDelegateResult 는 범용 CLI 명령 위임 결과다.
type CommandDelegateResult struct {
	Agent        string              `json:"agent"`
	Protocol     string              `json:"protocol"`
	TaskID       string              `json:"task_id,omitempty"`
	GroupID      string              `json:"group_id,omitempty"`
	ReviewGroup  *ReviewGroupSummary `json:"review_group,omitempty"`
	Response     string              `json:"response"`
	BoardWarning string              `json:"board_warning,omitempty"`
	Async        bool                `json:"async,omitempty"`
}

func (d *Dispatcher) callDelegateAgent(ctx context.Context, args map[string]any) (any, error) {
	agentID := strArg(args, "agent_id", "")
	if agentID == "" {
		return nil, fmt.Errorf("a2a_delegate_to_agent: agent_id 가 필요합니다")
	}
	card, ok := agents.Find(agentID)
	if !ok {
		return nil, fmt.Errorf("등록되지 않은 에이전트 ID: %s", agentID)
	}
	if !card.Executable || card.Executor == nil || len(card.Executor.Command) == 0 {
		return nil, fmt.Errorf("에이전트 %q 에 실행 가능한 executor 가 설정되지 않았습니다", agentID)
	}
	switch card.Executor.Type {
	case "pi":
		return d.callDelegatePi(ctx, card, args)
	case "codex":
		args = maps.Clone(args)
		args["agent"] = card.ID
		return d.callDelegateCodex(ctx, args)
	case "claude":
		return d.callDelegateClaude(ctx, args)
	case "acp":
		if card.ID == "agy" {
			return d.callDelegateAgy(ctx, args)
		}
		return d.callDelegateExtraACP(ctx, card, args)
	case "command":
		return d.callDelegateCommand(ctx, card, args)
	default:
		return nil, fmt.Errorf("지원하지 않는 executor.type %q (에이전트: %s)", card.Executor.Type, agentID)
	}
}

func (d *Dispatcher) getExtraPool(card agents.Card) *acp.SessionPool {
	d.extraPoolsMu.Lock()
	defer d.extraPoolsMu.Unlock()
	if d.extraPools == nil {
		d.extraPools = make(map[string]*acp.SessionPool)
	}
	if p, ok := d.extraPools[card.ID]; ok {
		return p
	}
	p := acp.NewSessionPool(card.Executor.Command)
	d.extraPools[card.ID] = p
	return p
}

func (d *Dispatcher) callDelegateExtraACP(ctx context.Context, card agents.Card, args map[string]any) (AgyDelegateResult, error) {
	return d.delegateACP(ctx, card.ID, d.getExtraPool(card), args)
}

func (d *Dispatcher) callDelegateCommand(ctx context.Context, card agents.Card, args map[string]any) (CommandDelegateResult, error) {
	if v, ok := args["until_done"]; !ok || v == nil {
		args = maps.Clone(args)
		args["until_done"] = false // 일회성 CLI 는 완료 표시 계약을 모를 수 있어 기본으로 끈다
	}
	// command 실행기도 sandbox·mode·permission 인자를 받아 읽기 전용 리뷰로 분류되게 한다(#96).
	t := agyTurn{from: d.caller(args), cwd: strArg(args, "cwd", d.DefaultCwd), prompt: strArg(args, "prompt", ""), mode: strArg(args, "mode", "")}
	extra := jobExtra{sandbox: strArg(args, "sandbox", ""), permissionMode: strArg(args, "permission_mode", "")}
	res, err := d.startJob(ctx, args, card.ID, commandBackend{card: card}, t, extra)
	return CommandDelegateResult{
		Agent: res.Agent, Protocol: res.Protocol, TaskID: res.TaskID, GroupID: res.GroupID, ReviewGroup: res.ReviewGroup,
		Response: res.Response, BoardWarning: res.BoardWarning, Async: res.Async,
	}, err
}
