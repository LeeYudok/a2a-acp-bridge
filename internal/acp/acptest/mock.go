// Package acptest 는 테스트용 모의 ACP 에이전트다. 현재 테스트 바이너리를 자식 프로세스로 다시 띄워
// stdin/stdout 으로 ACP JSON-RPC 를 흉내 낸다.
//
// 사용법: 테스트 패키지의 TestMain 에서 acptest.Main(m) 을 부르고, 세션 풀 명령으로 acptest.Command(t) 를 쓴다.
package acptest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

const (
	envServe     = "A2A_ACPTEST_SERVE"
	envListOnly  = "A2A_ACPTEST_LIST_ONLY"
	envLog       = "A2A_ACPTEST_LOG"
	envLogParams = "A2A_ACPTEST_LOG_PARAMS"
)

// Main 은 TestMain 에서 호출한다. 모의 서버로 다시 실행된 경우 서버를 돌리고 종료한다.
func Main(m *testing.M) {
	if os.Getenv(envServe) == "1" {
		Serve(os.Stdin, os.Stdout)
		os.Exit(0)
	}
	code := m.Run()
	if cleanup != nil {
		cleanup()
	}
	os.Exit(code)
}

// cleanup 은 MainAfter 가 등록한 뒷정리다. m.Run() 가 끝난 뒤 os.Exit 전에 돈다.
var cleanup func()

// MainAfter 는 뒷정리가 필요한 TestMain 으로 쓴다. Main 처럼 모의 서버를 돌리고, 종료 전에 cleanup 을 돌린다.
func MainAfter(m *testing.M, after func()) {
	if os.Getenv(envServe) == "1" {
		Serve(os.Stdin, os.Stdout)
		os.Exit(0)
	}
	cleanup = after
	code := m.Run()
	if cleanup != nil {
		cleanup()
	}
	os.Exit(code)
}

// Command 는 현재 테스트 바이너리를 모의 ACP 서버로 다시 띄우는 명령을 반환한다
func Command(t testing.TB) []string {
	t.Setenv(envServe, "1")
	return []string{os.Args[0]}
}

// ListOnly 는 모의 서버가 session/new 를 거부하게 한다. session/list 가 세션을 열지 않는지 확인할 때 쓴다.
func ListOnly(t testing.TB) {
	t.Setenv(envListOnly, "1")
}

// LogMethods 는 모의 서버가 받은 메서드 이름을 path 에 한 줄씩 남기게 한다
func LogMethods(t testing.TB, path string) {
	t.Setenv(envLog, path)
}

// LogPrompts 는 모의 서버가 받은 session/prompt 파라미터(프롬프트 전문)도 path 에 남기게 한다(#98).
func LogPrompts(t testing.TB, path string) {
	t.Setenv(envLogParams, path)
}

type request struct {
	ID     *int            `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Serve 는 in 에서 ACP 요청을 읽어 out 에 모의 응답을 쓴다
func Serve(in io.Reader, out io.Writer) {
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		var req request
		if json.Unmarshal([]byte(sc.Text()), &req) != nil || req.Method == "" {
			continue
		}
		logMethod(req.Method)
		logParams(req)
		handle(sc, out, req)
	}
}

func logMethod(method string) {
	path := os.Getenv(envLog)
	if path == "" {
		return
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintln(f, method)
		_ = f.Close()
	}
}

// logParams 는 envLogParams 가 설정됐을 때 session/prompt 파라미터 원문을 파일에 남긴다(#98).
// 부속서(prompt 덧붙임)가 작업자에게 실제로 전달됐는지 검사하는 데 쓴다.
func logParams(req request) {
	if req.Method != "session/prompt" || os.Getenv(envLogParams) == "" {
		return
	}
	if f, err := os.OpenFile(os.Getenv(envLogParams), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintf(f, "prompt: %s\n", string(req.Params))
		_ = f.Close()
	}
}
func handle(sc *bufio.Scanner, out io.Writer, req request) {
	switch req.Method {
	case "initialize":
		fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"close":{}}}}}`+"\n", *req.ID)
	case "session/new":
		if os.Getenv(envListOnly) == "1" {
			fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32600,"message":"unexpected session creation"}}`+"\n", *req.ID)
			return
		}
		fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":{"sessionId":"sess-mock-1"}}`+"\n", *req.ID)
	case "session/list":
		writeSessionList(out, req)
	case "session/load":
		fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"REPLAY_OLD_NOISE"}}}}`)
		writeLoadedSession(out, req)
	case "session/set_mode", "session/set_config_option", "session/set_model", "session/close":
		fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":{}}`+"\n", *req.ID)
	case "session/prompt":
		fmt.Fprintln(out, `{"jsonrpc":"2.0","id":900,"method":"session/request_permission","params":{"options":[{"optionId":"allow-once","kind":"allow_once"}]}}`)
		sc.Scan() // 권한 응답을 읽고 버린다
		if strings.Contains(string(req.Params), IgnoreCancel) {
			for sc.Scan() {
			}
			return
		}
		if strings.Contains(string(req.Params), HoldPrompt) {
			holdUntilCancel(sc, out, req)
			return
		}
		fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call","name":"edit_file"}}}`)
		params := string(req.Params)
		crashOnce(params)
		if !strings.Contains(params, EmptyPrompt) {
			fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"모의 ACP 응답"}}}}`)
		}
		if strings.Contains(params, EvidenceOnAsk) && strings.Contains(params, "근거가 없다") {
			fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"\nEVIDENCE: `+"`go test ./...`"+` 통과\nUNVERIFIED: 없음"}}}}`)
		}
		if strings.Contains(params, "DOK3_DONE") && !strings.Contains(params, EmptyPrompt) && !partialOnce(params) {
			fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"\nDOK3_DONE"}}}}`)
		}
		fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":{"stopReason":"end_turn"}}`+"\n", *req.ID)
	}
}

