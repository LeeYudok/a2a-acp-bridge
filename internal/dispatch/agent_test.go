package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestDelegateAgentPiMultiTurnAndSandbox(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "pi-calls.log")
	script := filepath.Join(dir, "fake-pi.sh")
	body := `#!/bin/sh
printf '%s\n' "$(printf '%s' "$@" | tr '\n' '＠')" >> "` + logFile + `"

sid=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--session-id" ]; then sid="$a"; break; fi
  prev="$a"
done
printf '{"type":"session","id":"%s"}\n' "$sid"
if printf '%s' "$*" | grep -q 'second turn'; then
  printf '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"TURN2"}]}}\n'
else
  printf '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"TURN1"}]}}\n'
fi
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	agentsFile := filepath.Join(dir, "agents.json")
	agentsJSON := `[{"id":"pi","name":"Pi","version":"1.7.0","protocols":["Pi-print-json","A2A-1.0"],"endpoint":"pi -p --mode json","executor":{"type":"pi","command":["` + script + `"]}}]`
	if err := os.WriteFile(agentsFile, []byte(agentsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)

	d := &Dispatcher{
		Board:      board.New(filepath.Join(dir, "board.json")),
		DefaultCwd: dir,
		Caller:     "codex",
	}

	res1Raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id":     "pi",
		"session_name": "pi-review",
		"prompt":       "first turn",
		"until_done":   false,
	})
	if err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	res1 := res1Raw.(PiDelegateResult)
	if !strings.HasPrefix(res1.SessionID, "a2a-pi-") || res1.Response != "TURN1" || res1.Sandbox != "read-only" {
		t.Fatalf("unexpected turn 1 result: %+v", res1)
	}

	res2Raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id":     "pi",
		"session_name": "pi-review",
		"sandbox":      "workspace-write",
		"prompt":       "second turn",
		"until_done":   false,
	})
	if err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}
	res2 := res2Raw.(PiDelegateResult)
	if res2.SessionID != res1.SessionID || res2.Response != "TURN2" || res2.Sandbox != "workspace-write" {
		t.Fatalf("unexpected turn 2 result: %+v", res2)
	}

	callsRaw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(callsRaw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 pi calls, got %d: %s", len(lines), callsRaw)
	}
	logCalls := strings.Split(strings.TrimSpace(string(callsRaw)), "\n")
	if len(logCalls) != 2 {
		t.Fatalf("expected 2 pi calls, got %d: %s", len(lines), callsRaw)
	}
	if !strings.Contains(logCalls[0], "--session-id") || !strings.Contains(logCalls[0], res1.SessionID) {
		t.Fatalf("turn 1 should pre-assign session_id, got: %s", logCalls[0])
	}
	if !strings.Contains(logCalls[0], "--tools") {
		t.Fatalf("turn 1 should enforce read-only tools, got: %s", logCalls[0])
	}
	if strings.Count(logCalls[0], "계약") != 1 {
		t.Fatalf("turn 1 prompt should carry the report contract once, got: %s", logCalls[0])
	}
	if !strings.Contains(logCalls[1], res1.SessionID) || strings.Contains(logCalls[1], "--tools") {
		t.Fatalf("turn 2 should resume same session without --tools, got: %s", logCalls[1])
	}
}

func TestDelegateAgentPiCrashAutoRecovery(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "crashed-once")
	script := filepath.Join(dir, "crash-then-recover.sh")
	body := `#!/bin/sh
if [ ! -f "` + marker + `" ]; then
  touch "` + marker + `"
  exit 1
fi
printf '{"type":"session","id":"a2a-pi-recovered"}\n'
printf '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"RECOVERED"}]}}\n'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	agentsFile := filepath.Join(dir, "agents.json")
	agentsJSON := `[{"id":"pi","name":"Pi","endpoint":"pi -p --mode json","executor":{"type":"pi","command":["` + script + `"]}}]`
	if err := os.WriteFile(agentsFile, []byte(agentsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)

	d := &Dispatcher{
		Board:      board.New(filepath.Join(dir, "board.json")),
		DefaultCwd: dir,
		Caller:     "codex",
	}
	resRaw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id":     "pi",
		"session_name": "pi-crash",
		"prompt":       "do work",
		"until_done":   false,
	})
	if err != nil {
		t.Fatalf("expected auto-recovery, got err: %v", err)
	}
	res := resRaw.(PiDelegateResult)
	if !res.Recovered || res.Response != "RECOVERED" {
		t.Fatalf("expected Recovered=true and RECOVERED, got: %+v", res)
	}
}

func TestDelegateAgentPiNoRetryOnContextCancel(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "cancel-calls.log")
	script := filepath.Join(dir, "fail.sh")
	body := "#!/bin/sh\necho call >> \"" + logFile + "\"\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	agentsFile := filepath.Join(dir, "agents.json")
	agentsJSON := `[{"id":"pi","name":"Pi","endpoint":"pi -p --mode json","executor":{"type":"pi","command":["` + script + `"]}}]`
	if err := os.WriteFile(agentsFile, []byte(agentsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)

	d := &Dispatcher{
		Board:      board.New(filepath.Join(dir, "board.json")),
		DefaultCwd: dir,
		Caller:     "codex",
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.CallTool(ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "pi",
		"prompt":   "cancelled",
	}); err == nil {
		t.Fatal("expected error on cancelled context")
	}
	if _, err := os.Stat(logFile); err == nil {
		raw, _ := os.ReadFile(logFile)
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) > 1 {
			t.Fatalf("should not retry on cancelled context, got %d calls", len(lines))
		}
	}
}

func TestDelegateAgentErrorsAndCommand(t *testing.T) {
	dir := t.TempDir()
	agentsFile := filepath.Join(dir, "agents.json")
	agentsJSON := `[
		{"id":"noexec","name":"NoExec","endpoint":"none"},
		{"id":"echoer","name":"Echoer","endpoint":"echo","executor":{"type":"command","command":["/bin/echo"]}}
	]`
	if err := os.WriteFile(agentsFile, []byte(agentsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)

	d := &Dispatcher{
		Board:      board.New(filepath.Join(dir, "board.json")),
		DefaultCwd: dir,
		Caller:     "codex",
	}

	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "unknown-id",
		"prompt":   "hi",
	}); err == nil {
		t.Fatal("expected error for unknown agent_id")
	}
	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "noexec",
		"prompt":   "hi",
	}); err == nil {
		t.Fatal("expected error for agent without executor")
	}

	resRaw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "echoer",
		"prompt":   "hello-cmd",
	})
	if err != nil {
		t.Fatalf("command executor failed: %v", err)
	}
	res := resRaw.(CommandDelegateResult)
	if !strings.Contains(res.Response, "hello-cmd") {
		t.Fatalf("Response = %q, want hello-cmd", res.Response)
	}
}
