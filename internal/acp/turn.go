package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3-orchestrator/internal/gate"
)

// runPromptTurn 은 turnMu 를 잡고 턴을 실행한다. onSession 은 턴을 예약한 직후(프롬프트 전송 전) 호출된다.
// 그 사이 들어온 취소는 cancelling 에 남아 있어 프롬프트를 보내지 않고 cancelled 로 끝낸다(#58·#59 리뷰).
func (w *worker) runPromptTurn(ctx context.Context, promptText string, reused bool, mode, model string, onSession func(string)) (TurnResult, error) {
	w.turnMu.Lock()
	defer w.turnMu.Unlock()

	w.beginTurnCancelScope()
	w.activePrompt.Store(true)
	turnDone := make(chan struct{})
	defer func() {
		close(turnDone)
		w.activePrompt.Store(false)
		// 종료 시엔 writeMu 를 기다리지 않는다. 막힌 취소 쓰기가 끝난 턴의 반환을 붙잡지 않게 한다.
		w.turnGen.Add(1)
		w.cancelling.Store(false)
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = w.sendCancel()
		case <-turnDone:
		}
	}()
	if onSession != nil {
		onSession(w.sessionID)
	}
	res := TurnResult{SessionID: w.sessionID, ToolCalls: []string{}, ReusedProcess: reused}
	if err := w.applyTurnOptionsLocked(mode, model); err != nil {
		if w.cancelling.Load() {
			res.StopReason = "cancelled"
			return res, nil
		}
		return TurnResult{}, err
	}

	text, tools, stopReason, err := w.promptWithGate(promptText)
	if err != nil {
		return TurnResult{}, err
	}
	w.turnCount.Add(1)
	res.Response, res.ToolCalls, res.StopReason = text, tools, stopReason
	return res, nil
}

// promptWithGate 는 프롬프트를 보내고, 개인 게이트가 답을 요구하면 후속 프롬프트를 한 번 더 보낸다.
// 어느 단계든 취소되면 후속을 보내지 않고 stopReason 을 cancelled 로 유지한다.
func (w *worker) promptWithGate(promptText string) (string, []string, string, error) {
	text, tools, stopReason, err := w.promptOnce(promptText)
	if err != nil || stopReason == "cancelled" {
		return text, tools, stopReason, err
	}
	user := gate.ActiveUser(w.cwd)
	if user == "" || !gate.NeedsReply(text) {
		return text, tools, stopReason, nil
	}
	t2, tc2, sr2, err2 := w.promptOnce(gate.Followup(user, promptText))
	switch {
	case sr2 == "cancelled":
		return t2, tc2, sr2, nil
	case err2 != nil && w.cancelling.Load():
		return "", nil, "cancelled", nil
	case err2 != nil:
		return text, tools, stopReason, nil
	case t2 != "":
		return t2, tc2, sr2, nil
	}
	return text, tools, stopReason, nil
}

func (w *worker) promptOnce(text string) (string, []string, string, error) {
	reqID := int(w.nextReqID.Add(1))
	raw, msgText, tools, err := w.sendPromptRPC(reqID, map[string]any{
		"sessionId": w.sessionID,
		"prompt":    []map[string]string{{"type": "text", "text": text}},
	})
	if errors.Is(err, errCancelledBeforeSend) {
		return "", nil, "cancelled", nil
	}
	if err != nil {
		return "", nil, "", fmt.Errorf("ACP session/prompt 실패: %w", err)
	}
	var res struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.StopReason == "" && w.cancelling.Load() {
		res.StopReason = "cancelled"
	}
	return msgText, tools, res.StopReason, nil
}

// errCancelledBeforeSend 는 session/prompt 를 보내기 전에 취소가 들어왔음을 뜻한다
var errCancelledBeforeSend = errors.New("프롬프트 전송 전 취소됨")

