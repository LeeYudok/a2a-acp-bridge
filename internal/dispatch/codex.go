package dispatch

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/LeeYudok/dok3-orchestrator/internal/board"

	"github.com/LeeYudok/dok3-orchestrator/internal/agents"

	"github.com/LeeYudok/dok3-orchestrator/internal/codex"
)

// CodexDelegateResult 는 a2a_delegate_to_codex 응답이다
type CodexDelegateResult struct {
	Agent        string   `json:"agent"`
	Protocol     string   `json:"protocol"`
	ThreadID     string   `json:"thread_id"`
	SessionName  string   `json:"session_name,omitempty"`
	TaskID       string   `json:"task_id,omitempty"`
	Response     string   `json:"response"`
	AllMessages  []string `json:"all_messages"`
	BoardWarning string   `json:"board_warning,omitempty"`
	Async        bool     `json:"async,omitempty"`
}

const codexProtocol = "Codex-JSONL-exec"

type codexTurn struct {
	from, target, cwd, sandbox, prompt, tid, sessionName, taskID string
	command                                                      []string
}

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
	turn := codexTurn{
		command:     command,
		from:        d.caller(args),
		target:      target,
		cwd:         cwd,
		tid:         tid,
		sandbox:     sandbox,
		prompt:      strArg(args, "prompt", ""),
		sessionName: sessionName,
	}

	msg, err := d.startDelegation(ctx, args, &turn.cwd, turn.from, target, turn.prompt, turn.tid)
	if err != nil {
		return CodexDelegateResult{}, err
	}
	turn.taskID = msg.TaskID
	if !boolArg(args, "async", false) {
		return d.executeCodexTurn(ctx, turn)
	}
	d.asyncWG.Add(1)
	go func() {
		defer d.asyncWG.Done()
		actx, cancel := d.asyncContext()
		defer cancel()
		_, _ = d.executeCodexTurn(actx, turn)
	}()
	return CodexDelegateResult{
		Agent:       turn.target,
		Protocol:    codexProtocol,
		ThreadID:    turn.tid,
		SessionName: turn.sessionName,
		TaskID:      turn.taskID,
		AllMessages: []string{},
		Async:       true,
	}, nil
}

func (d *Dispatcher) executeCodexTurn(ctx context.Context, t codexTurn) (CodexDelegateResult, error) {
	stopHeartbeat := d.keepDelegationAlive(ctx, t.taskID)
	defer stopHeartbeat()
	release, err := d.guardCheckout(t.cwd, t.from, t.target, t.prompt, t.taskID, t.tid)
	if err != nil {
		return CodexDelegateResult{}, err
	}
	defer release()
	sandbox := codex.EffectiveSandbox(t.sandbox, t.tid)
	res, err := codex.RunAgent(ctx, t.cwd, sandbox, t.prompt, t.tid, t.target, t.command)
	if err != nil {
		_, _ = d.Board.UpsertTask(t.from, t.target, t.prompt, "failed", t.taskID, t.tid)
		return CodexDelegateResult{}, err
	}
	if t.sessionName != "" && res.ThreadID != "" {
		_, _ = d.Board.UpsertSession(t.sessionName, t.target, res.ThreadID, t.cwd, sandbox, "")
	}
	warning := ""
	if _, err := d.Board.CompleteDelegation(t.target, t.from, res.Response, t.taskID, res.ThreadID); err != nil {
		warning = err.Error()
	}
	return CodexDelegateResult{
		Agent:        t.target,
		Protocol:     codexProtocol,
		ThreadID:     res.ThreadID,
		SessionName:  t.sessionName,
		TaskID:       t.taskID,
		BoardWarning: warning,
		Response:     res.Response,
		AllMessages:  res.AllMessages,
	}, nil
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
