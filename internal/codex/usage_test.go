package codex

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestParseUsageLineTokenCountShapes(t *testing.T) {
	tests := []struct {
		name           string
		line           string
		wantOK         bool
		wantContextPct *float64
		wantAccountPct *float64
		wantReset      float64
	}{
		{
			name:   "event_msg with both metrics and primary/secondary windows",
			line:   `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":80000,"output_tokens":4000,"total_tokens":84000},"model_context_window":100000},"rate_limits":{"primary":{"used_percent":45,"resets_at":1800000100},"secondary":{"used_percent":91.5,"resets_at":1800009900}}}}`,
			wantOK: true, wantContextPct: ptrFloat(84), wantAccountPct: ptrFloat(91.5), wantReset: 1800009900,
		},
		{
			name:   "context metric only",
			line:   `{"type":"token_count","info":{"last_token_usage":{"input_tokens":75000,"output_tokens":5000},"model_context_window":100000}}`,
			wantOK: true, wantContextPct: ptrFloat(80), wantAccountPct: nil,
		},
		{
			name:   "account metric only with RFC3339 resets_at",
			line:   `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":88,"resets_at":"2026-12-05T10:00:00Z"}}}}`,
			wantOK: true, wantContextPct: nil, wantAccountPct: ptrFloat(88), wantReset: 1796464800,
		},
		{
			name:   "turn.completed without model_context_window or rate_limits is unknown",
			line:   `{"type":"turn.completed","usage":{"input_tokens":1000,"output_tokens":200}}`,
			wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, ok := ParseUsageLine([]byte(tc.line))
			if ok != tc.wantOK {
				t.Fatalf("ParseUsageLine ok = %v, want %v (usage=%+v)", ok, tc.wantOK, u)
			}
			if !tc.wantOK {
				return
			}
			assertFloatPtr(t, "ContextUsedPercent", u.ContextUsedPercent, tc.wantContextPct)
			assertFloatPtr(t, "AccountUsedPercent", u.AccountUsedPercent, tc.wantAccountPct)
			if tc.wantReset > 0 && math.Abs(u.AccountResetsAt-tc.wantReset) > 1 {
				t.Fatalf("AccountResetsAt = %v, want %v", u.AccountResetsAt, tc.wantReset)
			}
		})
	}
}

func TestRunReadsSessionLogUsageFallback(t *testing.T) {
	codexHome := t.TempDir()
	sessionDir := filepath.Join(codexHome, "sessions", "2026", "12", "05")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(sessionDir, "rollout-20261205-th-usage-log.jsonl")
	logBody := `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":90000},"model_context_window":100000},"rate_limits":{"primary":{"used_percent":87,"resets_at":1800001234}}}}` + "\n"
	if err := os.WriteFile(logPath, []byte(logBody), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "fake-codex")
	body := "#!/bin/sh\n" +
		`printf '%s\n' '{"type":"thread.started","thread_id":"th-usage-log"}'` + "\n" +
		`printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"진행 중"}}'` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CODEX_COMMAND", script)
	t.Setenv("A2A_CODEX_HOME", codexHome)
	res, err := Run(context.Background(), t.TempDir(), "read-only", "작업", "")
	if err != nil {
		t.Fatalf("Run 실패: %v", err)
	}
	if res.Usage == nil {
		t.Fatal("Usage 가 nil 임, 세션 로그에서 읽어야 함")
	}
	assertFloatPtr(t, "ContextUsedPercent", res.Usage.ContextUsedPercent, ptrFloat(90))
	assertFloatPtr(t, "AccountUsedPercent", res.Usage.AccountUsedPercent, ptrFloat(87))
}

func ptrFloat(v float64) *float64 { return &v }

func assertFloatPtr(t *testing.T, field string, got, want *float64) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s = %v, want %v", field, got, want)
	}
	if got != nil && math.Abs(*got-*want) > 0.01 {
		t.Fatalf("%s = %v, want %v", field, *got, *want)
	}
}
