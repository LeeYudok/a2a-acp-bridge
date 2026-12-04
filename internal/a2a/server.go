// Package a2a 는 Dispatcher 의 도구를 A2A HTTP 엔드포인트(/.well-known/agent.json, /a2a)로 노출한다.
package a2a

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/jsonrpc"
	"github.com/LeeYudok/dok3orchestrator/internal/monitor"
)

const monitorCacheTTL = time.Second

type monitorCache struct {
	mu        sync.Mutex
	fetchedAt time.Time
	snapshot  monitor.Snapshot
	err       error
}

func (c *monitorCache) capture(d *dispatch.Dispatcher, now time.Time) (monitor.Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fetchedAt.IsZero() && now.Sub(c.fetchedAt) < monitorCacheTTL {
		return c.snapshot, c.err
	}
	c.snapshot, c.err = monitor.Capture(d.Board, now, monitor.DefaultStaleAfter)
	c.fetchedAt = now
	return c.snapshot, c.err
}

// methodTools 는 A2A JSON-RPC 메서드를 Dispatcher 도구 이름으로 잇는다
var methodTools = map[string]string{
	"tasks/send":             "a2a_send_message",
	"tasks/get":              "a2a_task_status",
	"a2a_task_status":        "a2a_task_status",
	"acp/agy":                "acp_delegate_to_agy",
	"acp_delegate_to_agy":    "acp_delegate_to_agy",
	"acp/control":            "acp_session_control",
	"acp_session_control":    "acp_session_control",
	"a2a/codex":              "a2a_delegate_to_codex",
	"a2a_delegate_to_codex":  "a2a_delegate_to_codex",
	"a2a/claude":             "a2a_delegate_to_claude",
	"a2a_delegate_to_claude": "a2a_delegate_to_claude",
	"a2a/agent":              "a2a_delegate_to_agent",
	"a2a_delegate_to_agent":  "a2a_delegate_to_agent",
	"a2a/group":              "a2a_delegate_group",
	"a2a_delegate_group":     "a2a_delegate_group",
	"a2a/group_status":       "a2a_group_status",
	"a2a_group_status":       "a2a_group_status",
	"a2a/pool":               "a2a_pool",
	"a2a_pool":               "a2a_pool",
	"a2a/role":               "a2a_agent_role",
	"a2a_agent_role":         "a2a_agent_role",
	"a2a/coord":              "a2a_coordinator_lease",
	"a2a_coordinator_lease":  "a2a_coordinator_lease",
	// 대화형 세션 레지스트리와 Long-Poll 대기(#91)
	"a2a/session":    "a2a_register_session",
	"a2a/sessions":   "a2a_list_sessions",
	"a2a/wait":       "a2a_wait_message",
	"a2a/queue":      "a2a_task_queue",
	"a2a_task_queue": "a2a_task_queue",
}

// NewMux 는 Go 1.22+ ServeMux 로 A2A HTTP 라우터를 만든다
func NewMux(d *dispatch.Dispatcher) *http.ServeMux {
	mux := http.NewServeMux()
	monitorSnapshots := &monitorCache{}
	handleCards := func(w http.ResponseWriter, r *http.Request) {
		params := map[string]any{}
		if cwd := r.URL.Query().Get("cwd"); cwd != "" {
			params["cwd"] = cwd
		}
		if agentID := r.URL.Query().Get("agent_id"); agentID != "" {
			params["agent_id"] = agentID
		}
		res, err := d.CallTool(r.Context(), "a2a_discover_agents", params)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, hideWorktreePaths(res))
	}
	mux.HandleFunc("GET /{$}", serveUI)
	mux.HandleFunc("GET /ui", serveUI)
	mux.HandleFunc("GET /v1/ui", serveUI)
	mux.HandleFunc("GET /v2/ui", serveUIV2)
	mux.HandleFunc("GET /v3/ui", serveUIV3)
	mux.HandleFunc("GET /v4/ui", serveUIV4)
	mux.HandleFunc("GET /.well-known/agent.json", handleCards)
	mux.HandleFunc("GET /agents", handleCards)
	mux.HandleFunc("GET /monitor/snapshot", func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := monitorSnapshots.capture(d, time.Now())
		if err != nil {
			log.Printf("monitor snapshot unavailable: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "snapshot unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, snapshot)
	})
	mux.HandleFunc("POST /a2a", func(w http.ResponseWriter, r *http.Request) {
		handlePost(d, w, r)
	})
	return mux
}

func handlePost(d *dispatch.Dispatcher, w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req jsonrpc.Request
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	toolName, ok := methodTools[req.Method]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": "unknown method: " + req.Method})
		return
	}
	actor := operatorActor(r, "A2A_PRIVILEGED_WRITE_TOKEN")
	if base, _ := req.Params["worktree_base"].(string); (base != "" || toolName == "a2a_delegate_group") && actor == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": "task worktrees require operator authentication"})
		return
	}
	if toolName == "a2a_task_queue" && actor == "" && queueNeedsOperator(req.Params) {
		writeJSON(w, http.StatusForbidden, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": "queue approval requires operator authentication"})
		return
	}
	var res any
	var err error
	if toolName == "a2a_pool" {
		res, err = d.CallPool(req.Params, poolActor(r))
	} else {
		res, err = d.CallTool(dispatch.WithPrivilegedActor(r.Context(), actor), toolName, req.Params)
	}
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, board.ErrPoolSetForbidden) || errors.Is(err, board.ErrRoleForbidden) || errors.Is(err, board.ErrCoordForbidden) || errors.Is(err, board.ErrForceForbidden) {
			status = http.StatusForbidden
		}
		writeJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": err.Error()})
		return
	}
	if (toolName == "a2a_task_status" || toolName == "a2a_task_queue" || toolName == "a2a_group_status") && actor == "" {
		res = hideWorktreePaths(res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
}

func queueNeedsOperator(params map[string]any) bool {
	if action, _ := params["action"].(string); action == "approve" {
		return true
	}
	approved, _ := params["approved"].(bool)
	return approved
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	b, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// ListenAndServe 는 ReadHeaderTimeout 이 걸린 A2A HTTP 서버를 띄운다.
// 토큰(ServerToken)이 있으면 모든 요청에 Bearer 토큰을 요구하고, 없으면 루프백 주소에서만 뜬다(#56).
// onListen 은 주소를 확보한 뒤 요청을 받기 전에 한 번 호출된다(nil 가능).
func ListenAndServe(d *dispatch.Dispatcher, addr string, onListen func()) error {
	token, err := ServerToken()
	if err != nil {
		return err
	}
	if err := checkExposure(addr, token); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if onListen != nil {
		onListen()
	}
	srv := &http.Server{
		Handler:           withHealthz(withPublicUI(RequireToken(token, NewMux(d)))),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return srv.Serve(ln)
}
