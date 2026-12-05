package cli

import (
	"flag"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runAuditCmd(d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	limit := fs.Int("limit", 50, "조회할 최근 감사 기록 수 (0이면 전체)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	entries, err := d.Board.ReadAudit(*limit)
	return printResult(map[string]any{"entries": entries}, err)
}
