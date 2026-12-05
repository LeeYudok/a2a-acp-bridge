package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

func strictAgentContext(agentID string) context.Context {
	return identity.WithPrincipal(context.Background(), identity.Principal{
		AgentID: agentID, SessionID: "test-session", Role: identity.RoleAgent,
	})
}

func strictAdminContext() context.Context {
	return identity.WithPrincipal(context.Background(), identity.Principal{
		AgentID: agents.User, SessionID: "operator", Role: identity.RoleAdmin,
	})
}

func newAuthorizationDispatcher(t *testing.T) *Dispatcher {
	t.Helper()
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	d := newTestDispatcher(t, nil)
	d.Caller, d.PoolActor = "claude", agents.User
	return d
}

func requireToolError(t *testing.T, d *Dispatcher, ctx context.Context, name string, args map[string]any) {
	t.Helper()
	if _, err := d.CallTool(ctx, name, args); !errors.Is(err, ErrToolForbidden) {
		t.Fatalf("%s error = %v, want ErrToolForbidden", name, err)
	}
}

func TestAuthorizationDefaultDeniesInvalidPrincipalsAndTools(t *testing.T) {
	d := newAuthorizationDispatcher(t)
	for _, p := range []identity.Principal{
		{},
		{AgentID: "codex", SessionID: "test-session", Role: "local"},
		{AgentID: "codex", SessionID: "bad session", Role: identity.RoleAgent},
		{AgentID: "unregistered", SessionID: "test-session", Role: identity.RoleAgent},
		{AgentID: "codex", SessionID: "test-session", Role: identity.RoleAdmin},
		{AgentID: agents.User, SessionID: "test-session", Role: identity.RoleAgent},
	} {
		ctx := identity.WithPrincipal(context.Background(), p)
		requireToolError(t, d, ctx, "a2a_receive_messages", nil)
	}

	ctx := strictAgentContext("codex")
	for _, name := range []string{
		"a2a_agent_role", "a2a_pool", "a2a_delegate_group", "a2a_group_status",
		"a2a_cleanup_worktree", "a2a_discover_agents", "unknown-tool",
	} {
		t.Run(name, func(t *testing.T) {
			requireToolError(t, d, WithPrivilegedActor(ctx, agents.User), name, nil)
		})
	}
}

func TestAuthorizationBindsMessageSenderAndInbox(t *testing.T) {
	d := newAuthorizationDispatcher(t)
	ctx := strictAgentContext("codex")
	for _, args := range []map[string]any{
		{"to_agent": "agy", "from_agent": "claude"},
		{"to_agent": "agy", "from_agent": ""},
		{"to_agent": "agy", "from_agent": []any{"codex"}},
		{"to_agent": "unregistered"},
		{"to_agent": "agy", "task_id": map[string]any{}},
	} {
		requireToolError(t, d, ctx, "a2a_send_message", args)
	}
	for _, to := range []string{"agy", agents.User} {
		msg, err := d.CallTool(ctx, "a2a_send_message", map[string]any{"to_agent": to, "content": "hello"})
		if err != nil || msg.(board.Message).FromAgent != "codex" {
			t.Fatalf("message = %#v, %v; want authenticated sender", msg, err)
		}
		requireToolError(t, d, ctx, "a2a_receive_messages", map[string]any{"agent_id": to})
	}
	if _, err := d.Board.SendMessage("agy", "codex", "addressed to codex", "chat", ""); err != nil {
		t.Fatal(err)
	}
	inbox, err := d.CallTool(ctx, "a2a_receive_messages", nil)
	if err != nil || inbox.(ReceiveResponse).AgentID != "codex" || inbox.(ReceiveResponse).Count != 1 {
		t.Fatalf("inbox = %#v, %v; want codex's inbox", inbox, err)
	}
	admin := strictAdminContext()
	received, err := d.CallTool(admin, "a2a_receive_messages", nil)
	if err != nil || received.(ReceiveResponse).AgentID != agents.User || received.(ReceiveResponse).Count != 1 {
		t.Fatalf("operator inbox = %#v, %v; want one message", received, err)
	}
	if _, err := d.CallTool(admin, "a2a_agent_role", map[string]any{"action": "set", "agent": "codex", "role": "reviewer"}); err != nil {
		t.Fatalf("authenticated operator cannot set role: %v", err)
	}
	requireToolError(t, d, admin, "a2a_send_message", map[string]any{"to_agent": "agy", "from_agent": "codex"})
}

