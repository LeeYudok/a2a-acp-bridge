package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPBackendSecretNonExposure(t *testing.T) {
	t.Run("discord 5xx and transport error", func(t *testing.T) {
		const pathToken = "discord-super-secret-token-999"
		const querySecret = "sig-secret-42"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("failed " + r.URL.String() + " token=" + pathToken + " sig=" + querySecret))
		}))
		endpoint := srv.URL + "/api/webhooks/12345/" + pathToken + "?sig=" + querySecret
		t.Setenv("DOK3_TEST_DISCORD_REDACT", endpoint)
		n, err := New(Config{Enabled: true, Backend: BackendDiscord, WebhookURLEnv: "DOK3_TEST_DISCORD_REDACT"})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		err = n.Notify(context.Background(), testNotifyEvent())
		assertNoSecretLeak(t, err, endpoint, pathToken, querySecret)

		srv.Close()
		err = n.Notify(context.Background(), testNotifyEvent())
		assertNoSecretLeak(t, err, endpoint, pathToken, querySecret)
	})

	t.Run("telegram 502, ok=false and transport error", func(t *testing.T) {
		const token = "987654:TELEGRAM_SECRET_TOKEN_XYZ"
		mode := "http502"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mode == "http502" {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("bad token " + token + " path=" + r.URL.Path))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":false,"description":"unauthorized ` + token + `"}`))
		}))
		prev := telegramAPIBase
		t.Cleanup(func() { telegramAPIBase = prev })
		telegramAPIBase = srv.URL

		t.Setenv("DOK3_TEST_TELEGRAM_REDACT", token)
		n, err := New(Config{
			Enabled: true, Backend: BackendTelegram,
			BotTokenEnv: "DOK3_TEST_TELEGRAM_REDACT", ChatID: "42",
		})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), token)

		mode = "okfalse"
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), token)

		srv.Close()
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), token)
	})

	t.Run("kakao access token and webhook errors", func(t *testing.T) {
		const accessToken = "kakao-access-secret-888"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("expired Bearer " + accessToken))
		}))
		prev := kakaoAPIBase
		t.Cleanup(func() { kakaoAPIBase = prev })
		kakaoAPIBase = srv.URL

		t.Setenv("DOK3_TEST_KAKAO_TOKEN_REDACT", accessToken)
		n, err := New(Config{
			Enabled: true, Backend: BackendKakao,
			AccessTokenEnv: "DOK3_TEST_KAKAO_TOKEN_REDACT",
			LinkURL:        "https://example.com/tasks",
		})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), accessToken)
		srv.Close()
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), accessToken)

		const hookToken = "kakao-webhook-secret-777"
		hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("hook error " + r.URL.String()))
		}))
		hookURL := hookSrv.URL + "/chatbot/" + hookToken
		t.Setenv("DOK3_TEST_KAKAO_HOOK_REDACT", hookURL)
		kn, err := New(Config{Enabled: true, Backend: BackendKakao, WebhookURLEnv: "DOK3_TEST_KAKAO_HOOK_REDACT"})
		if err != nil {
			hookSrv.Close()
			t.Fatal(err)
		}
		assertNoSecretLeak(t, kn.Notify(context.Background(), testNotifyEvent()), hookURL, hookToken)
		hookSrv.Close()
		assertNoSecretLeak(t, kn.Notify(context.Background(), testNotifyEvent()), hookURL, hookToken)
	})

	t.Run("webhook userinfo, query and malformed URL", func(t *testing.T) {
		const user = "hookuser"
		const pass = "hook-password-123"
		const sig = "url-secret-sig"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("rejected " + r.URL.String() + " " + pass + " " + sig))
		}))
		endpoint := strings.Replace(srv.URL, "http://", "http://"+user+":"+pass+"@", 1) + "/hook?signature=" + sig
		t.Setenv("DOK3_TEST_WEBHOOK_REDACT", endpoint)
		n, err := New(Config{Enabled: true, Backend: BackendWebhook, WebhookURLEnv: "DOK3_TEST_WEBHOOK_REDACT"})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), endpoint, user, pass, sig, "/hook")
		srv.Close()
		assertNoSecretLeak(t, n.Notify(context.Background(), testNotifyEvent()), endpoint, user, pass, sig, "/hook")

		for _, malformed := range []string{
			"https://hooks.example.com/secret token-value",
			"https://hooks.example.com/%zz/token-value",
		} {
			t.Setenv("DOK3_TEST_WEBHOOK_MALFORMED", malformed)
			_, err = New(Config{Enabled: true, Backend: BackendWebhook, WebhookURLEnv: "DOK3_TEST_WEBHOOK_MALFORMED"})
			assertNoSecretLeak(t, err, malformed, "token-value", "hooks.example.com")
		}
	})
}

func assertNoSecretLeak(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("오류가 나와야 하는데 nil")
	}
	msg := err.Error()
	for _, secret := range secrets {
		if strings.Contains(msg, secret) {
			t.Errorf("오류에 비밀값 %q 노출됨: %s", secret, msg)
		}
	}
}
