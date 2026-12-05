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

// privilegedTokenEnvs 는 서버 관문도 통과시키는 운영자 토큰 환경변수다. 같은 Authorization 헤더를 쓰므로
// 운영자는 자기 토큰 하나로 접근과 권한을 함께 얻는다(#56 리뷰).
var privilegedTokenEnvs = []string{"A2A_PRIVILEGED_WRITE_TOKEN", "A2A_POOL_WRITE_TOKEN"}

// RequireToken 은 token 이 있으면 모든 요청에 Authorization: Bearer 로 서버 토큰 또는 운영자 토큰을 요구한다.
// 서버 토큰은 접근만 주고, 운영자 권한은 뒤의 operatorActor 가 따로 판정한다.
func RequireToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !acceptedToken(token, value) {
			writeUnauthorized(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="dok3orchestrator"`)
	writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
}

func acceptedToken(server, value string) bool {
	match := subtle.ConstantTimeCompare([]byte(server), []byte(value)) == 1
	for _, env := range privilegedTokenEnvs {
		if k := os.Getenv(env); k != "" && subtle.ConstantTimeCompare([]byte(k), []byte(value)) == 1 {
			match = true
		}
	}
	return match
}

// isLoopback 은 addr 의 호스트가 루프백 IP 리터럴(127.0.0.0/8, ::1)인지 본다. 이름(localhost 포함)은 해석 결과가
// 바뀔 수 있어 인정하지 않고, 빈 호스트(모든 인터페이스)도 아니다.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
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

// withHealthz 는 GET /healthz 에 토큰 없이 200 ok 를 준다. 상주 서비스 감시용이며 다른 정보는 내보내지 않는다(#76).
func withHealthz(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("ok"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