func TestAuthorizationRestrictsTasksCancelAndCheckpoints(t *testing.T) {
	d := newAuthorizationDispatcher(t)
	ctx := strictAgentContext("codex")
	own, err := d.Board.SendMessage("codex", "agy", "addressed to participant", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := d.Board.SendMessage("claude", "agy", "foreign task", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Board.SendMessage("claude", "agy", "foreign message", "chat", own.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Board.UpdateTaskJob(own.TaskID, &board.TaskJob{Cwd: "/private/worktree"}, func(task *board.Task) error {
		task.Worktree = &board.TaskWorktree{Path: "/private/worktree", BaseCommit: "base"}
		task.SessionRef = "internal-session"
		task.Artifacts = []board.Artifact{{Name: "diagnostic", Path: "/private/log"}}
		task.State = "completed"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, inaccessible := range []string{foreign.TaskID, "missing"} {
		requireToolError(t, d, ctx, "a2a_send_message", map[string]any{"task_id": inaccessible, "to_agent": "agy"})
		requireToolError(t, d, ctx, "a2a_task_status", map[string]any{"task_id": inaccessible})
		requireToolError(t, d, ctx, "a2a_task_status", map[string]any{"task_id": inaccessible, "state": "canceled"})
		requireToolError(t, d, ctx, "a2a_task_checkpoint", map[string]any{"task_id": inaccessible})
		requireToolError(t, d, ctx, "a2a_restore_checkpoint", map[string]any{"task_id": inaccessible, "commit": strings.Repeat("a", 40)})
	}
	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{
		"task_id": own.TaskID, "to_agent": "agy", "intent": "reply", "content": "authorized reply",
	}); err != nil {
		t.Fatal(err)
	}
	result, err := d.CallTool(ctx, "a2a_task_status", map[string]any{"task_id": own.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	task := result.(board.Task)
	if task.State != "completed" || task.Job != nil || task.SessionRef != "" || len(task.Artifacts) != 0 ||
		task.Worktree == nil || task.Worktree.Path != "" || task.Worktree.BaseCommit != "base" || len(task.Messages) != 2 {
		t.Fatalf("task = %#v; want unchanged state and redacted subordinate data", task)
	}
	// Participant can update own task state (e.g. cancel).
	updated, err := d.CallTool(ctx, "a2a_task_status", map[string]any{"task_id": own.TaskID, "state": "canceled"})
	if err != nil || updated.(board.Task).State != "canceled" {
		t.Fatalf("own task cancel = %#v, %v", updated, err)
	}
	// Session control denies foreign sessions and non-cancel/close actions.
	requireToolError(t, d, ctx, "acp_session_control", map[string]any{"action": "status"})
	requireToolError(t, d, ctx, "acp_session_control", map[string]any{"action": "cancel", "session": "foreign-sess"})

	list, err := d.CallTool(ctx, "a2a_task_status", nil)
	if err != nil {
		t.Fatal(err)
	}
	tasks := list.(TaskListResponse).Tasks
	if len(tasks) != 1 || tasks[0].TaskID != own.TaskID {
		t.Fatalf("tasks = %#v; want participant task only", tasks)
	}
}

func TestAuthorizationAllowsRegisteredAgentDelegationAndBlocksSpoof(t *testing.T) {
	dir := t.TempDir()
	agentsPath := filepath.Join(dir, "agents.json")
	cardJSON := `[{"id":"echo","name":"Echo","executor":{"type":"command","command":["/bin/sh","-c","printf 'EVIDENCE: internal/dispatch/authorization.go:1\nUNVERIFIED: none\nDOK3_DONE\n'"]}}]`
	if err := os.WriteFile(agentsPath, []byte(cardJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsPath)
	t.Setenv("A2A_POOL_FILE", filepath.Join(dir, "pool.json"))
	jobsPath := filepath.Join(dir, "jobs.json")
	if err := os.WriteFile(jobsPath, []byte(`{"prompt_contract":"off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", jobsPath)

	d := newTestDispatcher(t, nil)
	ctx := strictAgentContext("codex")
	// Spoofing from_agent or requesting worktree_base is forbidden.
	requireToolError(t, d, ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "echo", "from_agent": "user", "prompt": "spoof",
	})
	requireToolError(t, d, ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "echo", "worktree_base": "HEAD", "prompt": "wt",
	})
	// Legitimate delegation succeeds and records authenticated sender.
	res, err := d.CallTool(ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "echo", "prompt": "run check",
	})
	if err != nil {
		t.Fatalf("authorized delegation failed: %v", err)
	}
	out := res.(CommandDelegateResult)
	task, err := d.Board.GetTask(out.TaskID)
	if err != nil || task.Creator != "codex" || task.Assignee != "echo" {
		t.Fatalf("delegated task = %+v, %v; want creator=codex assignee=echo", task, err)
	}
}

func TestAuthorizationValidatesRepliesAndMessageContractAtomically(t *testing.T) {
	d := newAuthorizationDispatcher(t)
	ctx := strictAgentContext("codex")
	question, err := d.Board.SendMessage("agy", "codex", "task request", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := d.Board.SendMessage("claude", "agy", "unrelated", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{
		"reply_to": foreign.MessageID, "to_agent": "agy", "content": "cross-thread",
	}); !errors.Is(err, ErrToolForbidden) {
		t.Fatalf("unrelated reply error = %v, want ErrToolForbidden", err)
	}
	args := map[string]any{
		"reply_to": question.MessageID, "to_agent": "agy",
		"content": "DECISION: accepted\nEVIDENCE: `internal/a2a/server.go:1`\nUNVERIFIED: none",
	}
	value, err := d.CallTool(ctx, "a2a_send_message", args)
	if err != nil {
		t.Fatal(err)
	}
	reply := value.(board.Message)
	if reply.Intent != "reply" || reply.TaskID != question.TaskID || reply.ReplyTo != question.MessageID {
		t.Fatalf("reply = %#v; want inferred intent and source thread", reply)
	}

	configPath := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(configPath, []byte(`{"message_contract":"enforce"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", configPath)
	before, err := d.Board.ReceiveInbox("agy", false, false, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	invalid := map[string]any{"to_agent": "agy", "content": "DECISION: accepted\nUNVERIFIED: none"}
	if _, err := d.CallTool(ctx, "a2a_send_message", invalid); !errors.Is(err, board.ErrContractMissing) {
		t.Fatalf("missing evidence error = %v, want ErrContractMissing", err)
	}
	after, err := d.Board.ReceiveInbox("agy", false, false, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("enforced message was persisted: before=%d after=%d", len(before.Messages), len(after.Messages))
	}
}

func TestAuthorizationPreservesUnauthenticatedLegacyDispatch(t *testing.T) {
	d := newAuthorizationDispatcher(t)
	d.PoolActor = ""
	msg, err := d.CallTool(context.Background(), "a2a_send_message", map[string]any{
		"from_agent": "codex", "to_agent": "agy", "content": "legacy message",
	})
	if err != nil || msg.(board.Message).FromAgent != "codex" {
		t.Fatalf("legacy message = %#v, %v", msg, err)
	}
}

func TestAuthorizationRedactsFilesystemErrorsForAgent(t *testing.T) {
	d := newAuthorizationDispatcher(t)
	d.Board = board.New(t.TempDir())
	_, err := d.CallTool(strictAgentContext("codex"), "a2a_task_status", nil)
	if !errors.Is(err, errAgentBoardUnavailable) {
		t.Fatalf("task status error = %v, want generic board error", err)
	}
}
