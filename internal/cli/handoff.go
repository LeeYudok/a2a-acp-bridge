package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runHandoffCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("handoff: status|initiate|respond 서브커맨드가 필요합니다")
	}
	action := rest[0]
	args := rest[1:]
	if strings.HasPrefix(action, "-") {
		action, args = "status", rest
	}
	fs := flag.NewFlagSet("handoff "+action, flag.ContinueOnError)
	taskID := fs.String("task-id", "", "대상 태스크 ID")
	handoffID := fs.String("handoff-id", "", "인계 ID (respond 전용)")
	from := fs.String("from", "", "발신 에이전트 ID")
	agent := fs.String("agent", "", "응답 에이전트 ID (respond 전용)")
	to := fs.String("to", "", "우선 후보 에이전트 ID (initiate 선택)")
	candidates := fs.String("candidates", "", "후보 에이전트 목록 (쉼표 구분)")
	metric := fs.String("metric", "manual", "트리거 지표 (context|account|manual)")
	reason := fs.String("reason", "", "인계 또는 응답 사유")
	accept := fs.Bool("accept", false, "인수 수락 여부 (respond 전용)")
	waitAck := fs.Bool("wait-ack", false, "제안만 남기고 respond 응답 대기 (initiate 전용)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tid := *taskID
	if tid == "" && fs.NArg() > 0 {
		tid = fs.Arg(0)
	}
	if tid == "" {
		return fmt.Errorf("handoff %s: -task-id 또는 태스크 ID 인자가 필요합니다", action)
	}
	params := map[string]any{
		"action":         action,
		"task_id":        tid,
		"handoff_id":     *handoffID,
		"from_agent":     *from,
		"agent_id":       *agent,
		"to_agent":       *to,
		"trigger_metric": *metric,
		"reason":         *reason,
		"accept":         *accept,
		"wait_for_ack":   *waitAck,
	}
	if *candidates != "" {
		params["candidates"] = *candidates
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_handoff", params)
	return printResult(res, err)
}
