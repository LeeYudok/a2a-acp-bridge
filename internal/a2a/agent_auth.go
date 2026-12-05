package a2a

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

const (
	agentCredentialsFileEnv = identity.CredentialsFileEnv
	maxAgentCredentialsSize = identity.MaxRegistrySize
)

func serverHandler(d *dispatch.Dispatcher, addr string, next http.Handler) (http.Handler, error) {
	if path, configured := os.LookupEnv(agentCredentialsFileEnv); configured {
		if !isLoopback(addr) {
			return nil, fmt.Errorf("%s requires a loopback listener", agentCredentialsFileEnv)
		}
		if _, err := loadAgentCredentials(path); err != nil {
			return nil, fmt.Errorf("validate %s: %w", agentCredentialsFileEnv, err)
		}
		if d != nil && d.Board != nil {
			if err := d.Board.CheckPrivatePermissions(); err != nil {
				return nil, fmt.Errorf("validate private storage: %w", err)
			}
		}
		return withHealthz(requireAgentCredentials(path, d, next)), nil
	}

	token, err := ServerToken()
	if err != nil {
		return nil, err
	}
	if err := checkExposure(addr, token); err != nil {
		return nil, err
	}
	return withHealthz(withPublicUI(RequireToken(token, next))), nil
}

func loadAgentCredentials(path string) (*identity.Registry, error) {
	return identity.LoadFile(path)
}

func requireAgentCredentials(path string, d *dispatch.Dispatcher, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := agentBearer(r.Header)
		if !ok {
			auditHTTPAuthDenied(d, r, "missing or malformed bearer header")
			writeUnauthorized(w)
			return
		}
		// Open a fresh snapshot so an atomic replacement takes effect on the next request.
		registry, err := loadAgentCredentials(path)
		if err != nil {
			auditHTTPAuthDenied(d, r, "credentials registry unavailable")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "authentication unavailable"})
			return
		}
		principal, ok := registry.Authenticate(token, time.Now())
		if !ok {
			auditHTTPAuthDenied(d, r, "invalid, expired, or revoked credential")
			writeUnauthorized(w)
			return
		}
		ctx := identity.WithRegistry(identity.WithPrincipal(r.Context(), principal), registry)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func auditHTTPAuthDenied(d *dispatch.Dispatcher, r *http.Request, reason string) {
	if d == nil || d.Board == nil {
		return
	}
	_ = d.Board.RecordAudit(board.AuditEntry{
		Event:   "auth.denied",
		Actor:   "anonymous",
		Target:  r.Method + " " + r.URL.Path,
		Outcome: "denied",
		Reason:  reason,
	})
}

func agentBearer(header http.Header) (string, bool) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	return token, ok && strings.EqualFold(scheme, "Bearer") && token != ""
}

func isOrdinaryAgent(r *http.Request) bool {
	principal, ok := identity.FromContext(r.Context())
	return ok && principal.Role != identity.RoleAdmin
}
