package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

const (
	remoteDialTimeout = 3 * time.Second
	remoteMaxBody     = 8 << 20
)

var (
	remoteWarningOut io.Writer = os.Stderr
	remoteHTTPClient           = &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: remoteDialTimeout}).DialContext,
		},
	}
)

var daemonTools = map[string]bool{
	"a2a_delegate_to_agent":  true,
	"acp_delegate_to_agy":    true,
	"a2a_delegate_to_codex":  true,
	"a2a_delegate_to_claude": true,
	"a2a_delegate_group":     true,
	"a2a_task_status":        true,
	"a2a_group_status":       true,
	"acp_session_control":    true,
}

var daemonDelegationTools = map[string]bool{
	"a2a_delegate_to_agent":  true,
	"acp_delegate_to_agy":    true,
	"a2a_delegate_to_codex":  true,
	"a2a_delegate_to_claude": true,
	"a2a_delegate_group":     true,
}

type daemonUnavailableError struct{ err error }

func (e daemonUnavailableError) Error() string { return e.err.Error() }
func (e daemonUnavailableError) Unwrap() error { return e.err }

// tryDaemonCall 은 A2A_SERVER_URL 이 설정되어 있고 도구가 데몬 대상이면 serve-a2a HTTP 로 넘긴다(#100).
// handled=true 면 데몬이 응답(성공 또는 명시적 오류)을 줬다는 뜻이다.
// 데몬에 연결할 수 없으면 경고 문구를 반환하고 호출부가 로컬 프로세스 안 실행으로 폴백한다.
func tryDaemonCall(ctx context.Context, d *dispatch.Dispatcher, name string, args map[string]any) (result any, warning string, handled bool, err error) {
	if !daemonTools[name] {
		return nil, "", false, nil
	}
	baseURL, ok := daemonServerURL()
	if !ok {
		return nil, "", false, nil
	}
	token, tokErr := daemonBearerToken()
	if tokErr != nil {
		warn := fmt.Sprintf("데몬(%s) 인증 토큰을 읽지 못해 로컬 프로세스 안에서 실행합니다: %v", baseURL, tokErr)
		writeDaemonWarning(warn)
		return nil, warn, false, nil
	}
	forwarded := prepareDaemonArgs(d, name, args)
	res, callErr := postDaemonRPC(ctx, baseURL, token, name, forwarded)
	if callErr == nil {
		return res, "", true, nil
	}
	var unavail daemonUnavailableError
	if errors.As(callErr, &unavail) && ctx.Err() == nil {
		warn := fmt.Sprintf("상시 데몬(%s)에 연결할 수 없어 로컬 프로세스 안에서 실행합니다: %v", baseURL, unavail.err)
		writeDaemonWarning(warn)
		return nil, warn, false, nil
	}
	return nil, "", true, callErr
}

func daemonServerURL() (string, bool) {
	raw := strings.TrimSpace(os.Getenv("A2A_SERVER_URL"))
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeDaemonWarning(fmt.Sprintf("A2A_SERVER_URL(%q) 형식이 올바르지 않아 로컬 프로세스 안에서 실행합니다", raw))
		return "", false
	}
	return strings.TrimRight(raw, "/"), true
}

func daemonBearerToken() (string, error) {
	if v := strings.TrimSpace(os.Getenv("A2A_PRIVILEGED_WRITE_TOKEN")); v != "" {
		return v, nil
	}
	if v := strings.TrimSpace(os.Getenv("A2A_SERVER_TOKEN")); v != "" {
		return v, nil
	}
	path := strings.TrimSpace(os.Getenv("A2A_SERVER_TOKEN_FILE"))
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("A2A_SERVER_TOKEN_FILE 읽기 실패: %w", err)
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", errors.New("A2A_SERVER_TOKEN_FILE 이 비어 있다")
	}
	return v, nil
}

func prepareDaemonArgs(d *dispatch.Dispatcher, name string, args map[string]any) map[string]any {
	out := make(map[string]any, len(args)+2)
	for k, v := range args {
		out[k] = v
	}
	if s, _ := out["from_agent"].(string); s == "" && d.Caller != "" {
		out["from_agent"] = d.Caller
	}
	if daemonDelegationTools[name] {
		if cwd, _ := out["cwd"].(string); cwd == "" && d.DefaultCwd != "" {
			sname, _ := out["session_name"].(string)
			if sname == "" || d.Board == nil {
				out["cwd"] = d.DefaultCwd
			} else if _, err := d.Board.ResolveSession(sname, ""); err != nil {
				out["cwd"] = d.DefaultCwd
			}
		}
	}
	return out
}

func postDaemonRPC(ctx context.Context, baseURL, token, method string, params map[string]any) (any, error) {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, fmt.Errorf("데몬 요청 직렬화 실패: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/a2a", bytes.NewReader(payload))
	if err != nil {
		return nil, daemonUnavailableError{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := remoteHTTPClient.Do(req)
	if err != nil {
		return nil, daemonUnavailableError{err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, remoteMaxBody))
	if err != nil {
		return nil, daemonUnavailableError{err: err}
	}
	if resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout {
		return nil, daemonUnavailableError{err: fmt.Errorf("HTTP %d", resp.StatusCode)}
	}
	var rpcResp struct {
		Result json.RawMessage `json:"result"`
		Error  any             `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		return nil, fmt.Errorf("데몬 응답 파싱 실패(HTTP %d): %w", resp.StatusCode, err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("%v", rpcResp.Error)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("데몬 오류(HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var decoded any
	if len(rpcResp.Result) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rpcResp.Result))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err != nil {
			return nil, fmt.Errorf("데몬 결과 디코딩 실패: %w", err)
		}
	}
	return decoded, nil
}

func attachDaemonWarning(res any, warning string) any {
	if warning == "" || res == nil {
		return res
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return res
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return res
	}
	obj["daemon_warning"] = warning
	return obj
}

func writeDaemonWarning(msg string) {
	if remoteWarningOut != nil {
		_, _ = fmt.Fprintf(remoteWarningOut, "dok3orchestrator mcp 경고: %s\n", msg)
	}
}
