package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runCoordCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	if len(rest) == 0 {
		return runCoordAction(ctx, d, "status", nil)
	}
	action := rest[0]
	if strings.HasPrefix(action, "-") {
		return runCoordAction(ctx, d, "status", rest)
	}
	return runCoordAction(ctx, d, action, rest[1:])
}

func mapCoordAction(action string) string {
	switch action {
	case "deputy":
		return "set_deputy"
	case "succession":
		return "set_succession"
	case "check":
		return "check_absence"
	default:
		return action
	}
}

func runCoordAction(ctx context.Context, d *dispatch.Dispatcher, action string, rest []string) error {
	mapped := mapCoordAction(action)
	fs := flag.NewFlagSet("coord "+action, flag.ContinueOnError)
	agentID := fs.String("agent", "", "실행 주체 에이전트 ID (기본: A2A_AGENT_ID 또는 user)")
	toAgent := fs.String("to", "", "대상 에이전트 ID (assign·handoff·deputy 전용)")
	by := fs.String("by", "", "운영자 지정 주체 (assign·succession 에서 user 지정)")
	clearFlag := fs.Bool("clear", false, "지정 부지휘자 해제 (deputy 전용)")
	expectedTerm := fs.Uint64("expected-term", 0, "CAS 검증용 현재 term 번호")
	ttl := fs.Duration("ttl", board.DefaultLeaseTTL, "리스 유효 시간 (예: 60m, 15m)")
	reason := fs.String("reason", "", "지정·승계·이양·부지휘자·선점 사유 (coordinator_capable=false force 우회 시 필수)")
	agentsList := fs.String("agents", "", "활성 에이전트 또는 승계 우선순위 목록 (쉼표 구분, 예: agy,codex,claude,hermes)")
	orderList := fs.String("order", "", "승계 우선순위 목록 (set_succession 전용, 쉼표 구분)")
	availability := fs.String("availability", "", "에이전트 가용성 (available|limited|unavailable|unknown)")
	resumeAt := fs.String("resume-at", "", "가용성 재개 시각 (RFC3339)")
	statusReason := fs.String("status-reason", "", "가용성 상태 사유")
	force := fs.Bool("force", false, "coordinator_capable=false 대상 강제 허용 (reason 필수). 비지휘자의 강제 승계는 거절됨")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *ttl <= 0 && mapped != "handoff" && mapped != "accept" && mapped != "succeed" && mapped != "status" && mapped != "set_deputy" && mapped != "set_succession" && mapped != "check_absence" {
		return fmt.Errorf("coord %s: ttl 은 0보다 커야 합니다: %s", action, *ttl)
	}

	target := *toAgent
	if target == "" && !*clearFlag && fs.NArg() > 0 && (mapped == "assign" || mapped == "set_deputy") {
		target = fs.Arg(0)
	}
	if *clearFlag && mapped == "set_deputy" {
		target = ""
	}
	list := *agentsList
	if list == "" && fs.NArg() > 0 && mapped == "set_succession" {
		list = strings.Join(fs.Args(), ",")
	}

	var err error
	ctx, err = coordActorContext(ctx, d, mapped, *by, *agentID)
	if err != nil {
		return err
	}

	args := map[string]any{
		"action":        mapped,
		"agent_id":      *agentID,
		"to_agent":      target,
		"ttl_seconds":   int(*ttl / time.Second),
		"reason":        *reason,
		"force":         *force,
		"availability":  *availability,
		"resume_at":     *resumeAt,
		"status_reason": *statusReason,
	}
	if mapped != "heartbeat" || explicitFlag(fs, "expected-term", "set") != "" {
		args["expected_term"] = *expectedTerm
	}
	if list != "" {
		if mapped == "set_succession" {
			args["succession"] = list
		} else {
			args["active_agents"] = list
		}
	}
	if *orderList != "" {
		args["succession_order"] = *orderList
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_coordinator_lease", args)
	return printResult(res, err)
}

func coordActorContext(ctx context.Context, d *dispatch.Dispatcher, mapped, by, agentFlag string) (context.Context, error) {
	switch mapped {
	case "assign", "set_succession":
		if by != "" && by != "user" {
			return ctx, fmt.Errorf("coord %s: --by 는 user 여야 합니다: %w", mapped, board.ErrCoordForbidden)
		}
		if d.PoolActor == "user" {
			return ctx, nil
		}
		if d.PoolActor != "" {
			return ctx, nil
		}
		if by == "user" {
			return dispatch.WithPrivilegedActor(ctx, "user"), nil
		}
		return ctx, fmt.Errorf("coord %s: 운영자 지정에는 --by user 가 필요합니다: %w", mapped, board.ErrCoordForbidden)
	case "set_deputy":
		if d.PoolActor != "" {
			return ctx, nil
		}
		if by == "user" || agentFlag == "" || agentFlag == "user" {
			return dispatch.WithPrivilegedActor(ctx, "user"), nil
		}
		return dispatch.WithPrivilegedActor(ctx, agentFlag), nil
	default:
		return ctx, nil
	}
}
