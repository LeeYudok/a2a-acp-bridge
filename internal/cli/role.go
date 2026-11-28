package cli

import (
	"context"
	"fmt"

	"github.com/LeeYudok/dok3-orchestrator/internal/dispatch"
)

func runRoleCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	args := map[string]any{}
	switch {
	case len(rest) == 1 && rest[0] == "list":
		args["action"] = "list"
	case len(rest) == 2 && rest[0] == "clear":
		args["action"], args["agent"] = "clear", rest[1]
	case len(rest) == 3 && rest[0] == "set":
		args["action"], args["agent"], args["role"] = "set", rest[1], rest[2]
	default:
		return fmt.Errorf("usage: role list | role clear <agent> | role set <agent> <role>")
	}
	if d.PoolActor == "" {
		ctx = dispatch.WithPrivilegedActor(ctx, "user")
	}
	res, err := d.CallTool(ctx, "a2a_agent_role", args)
	return printResult(res, err)
}