func writeSessionList(out io.Writer, req request) {
	var params struct {
		Cwd    string `json:"cwd"`
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(req.Params, &params)
	sessions := []map[string]string{}
	if params.Cursor == "previous-page" {
		sessions = append(sessions, map[string]string{"sessionId": "existing", "cwd": params.Cwd, "title": "기존 대화"})
	}
	body, _ := json.Marshal(map[string]any{"sessions": sessions, "nextCursor": "next-page"})
	fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":%s}`+"\n", *req.ID, body)
}

// HoldPrompt 가 프롬프트에 들어 있으면 모의 에이전트는 session/cancel 알림이 올 때까지 턴을 끝내지 않는다.
// 취소를 받으면 메시지 없이 stopReason "cancelled" 로 턴을 마친다.
const HoldPrompt = "__ACPTEST_HOLD__"

// IgnoreCancel keeps a turn open even after session/cancel.
const IgnoreCancel = "__ACPTEST_IGNORE_CANCEL__"

func holdUntilCancel(sc *bufio.Scanner, out io.Writer, req request) {
	for sc.Scan() {
		var msg request
		if json.Unmarshal(sc.Bytes(), &msg) == nil && msg.Method == "session/cancel" {
			break
		}
	}
	fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":{"stopReason":"cancelled"}}`+"\n", *req.ID)
}

// writeLoadedSession 은 요청한 세션 ID 를 그대로 되살린다. RejectLoad 로 시작한 ID 는 거절한다.
func writeLoadedSession(out io.Writer, req request) {
	var params struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(req.Params, &params)
	if strings.HasPrefix(params.SessionID, RejectLoad) {
		fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32002,"message":"session not found"}}`+"\n", *req.ID)
		return
	}
	if params.SessionID == "" {
		params.SessionID = "sess-loaded"
	}
	body, _ := json.Marshal(map[string]string{"sessionId": params.SessionID})
	fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"result":%s}`+"\n", *req.ID, body)
}

// RejectLoad 로 시작하는 세션 ID 는 session/load 가 거절한다(재연결 실패 시험용)
const RejectLoad = "gone-"

// EmptyPrompt 가 프롬프트에 들어 있으면 모의 에이전트는 메시지·완료 표시 없이 end_turn 으로 턴을 마친다
const EmptyPrompt = "__ACPTEST_EMPTY__"

// PartialOnce 가 프롬프트에 있으면 이 프로세스의 첫 턴은 완료 표시 없이 끝난다(끝까지 실행 시험용)
const PartialOnce = "__ACPTEST_PARTIAL_ONCE__"

// EvidenceOnAsk 가 프롬프트에 있으면 근거를 다시 요구받은 턴(#95)에만 EVIDENCE·UNVERIFIED 줄을 붙인다
const EvidenceOnAsk = "__ACPTEST_EVIDENCE_ON_ASK__"

// CrashOnce 가 프롬프트에 있고 작업 폴더에 .acptest-crashed 가 없으면, 파일을 만들고 프로세스를 죽인다
const CrashOnce = "__ACPTEST_CRASH_ONCE__"

var partialSeen bool

func partialOnce(params string) bool {
	if !strings.Contains(params, PartialOnce) || partialSeen {
		return false
	}
	partialSeen = true
	return true
}

func crashOnce(params string) {
	if !strings.Contains(params, CrashOnce) {
		return
	}
	if _, err := os.Stat(".acptest-crashed"); err == nil {
		return
	}
	_ = os.WriteFile(".acptest-crashed", []byte("1"), 0o600)
	os.Exit(3)
}
