// Package codex 는 `codex exec --json`(또는 `codex exec resume`)을 실행하고 JSONL 이벤트를 해석한다.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/gate"

	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

// Result 는 Codex 실행 한 번의 결과다
type Result struct {
	ThreadID    string
	Response    string
	AllMessages []string
	Usage       *Usage
}

// maxJSONLLine 은 JSONL 한 줄의 최대 크기다 (agent_message 하나가 길 수 있다)
const maxJSONLLine = 4 * 1024 * 1024

// ParseJSONL 은 `codex exec --json` 의 JSONL 출력에서 thread_id 와 agent_message 텍스트를 추출한다.
// 빈 줄은 건너뛰고, JSON 이 아닌 줄이나 너무 긴 줄은 오류로 돌려준다.
func ParseJSONL(stdout, initialThreadID string) (string, []string, error) {
	tid, msgs, _, err := parseJSONLWithUsage(stdout, initialThreadID)
	return tid, msgs, err
}

func parseJSONLWithUsage(stdout, initialThreadID string) (string, []string, *Usage, error) {
	threadID := initialThreadID
	msgs := []string{}
	var usage *Usage
	sc := bufio.NewScanner(strings.NewReader(stdout))
	sc.Buffer(make([]byte, 64*1024), maxJSONLLine)
	lineNumber := 0
	for sc.Scan() {
		lineNumber++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var evt struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Item     struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if err := json.Unmarshal(line, &evt); err != nil {
			return "", nil, nil, fmt.Errorf("codex JSONL line %d: %w", lineNumber, err)
		}
		if u, ok := ParseUsageLine(line); ok {
			usage = mergeUsage(usage, u)
		}
		switch evt.Type {
		case "thread.started":
			if evt.ThreadID != "" {
				threadID = evt.ThreadID
			}
		case "item.completed":
			if evt.Item.Type == "agent_message" && evt.Item.Text != "" {
				msgs = append(msgs, evt.Item.Text)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", nil, nil, fmt.Errorf("scan codex JSONL line %d: %w", lineNumber+1, err)
	}
	return threadID, msgs, usage, nil
}

// Run 은 Codex 에 프롬프트를 보낸다. threadID 가 있으면 그 스레드를 이어간다.
// 개인 게이트가 사용자 확인을 요구하면 같은 스레드에서 한 번 더 답한다.
func Run(ctx context.Context, cwd, sandbox, promptText, threadID string) (Result, error) {
	return RunAgent(ctx, cwd, sandbox, promptText, threadID, "", nil)
}

// RunAgent starts or resumes a worker using the registered command and identity.
func RunAgent(ctx context.Context, cwd, sandbox, promptText, threadID, agentID string, command []string) (Result, error) {
	return RunAgentEnv(ctx, cwd, sandbox, promptText, threadID, agentID, command, nil)
}

// RunAgentEnv 은 자식 프로세스 환경변수를 덧붙여 실행한다. 리뷰 작업의 임시 폴더(TMPDIR·GOCACHE)를
// 열어 주는 데 쓴다(#96). env 는 같은 이름의 부모 값을 덮어쓴다.
func RunAgentEnv(ctx context.Context, cwd, sandbox, promptText, threadID, agentID string, command, env []string) (Result, error) {
	sandbox = EffectiveSandbox(sandbox, threadID)
	tid, msgs, usage, err := runOnceWithUsage(ctx, cwd, sandbox, promptText, threadID, agentID, command, env)
	if err != nil {
		return Result{}, err
	}
	last := lastMessage(msgs)
	if user := gate.ActiveUser(cwd); user != "" && tid != "" && gate.NeedsReply(last) {
		tid2, msgs2, usage2, err := runOnceWithUsage(ctx, cwd, sandbox, gate.Followup(user, promptText), tid, agentID, command, env)
		if err != nil {
			return Result{}, err
		}
		usage = mergeUsage(usage, usage2)
		if len(msgs2) > 0 {
			tid, msgs, last = tid2, msgs2, lastMessage(msgs2)
		}
	}
	if usage == nil || usage.ContextUsedPercent == nil || usage.AccountUsedPercent == nil {
		usage = mergeUsage(usage, ReadSessionUsage(tid))
	}
	return Result{ThreadID: tid, Response: last, AllMessages: msgs, Usage: usage}, nil
}

func lastMessage(msgs []string) string {
	if len(msgs) == 0 {
		return ""
	}
	return msgs[len(msgs)-1]
}

func runOnce(ctx context.Context, cwd, sandbox, promptText, threadID, agentID string, command, env []string) (string, []string, error) {
	tid, msgs, _, err := runOnceWithUsage(ctx, cwd, sandbox, promptText, threadID, agentID, command, env)
	return tid, msgs, err
}

func runOnceWithUsage(ctx context.Context, cwd, sandbox, promptText, threadID, agentID string, command, env []string) (string, []string, *Usage, error) {
	sandbox = EffectiveSandbox(sandbox, threadID)
	if len(command) == 0 {
		command = strings.Fields(os.Getenv("A2A_CODEX_COMMAND"))
	}
	if len(command) == 0 {
		command = []string{"codex"}
	}
	cmdName := command[0]
	args := append([]string{}, command[1:]...)
	if agentID != "" {
		bridge, err := os.Executable()
		if err != nil {
			return "", nil, nil, fmt.Errorf("resolve orchestrator executable: %w", err)
		}
		args = append(args,
			"-c", "mcp_servers.dok3orchestrator.command="+strconv.Quote(bridge),
			"-c", "mcp_servers.dok3orchestrator.args=['mcp']",
			"-c", "mcp_servers.dok3orchestrator.env.A2A_AGENT_ID="+strconv.Quote(agentID),
		)
		for _, key := range []string{"A2A_BRIDGE_STORE", "A2A_AGENTS_FILE", "A2A_POOL_FILE"} {
			if value := os.Getenv(key); value != "" {
				args = append(args, "-c", "mcp_servers.dok3orchestrator.env."+key+"="+strconv.Quote(value))
			}
		}
	}
	if sandbox == "danger-full-access" {
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	} else {
		args = append(args, "-s", sandbox)
	}
	args = append(args, "exec")
	if threadID != "" {
		args = append(args, "resume", "--skip-git-repo-check", "--json", "--", threadID, promptText)
	} else {
		args = append(args, "--skip-git-repo-check", "--json", "--", promptText)
	}
	cmd := exec.CommandContext(ctx, cmdName, args...)
	turnwatch.IsolateCommand(cmd)
	cmd.Dir = cwd
	cmd.Env = withEnv(childEnv(cwd), env)
	cmd.WaitDelay = turnwatch.PipeWait
	stdout := turnwatch.ObserveJSONL(ctx, func(line []byte) { observeEvent(ctx, line) })
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if err := ctx.Err(); err != nil {
		return "", nil, nil, outputError("codex exec", err, stderr.String())
	}
	if runErr != nil {
		return "", nil, nil, outputError("codex exec", runErr, stderr.String())
	}
	tid, msgs, usage, err := parseJSONLWithUsage(stdout.Buffer.String(), threadID)
	if err != nil {
		return "", nil, nil, outputError("parse codex exec stdout", err, stderr.String())
	}
	if tid == "" && len(msgs) == 0 {
		return "", nil, nil, outputError("parse codex exec stdout", errors.New("no thread ID or agent messages"), stderr.String())
	}
	return tid, msgs, usage, nil
}

// EffectiveSandbox 는 생략된 샌드박스 정책을 정한다. Codex 0.170.0의 resume은
// 기존 스레드 정책을 복원하지 않고 현재 설정을 다시 적용하므로, 재개는 읽기 전용을 기본으로 둔다.
func EffectiveSandbox(sandbox, threadID string) string {
	if sandbox != "" {
		return sandbox
	}
	if threadID != "" {
		return "read-only"
	}
	return "workspace-write"
}

// withEnv 는 같은 이름의 값을 덮어쓰며 env 를 덧붙인다(#96).
func withEnv(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	override := make(map[string]bool, len(extra))
	for _, entry := range extra {
		key, _, _ := strings.Cut(entry, "=")
		override[key] = true
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if override[key] {
			continue
		}
		out = append(out, entry)
	}
	return append(out, extra...)
}

// childEnv 는 부모 Codex 의 실행 문맥을 자식에게 넘기지 않고, 필요하면 대상 CODEX_HOME 만 교체한다.
func childEnv(cwd string) []string {
	targetHome := os.Getenv("A2A_CODEX_HOME")
	pwd := ""
	if cwd != "" {
		pwd = cwd
		if abs, err := filepath.Abs(cwd); err == nil {
			pwd = abs
		}
	}
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID", "A2A_ALLOW_YOLO", "A2A_PRIVILEGED_WRITE_TOKEN":
			continue
		case "CODEX_HOME":
			if targetHome != "" {
				continue
			}
		case "PWD":
			if pwd != "" {
				continue
			}
		}
		env = append(env, entry)
	}
	if targetHome != "" {
		env = append(env, "CODEX_HOME="+targetHome)
	}
	if pwd != "" {
		env = append(env, "PWD="+pwd)
	}
	return env
}

// outputError 는 오류에 stderr 진단 내용을 덧붙인다
func outputError(operation string, err error, stderr string) error {
	if diagnostic := strings.TrimSpace(stderr); diagnostic != "" {
		return fmt.Errorf("%s: %w (stderr: %s)", operation, err, diagnostic)
	}
	return fmt.Errorf("%s: %w", operation, err)
}
