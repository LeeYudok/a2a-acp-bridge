package dispatch

import (
	"context"
	"fmt"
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
	intent := strArg(args, "intent", "delegate")
	taskID := strArg(args, "task_id", "")
	replyTo := strArg(args, "reply_to", "")
	if replyTo != "" {
		orig, err := d.Board.LookupMessage(replyTo)
		if err != nil {
			return nil, err
		}
		if taskID != "" && taskID != orig.TaskID {
			return nil, fmt.Errorf("a2a_send_message: task_id %s 와 reply_to %s 의 task_id %s 가 다릅니다", taskID, replyTo, orig.TaskID)
		}
		if to == "" {
			to = orig.FromAgent
		}
	}
	if to == "" {
		to = "codex"
	}
	if intent == "reply" && taskID == "" && replyTo == "" {
		warnings = append(warnings, "reply 에 task_id·reply_to 가 없어 새 작업으로 기록됩니다. 원 메시지의 reply_to 를 주세요(#95)")
	}
	missing := board.CheckMessageContract(intent, content)
	if len(missing) > 0 {
		switch board.MessageContract() {
		case board.ContractEnforce:
			return nil, fmt.Errorf("a2a_send_message(%s): %w: %s — `dok3orchestrator msg-template` 로 틀을 받으세요", intent, board.ErrContractMissing, strings.Join(missing, ", "))
		case board.ContractWarn:
			warnings = append(warnings, "contract: missing "+strings.Join(missing, ", "))
		}
	}

	var (
		msg board.Message
		err error
	)
	if replyTo != "" {
		msg, err = d.Board.SendReplyContext(ctx, from, to, content, intent, replyTo)
	} else {
		msg, err = d.Board.SendMessageContext(ctx, from, to, content, intent, taskID)
	}
	if err != nil {
		return nil, err
	}
	msg.Warnings = warnings
	return msg, nil
}