// sendPromptRPC 는 writeMu 안에서 취소 여부를 확인하고 session/prompt 를 보낸다.
// sendCancel 은 cancelling 을 먼저 세우고 writeMu 를 잡으므로, 취소가 프롬프트보다 먼저 쓰이는 일은 없다.
func (w *worker) sendPromptRPC(reqID int, params any) (json.RawMessage, string, []string, error) {
	req := map[string]any{"jsonrpc": "2.0", "id": reqID, "method": "session/prompt", "params": params}
	w.writeMu.Lock()
	if w.cancelling.Load() {
		w.writeMu.Unlock()
		return nil, "", nil, errCancelledBeforeSend
	}
	err := writeJSONRPC(w.stdin, req)
	w.writeMu.Unlock()
	if err != nil {
		return nil, "", nil, err
	}
	return w.readUntilResponse(reqID, false)
}

func (w *worker) sendRPC(reqID int, method string, params any, suppressUpdates bool) (json.RawMessage, string, []string, error) {
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  method,
		"params":  params,
	}
	w.writeMu.Lock()
	err := writeJSONRPC(w.stdin, req)
	w.writeMu.Unlock()
	if err != nil {
		return nil, "", nil, err
	}
	return w.readUntilResponse(reqID, suppressUpdates)
}

func (w *worker) readUntilResponse(reqID int, suppressUpdates bool) (json.RawMessage, string, []string, error) {
	chunks := []string{}
	tools := []string{}
	for w.reader.Scan() {
		line := strings.TrimSpace(w.reader.Text())
		if line == "" {
			continue
		}
		env, ok := parseEnvelope(line)
		if !ok {
			continue
		}
		if w.replyIfAgentRequest(env) {
			continue
		}
		if !suppressUpdates && env.Method == "session/update" && len(env.Params) > 0 {
			appendUpdateFields(env.Params, &chunks, &tools)
		}
		if env.ID != nil && *env.ID == reqID {
			if env.Error != nil {
				return nil, "", nil, fmt.Errorf("ACP RPC 에러 (%d): %s", env.Error.Code, env.Error.Message)
			}
			return env.Result, strings.TrimSpace(strings.Join(chunks, "")), tools, nil
		}
	}
	if err := w.reader.Err(); err != nil {
		return nil, "", nil, fmt.Errorf("ACP 스트림 읽기 실패: %w", err)
	}
	return nil, "", nil, fmt.Errorf("ACP 프로세스 연결 종료 (reqID=%d)", reqID)
}

func (w *worker) replyIfAgentRequest(env envelope) bool {
	if env.ID == nil || env.Method == "" {
		return false
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return replyToAgentRequest(w.stdin, env, w.cancelling.Load())
}

func (w *worker) applyTurnOptionsLocked(mode, model string) error {
	if mode != "" && w.getMode() != mode {
		if err := w.applyModeLocked(mode); err != nil {
			return fmt.Errorf("ACP 실행 모드(%s) 적용 실패: %w", mode, err)
		}
	}
	if model != "" && w.getModel() != model {
		if err := w.applyModelLocked(model); err != nil {
			return fmt.Errorf("ACP 모델(%s) 적용 실패: %w", model, err)
		}
	}
	return nil
}

func (w *worker) applyModeLocked(modeID string) error {
	reqID := int(w.nextReqID.Add(1))
	_, _, _, err := w.sendRPC(reqID, "session/set_mode", map[string]any{"sessionId": w.sessionID, "modeId": modeID}, false)
	if err == nil {
		w.setModeValue(modeID)
	}
	return err
}

func (w *worker) applyModelLocked(modelID string) error {
	reqID := int(w.nextReqID.Add(1))
	_, _, _, err := w.sendRPC(reqID, "session/set_config_option", map[string]any{"sessionId": w.sessionID, "configId": "model", "value": modelID}, false)
	if err != nil {
		reqID2 := int(w.nextReqID.Add(1))
		_, _, _, err = w.sendRPC(reqID2, "session/set_model", map[string]any{"sessionId": w.sessionID, "modelId": modelID}, false)
	}
	if err == nil {
		w.setModelValue(modelID)
	}
	return err
}
