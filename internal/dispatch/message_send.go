package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// callSendMessage 는 보드 메시지를 보낸다(#95·#102).
// reply_to 가 있으면 원 메시지의 task_id 를 이어 쓰고, 계약 모드가 enforce 면 필수 항목이 빠진 메시지를 거절한다.
func (d *Dispatcher) callSendMessage(ctx context.Context, args map[string]any) (any, error) {
	var warnings []string
	// message_contract 를 현재 jobs.json 기준으로 맞춘다. 설정 오류가 메시지 전송을 막지는 않는다.
	if _, err := loadJobsConfig(); err != nil {
		warnings = append(warnings, "jobs.json 을 읽지 못해 이전 계약 모드("+board.MessageContract()+")로 검사합니다: "+err.Error())
	}
	from := d.caller(args)
	to := strArg(args, "to_agent", "")
	content := strArg(args, "content", "")
	defaultIntent := "delegate"
	taskID := strArg(args, "task_id", "")
	replyTo := strArg(args, "reply_to", "")
	toSession := strArg(args, "to_session", "")
	if toSession != "" {
		registered, err := d.Board.ListAgentSessions(false)
		if err != nil {
			return nil, fmt.Errorf("a2a_send_message: %w", err)
		}
		known := false
		for _, s := range registered {
			if s.SessionID == toSession {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Errorf("a2a_send_message: to_session %s 는 등록되지 않은 대화형 세션입니다(a2a_list_sessions 로 확인하세요): %w", toSession, board.ErrAgentSessionNotFound)
		}
	}
	if replyTo != "" {
		defaultIntent = "reply"
	} else if to == "" {
		to = "codex"
	}
	actor := d.PrivilegedActor(ctx)
	if actor != "" {
		from = actor
	}
	msg, err := d.Board.SendContractMessage(ctx, board.Message{
		FromAgent: from, ToAgent: to, Content: content, Intent: strArg(args, "intent", defaultIntent), TaskID: taskID, ReplyTo: replyTo, ToSession: toSession,
	}, actor == board.OperatorAgent)
	if err != nil {
		return nil, fmt.Errorf("a2a_send_message: %w", err)
	}
	if len(msg.ContractMissing) > 0 {
		warnings = append(warnings, "contract: missing "+strings.Join(msg.ContractMissing, ", "))
		if slices.Contains(msg.ContractMissing, "thread") {
			warnings = append(warnings, "답이 질문과 같은 작업에 이어지지 않았습니다. 원 메시지의 reply_to 를 주세요(#95)")
		}
	}
	msg.Warnings = warnings
	return msg, nil
}
