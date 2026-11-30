package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/gate"
	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

// runPromptTurn 은 turnMu 를 잡고 턴을 실행한다. onSession 은 턴을 예약한 직후(프롬프트 전송 전) 호출된다.
// 취소는 턴 세대 단위로 기록되어, 전송 전 취소는 프롬프트를 보내지 않고 cancelled 로 끝난다(#58·#59).
func (w *worker) runPromptTurn(ctx context.Context, promptText string, reused bool, mode, model string, onSession func(string)) (TurnResult, error) {
	w.turnMu.Lock()
	defer w.turnMu.Unlock()

	if ctx.Err() != nil {
		return TurnResult{}, context.Cause(ctx)
	}
	ctx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	active := &turnControl{cancel: cancelTurn, done: ctx.Done()}
	w.activeTurn.Store(active)
	w.activePrompt.Store(true)
	turnDone := make(chan struct{})
	defer func() {
		close(turnDone)
		w.activePrompt.Store(false)
		w.activeTurn.Store(nil)
	}()
	// Give session/cancel a chance to finish. A wedged worker must also unblock reads.
	forceCtx, cancel := context.WithCancel(context.Background())
	stopForce := w.killOnCancel(forceCtx)
	defer func() {
		stopForce()
		cancel()
	}()
	stopGrace := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(turnwatch.PipeWait)
		defer timer.Stop()
		select {
		case <-turnDone:
		case <-timer.C:
			cancel()
		}
	})
	defer stopGrace()
	go func() {
		select {
		case <-ctx.Done():
			w.sendCancel(active)
		case <-turnDone:
		}
	}()
	if onSession != nil {
		onSession(w.sessionID)
	}
	res := TurnResult{SessionID: w.sessionID, ToolCalls: []string{}, ReusedProcess: reused}
	text, tools, stopReason, err := w.runTurnBody(ctx, promptText, mode, model)
	if active.explicit.Load() {
		res.StopReason, res.ExplicitCancel = "cancelled", true
		return res, nil
	}
	if err != nil {
		return TurnResult{}, err
	}
	w.turnCount.Add(1)
	res.Response, res.ToolCalls, res.StopReason = text, tools, stopReason
	return res, nil
}

// runTurnBody 는 모드·모델 적용과 프롬프트를 실행한다. 취소된 턴의 오류는 cancelled 로 바꿔
// 재사용 워커 재시도가 취소된 프롬프트를 다시 실행하지 않게 한다.
func (w *worker) runTurnBody(ctx context.Context, promptText, mode, model string) (string, []string, string, error) {
	if ctx.Err() != nil {
		return "", []string{}, "cancelled", nil
	}
	err := w.applyTurnOptionsLocked(mode, model)
	if err == nil {
		var text, stop string
		var tools []string
		text, tools, stop, err = w.promptWithGate(ctx, promptText)
		if err == nil {
			return text, tools, stop, nil
		}
	}
	if w.turnCancelled() {
		return "", []string{}, "cancelled", nil
	}
	return "", nil, "", err
}

// promptWithGate 는 프롬프트를 보내고, 개인 게이트가 답을 요구하면 후속 프롬프트를 한 번 더 보낸다.
// 어느 단계든 취소되면 후속을 보내지 않고 stopReason 을 cancelled 로 유지한다.
func (w *worker) promptWithGate(ctx context.Context, promptText string) (string, []string, string, error) {
	text, tools, stopReason, err := w.promptOnce(ctx, promptText)
	if err != nil || stopReason == "cancelled" {
		return text, tools, stopReason, err
	}
	user := gate.ActiveUser(w.cwd)
	if user == "" || !gate.NeedsReply(text) {
		return text, tools, stopReason, nil
	}
	t2, tc2, sr2, err2 := w.promptOnce(ctx, gate.Followup(user, promptText))
	switch {
	case sr2 == "cancelled":
		return t2, tc2, sr2, nil
	case err2 != nil && w.turnCancelled():
		return "", nil, "cancelled", nil
	case err2 != nil:
		return text, tools, stopReason, nil
	case t2 != "":
		return t2, tc2, sr2, nil
	}
	return text, tools, stopReason, nil
}

func (w *worker) promptOnce(ctx context.Context, text string) (string, []string, string, error) {
	reqID := int(w.nextReqID.Add(1))
	raw, msgText, tools, err := w.sendPromptRPC(ctx, reqID, map[string]any{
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
	if res.StopReason == "" && w.turnCancelled() {
		res.StopReason = "cancelled"
	}
	return msgText, tools, res.StopReason, nil
}

// errCancelledBeforeSend 는 session/prompt 를 보내기 전에 취소가 들어왔음을 뜻한다
var errCancelledBeforeSend = errors.New("프롬프트 전송 전 취소됨")

// sendPromptRPC 는 writeMu 안에서 취소 여부를 확인하고 session/prompt 를 보낸다.
// 취소된 턴은 프롬프트 전송 전에 여기서 걸러진다.
func (w *worker) sendPromptRPC(ctx context.Context, reqID int, params any) (json.RawMessage, string, []string, error) {
	req := map[string]any{"jsonrpc": "2.0", "id": reqID, "method": "session/prompt", "params": params}
	w.writeMu.Lock()
	if w.turnCancelled() {
		w.writeMu.Unlock()
		return nil, "", nil, errCancelledBeforeSend
	}
	err := writeJSONRPC(w.stdin, req)
	w.writeMu.Unlock()
	if err != nil {
		return nil, "", nil, err
	}
	return w.readUntilResponse(reqID, false, func() { turnwatch.Report(ctx, "") })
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
	return w.readUntilResponse(reqID, suppressUpdates, nil)
}

func (w *worker) readUntilResponse(reqID int, suppressUpdates bool, progress func()) (json.RawMessage, string, []string, error) {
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
			if appendUpdateFields(env.Params, &chunks, &tools) && progress != nil {
				progress()
			}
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
	return replyToAgentRequest(w.stdin, env, w.turnCancelled())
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
