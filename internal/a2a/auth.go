package a2a

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
)

// ServerToken 은 serve-a2a 접근 토큰을 읽는다. A2A_SERVER_TOKEN 이 먼저이고, 없으면 A2A_SERVER_TOKEN_FILE 을 읽는다.
// 둘 다 없으면 빈 문자열(인증 끔)을 돌려준다.
func ServerToken() (string, error) {
	if v := strings.TrimSpace(os.Getenv("A2A_SERVER_TOKEN")); v != "" {
		return v, nil
	}
	path := os.Getenv("A2A_SERVER_TOKEN_FILE")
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

// RequireToken 은 token 이 있으면 모든 요청에 Authorization: Bearer <token> 을 요구한다.
func RequireToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(value)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="dok3-orchestrator"`)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isLoopback 은 addr 의 호스트가 루프백(127.0.0.0/8, ::1, localhost)인지 본다. 빈 호스트(모든 인터페이스)는 아니다.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkExposure 는 토큰 없이 루프백 밖에 여는 것을 막는다.
func checkExposure(addr, token string) error {
	if token == "" && !isLoopback(addr) {
		return fmt.Errorf("%s 는 루프백 주소가 아니다 — A2A_SERVER_TOKEN 또는 A2A_SERVER_TOKEN_FILE 을 설정해야 띄운다", addr)
	}
	return nil
}
