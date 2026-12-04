package dispatch

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/codex"
)

// CodexDelegateResult 는 a2a_delegate_to_codex 응답이다
type CodexDelegateResult struct {
	Agent        string              `json:"agent"`
	Protocol     string              `json:"protocol"`
	ThreadID     string              `json:"thread_id"`
	SessionName  string              `json:"session_name,omitempty"`
	TaskID       string              `json:"task_id,omitempty"`
	GroupID      string              `json:"group_id,omitempty"`
	ReviewGroup  *ReviewGroupSummary `json:"review_group,omitempty"`
	Response     string              `json:"response"`
	AllMessages  []string            `json:"all_messages"`
	BoardWarning string              `json:"board_warning,omitempty"`
	Async        bool                `json:"async,omitempty"`
}

const codexProtocol = "Codex-JSONL-exec"

func (d *Dispatcher) callDelegateCodex(ctx context.Context, args map[string]any) (CodexDelegateResult, error) {
	target := strArg(args, "agent", os.Getenv("A2A_CODEX_AGENT_ID"))
	if target == "" {
		target = "codex"
	}
	cards := agents.Cards()
	command, err := codexCommand(cards, target)
	if err != nil {
		return CodexDelegateResult{}, err
	}
	sessionName := strArg(args, "session_name", "")
	tid, cwd := d.resolveAgentSession(target, args, "thread_id")
	sandbox := strArg(args, "sandbox", "")
	if sandbox == "" && sessionName != "" {
		if rec, err := d.Board.ResolveSession(sessionName, target); err == nil {
			sandbox = rec.Mode
		}
	}
	if err := d.checkCodexSandbox(ctx, sandbox); err != nil {
		return CodexDelegateResult{}, err
	}
	// 시작할 때 정한 샌드박스를 끝까지 쓴다. 생략하면 EffectiveSandbox 가 후속 턴에서 read-only 로 바꾸기 때문이다.
	sandbox = codex.EffectiveSandbox(sandbox, tid)
	t := agyTurn{from: d.caller(args), cwd: cwd, sid: tid, prompt: strArg(args, "prompt", ""), sessionName: sessionName, mode: sandbox}
	res, err := d.startJob(ctx, args, target, codexBackend{target: target, sandbox: sandbox, command: command}, t, jobExtra{sandbox: sandbox})
	return codexResult(res), err
}

func codexResult(r AgyDelegateResult) CodexDelegateResult {
	msgs := r.extra.AllMessages
	if msgs == nil {
		msgs = []string{}
	}
	return CodexDelegateResult{
		Agent: r.Agent, Protocol: r.Protocol, ThreadID: r.SessionID, SessionName: r.SessionName, TaskID: r.TaskID,
		GroupID: r.GroupID, ReviewGroup: r.ReviewGroup,
		Response: r.Response, AllMessages: msgs, BoardWarning: r.BoardWarning, Async: r.Async,
	}
}

func codexCommand(cards []agents.Card, target string) ([]string, error) {
	for _, card := range cards {
		if card.ID != target {
			continue
		}
		if card.Executor != nil {
			if card.Executor.Type != "codex" {
				break
			}
			if target != "codex" || !slices.Equal(card.Executor.Command, []string{"codex"}) || len(card.Command) > 0 {
				return card.Executor.Command, nil
			}
		}
		return nil, nil
	}
	return nil, fmt.Errorf("등록된 Codex 에이전트가 아닙니다: %q", target)
}

func (d *Dispatcher) checkCodexSandbox(ctx context.Context, sandbox string) error {
	switch sandbox {
	case "", "read-only", "workspace-write":
		return nil
	case "danger-full-access":
		if os.Getenv("A2A_ALLOW_YOLO") != "1" {
			return fmt.Errorf("danger-full-access requires A2A_ALLOW_YOLO=1")
		}
		actor := d.PrivilegedActor(ctx)
		if actor == agents.User {
			return nil
		}
		lease, err := d.Board.GetCoordinator()
		if err != nil {
			return err
		}
		if actor != "" && board.CoordinatorStatus(lease, time.Now()) == "active" && lease.Leader == actor {
			return nil
		}
		return fmt.Errorf("danger-full-access requires the active coordinator or user")
	default:
		return fmt.Errorf("unsupported Codex sandbox %q", sandbox)
	}
}
