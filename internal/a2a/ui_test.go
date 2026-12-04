package a2a

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublicUIAndTokenProtection(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("protected"))
	})
	h := withHealthz(withPublicUI(RequireToken("secret-token", inner)))

	for _, path := range []string{"/", "/ui"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("GET %s Content-Type = %q, want text/html", path, ct)
		}
		if !strings.Contains(rec.Body.String(), "dok3orchestrator") {
			t.Fatalf("GET %s body missing dok3orchestrator", path)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/monitor/snapshot", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /monitor/snapshot without token = %d, want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/monitor/snapshot", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /monitor/snapshot with token = %d, want 200", rec.Code)
	}
}
