package a2a

import (
	_ "embed"
	"net/http"
)

//go:embed ui.html
var uiHTML []byte

//go:embed ui_v2.html
var uiV2HTML []byte

//go:embed ui_v3.html
var uiV3HTML []byte

//go:embed ui_v4.html
var uiV4HTML []byte

func serveHTML(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(body)
}

func serveUI(w http.ResponseWriter, r *http.Request) {
	serveHTML(w, r, uiHTML)
}

func serveUIV2(w http.ResponseWriter, r *http.Request) {
	serveHTML(w, r, uiV2HTML)
}

func serveUIV3(w http.ResponseWriter, r *http.Request) {
	serveHTML(w, r, uiV3HTML)
}

func serveUIV4(w http.ResponseWriter, r *http.Request) {
	serveHTML(w, r, uiV4HTML)
}

// withPublicUI 는 GET/HEAD /, /ui, /v1/ui, /v2/ui 경로에 토큰 없이 정적 대시보드 HTML 을 제공한다.
// 보드 데이터(/monitor/snapshot, /a2a)는 여전히 RequireToken 뒤에서 보호된다.
func withPublicUI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			switch r.URL.Path {
			case "/", "/ui", "/v1/ui":
				serveUI(w, r)
				return
			case "/v2/ui":
				serveUIV2(w, r)
				return
			case "/v3/ui":
				serveUIV3(w, r)
				return
			case "/v4/ui":
				serveUIV4(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
