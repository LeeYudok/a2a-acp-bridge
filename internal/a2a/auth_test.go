package a2a

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRequireToken(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := RequireToken("s3cret", ok)
	cases := []struct {
		name, header string
		want         int
	}{
		{"없음", "", http.StatusUnauthorized},
		{"틀림", "Bearer nope", http.StatusUnauthorized},
		{"Bearer 없음", "s3cret", http.StatusUnauthorized},
		{"맞음", "Bearer s3cret", http.StatusNoContent},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/agents", nil)
		if c.header != "" {
			r.Header.Set("Authorization", c.header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: got %d want %d", c.name, w.Code, c.want)
		}
	}
	if RequireToken("", ok) == nil {
		t.Fatal("빈 토큰이면 원래 핸들러를 그대로 써야 한다")
	}
}

func TestServerTokenSources(t *testing.T) {
	t.Setenv("A2A_SERVER_TOKEN", "")
	t.Setenv("A2A_SERVER_TOKEN_FILE", "")
	if v, err := ServerToken(); v != "" || err != nil {
		t.Fatalf("미설정: %q %v", v, err)
	}
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_SERVER_TOKEN_FILE", f)
	if v, _ := ServerToken(); v != "from-file" {
		t.Fatalf("파일: %q", v)
	}
	t.Setenv("A2A_SERVER_TOKEN", "from-env")
	if v, _ := ServerToken(); v != "from-env" {
		t.Fatalf("환경변수 우선: %q", v)
	}
	t.Setenv("A2A_SERVER_TOKEN", "")
	t.Setenv("A2A_SERVER_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if _, err := ServerToken(); err == nil {
		t.Fatal("없는 파일은 오류여야 한다")
	}
}

func TestCheckExposure(t *testing.T) {
	for addr, wantErr := range map[string]bool{
		"127.0.0.1:8765": false,
		"localhost:8765": true,
		"[::1]:8765":     false,
		"0.0.0.0:8765":   true,
		":8765":          true,
		"192.168.0.5:1":  true,
	} {
		if err := checkExposure(addr, ""); (err != nil) != wantErr {
			t.Errorf("%s 토큰 없음: err=%v", addr, err)
		}
		if err := checkExposure(addr, "t"); err != nil {
			t.Errorf("%s 토큰 있음: %v", addr, err)
		}
	}
}

func TestRequireTokenAcceptsOperatorTokens(t *testing.T) {
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "op")
	t.Setenv("A2A_POOL_WRITE_TOKEN", "pool")
	var actor string
	h := RequireToken("srv", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor = operatorActor(r, "A2A_PRIVILEGED_WRITE_TOKEN")
		w.WriteHeader(http.StatusNoContent)
	}))
	for tok, wantActor := range map[string]string{"srv": "", "op": "user", "pool": ""} {
		r := httptest.NewRequest(http.MethodPost, "/a2a", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent || actor != wantActor {
			t.Errorf("%s: code=%d actor=%q want %q", tok, w.Code, actor, wantActor)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/a2a", nil)
	r.Header.Set("Authorization", "Bearer other")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("모르는 토큰: %d", w.Code)
	}
}

func TestHealthzBypassesTokenAndLeaksNothing(t *testing.T) {
	h := withHealthz(RequireToken("secret", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("보호된 핸들러가 불림: %s", r.URL.Path)
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	withHealthz(RequireToken("secret", http.NotFoundHandler())).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/agents", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("토큰 없는 /agents = %d, 원하는 값 401", rec.Code)
	}
	for _, req := range []*http.Request{httptest.NewRequest(http.MethodPost, "/healthz", nil), httptest.NewRequest(http.MethodGet, "/healthz/sub", nil)} {
		rec = httptest.NewRecorder()
		withHealthz(RequireToken("secret", http.NotFoundHandler())).ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s = %d, 원하는 값 401", req.Method, req.URL.Path, rec.Code)
		}
	}
}
