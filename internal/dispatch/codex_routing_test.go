package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexWrapperRoutingAndPermission(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "wrapper tool")
	body := "#!/bin/sh\n" +
		`test -z "$A2A_ALLOW_YOLO" && test -z "$A2A_PRIVILEGED_WRITE_TOKEN" || exit 1` + "\n" +
		`printf '%s\n' '{"type":"thread.started","thread_id":"test-worker"}'` + "\n" +
		// 다중 줄 프롬프트(계약 부속서)도 JSON 문자열로 이스케이프해 내보낸다(#98).
		`printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s"}}\n' "$(printf '%s' "$*" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))' | sed 's/^"//;s/"$//')"` + "\n"
	if err := os.WriteFile(wrapper, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(dir, "agents.json")
	cards, err := json.Marshal([]map[string]any{{"id": "123", "command": []string{wrapper, "-c", "model=example"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, cards, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", registry)
	t.Setenv("A2A_BRIDGE_STORE", filepath.Join(dir, "bridge.json"))
	t.Setenv("A2A_ALLOW_YOLO", "")
	d := newTestDispatcher(t, nil)
	args := map[string]any{"agent": "123", "prompt": "test", "until_done": false, "sandbox": "danger-full-access", "from_agent": "user"}
	user := WithPrivilegedActor(context.Background(), "user")
	if _, err := d.callDelegateCodex(user, args); err == nil || !strings.Contains(err.Error(), "A2A_ALLOW_YOLO") {
		t.Fatalf("disabled full access error = %v", err)
	}
	t.Setenv("A2A_ALLOW_YOLO", "1")
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "test")
	d.Caller = "user"
	if _, err := d.callDelegateCodex(context.Background(), args); err == nil || !strings.Contains(err.Error(), "active coordinator") {
		t.Fatalf("untrusted caller error = %v", err)
	}
	if _, err := d.Board.ClaimCoordinator("codex", 0, time.Minute, "", nil, false); err != nil {
		t.Fatal(err)
	}
	d.PoolActor = "codex"
	if _, err := d.callDelegateCodex(WithPrivilegedActor(context.Background(), ""), args); err == nil {
		t.Fatal("anonymous HTTP caller inherited host identity")
	}
	for _, ctx := range []context.Context{user, context.Background()} {
		got, err := d.callDelegateCodex(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"model=example", "mcp_servers.dok3orchestrator.env.A2A_AGENT_ID=\"123\"", "A2A_BRIDGE_STORE=\"", "--dangerously-bypass-approvals-and-sandbox"} {
			if got.Agent != "123" || !strings.Contains(got.Response, text) {
				t.Fatalf("wrapper response = %+v, want %q", got, text)
			}
		}
	}
}
