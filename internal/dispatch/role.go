package dispatch

import (
	"context"
	"fmt"
)

func roleTool() ToolSchema {
	return ToolSchema{
		Name:        "a2a_agent_role",
		Description: "에이전트 역할을 조회하거나 지정합니다.",
		InputSchema: objectSchema(map[string]any{
			"action": enumProp([]string{"set", "clear", "list"}),
			"agent":  strProp("에이전트 ID"),
			"role":   strProp("한 줄 역할 문구 (최대 120자)"),
		}, "action"),
	}
}

func (d *Dispatcher) callAgentRole(ctx context.Context, args map[string]any) (any, error) {
	agent := strArg(args, "agent", "")
	switch strArg(args, "action", "") {
	case "list":
		return d.Board.AgentRoles()
	case "clear":
		return d.Board.SetAgentRoleContext(ctx, d.PrivilegedActor(ctx), agent, "")
	case "set":
		role := strArg(args, "role", "")
		if role == "" {
			return nil, fmt.Errorf("role set requires a role")
		}
		return d.Board.SetAgentRoleContext(ctx, d.PrivilegedActor(ctx), agent, role)
	default:
		return nil, fmt.Errorf("role action must be set, clear, or list")
	}
}
