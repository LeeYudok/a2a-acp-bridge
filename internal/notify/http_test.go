package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscordNotifierFakeServer(t *testing.T) {
	var got discordPayload
	var gotMethod, gotCT, gotUA, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		gotUA = r.Header.Get("User-Agent")
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("payload 파싱 실패: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	t.Setenv("DOK3_TEST_DISCORD", srv.URL+"/api/webhooks/12345/discord-secret-token")
	n, err := New(Config{Enabled: true, Backend: BackendDiscord, WebhookURLEnv: "DOK3_TEST_DISCORD"})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Notify(context.Background(), testNotifyEvent()); err != nil {
		t.Fatalf("Notify 실패: %v", err)
	}
	if gotMethod != http.MethodPost || gotCT != "application/json" || gotUA != "dok3orchestrator-notify" {
		t.Errorf("요청 헤더/메서드 = (%s, %q, %q)", gotMethod, gotCT, gotUA)
	}
	if gotPath != "/api/webhooks/12345/discord-secret-token" {
		t.Errorf("path = %q", gotPath)
	}
	if got.Content != FormatMessage(testNotifyEvent()) {
		t.Errorf("content = %q, 원하는 값 %q", got.Content, FormatMessage(testNotifyEvent()))
	}
	if got.AllowedMentions.Parse == nil || len(got.AllowedMentions.Parse) != 0 {
		t.Errorf("allowed_mentions.parse = %#v, 원하는 값 []", got.AllowedMentions.Parse)
	}
}

func TestTelegramNotifierFakeServer(t *testing.T) {
	var got telegramPayload
	var gotPath string
	var okResp atomic.Bool
	okResp.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("payload 파싱 실패: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		if okResp.Load() {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":false,"description":"chat not found"}`))
	}))
	defer srv.Close()

	prev := telegramAPIBase
	t.Cleanup(func() { telegramAPIBase = prev })
	telegramAPIBase = srv.URL

	t.Setenv("DOK3_TEST_TELEGRAM", "123:secret-token")
	n, err := New(Config{
		Enabled: true, Backend: BackendTelegram,
		BotTokenEnv: "DOK3_TEST_TELEGRAM", ChatID: "42",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Notify(context.Background(), testNotifyEvent()); err != nil {
		t.Fatalf("Notify 실패: %v", err)
	}
	if want := "/bot123:secret-token/sendMessage"; gotPath != want {
		t.Errorf("path = %q, 원하는 값 %q", gotPath, want)
	}
	if got.ChatID != "42" || got.Text != FormatMessage(testNotifyEvent()) || !got.DisableWebPagePreview {
		t.Errorf("payload = %+v", got)
	}

	okResp.Store(false)
	if err := n.Notify(context.Background(), testNotifyEvent()); err == nil {
		t.Fatal("Telegram ok=false 응답인데 nil 반환")
	}
}

func TestKakaoNotifiersFakeServer(t *testing.T) {
	t.Run("webhook mode", func(t *testing.T) {
		var got textPayload
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("payload 파싱 실패: %v", err)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		t.Setenv("DOK3_TEST_KAKAO_WEBHOOK", srv.URL+"/kakao-hook")
		n, err := New(Config{Enabled: true, Backend: BackendKakao, WebhookURLEnv: "DOK3_TEST_KAKAO_WEBHOOK"})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Notify(context.Background(), testNotifyEvent()); err != nil {
			t.Fatalf("Notify 실패: %v", err)
		}
		if got.Text != FormatMessage(testNotifyEvent()) {
			t.Errorf("text = %q, 원하는 값 %q", got.Text, FormatMessage(testNotifyEvent()))
		}
	})

	t.Run("memo access token mode", func(t *testing.T) {
		var authorization, gotPath, gotCT string
		var template map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotCT = r.Header.Get("Content-Type")
			authorization = r.Header.Get("Authorization")
			if err := r.ParseForm(); err != nil {
				t.Errorf("form 파싱 실패: %v", err)
			}
			if err := json.Unmarshal([]byte(r.Form.Get("template_object")), &template); err != nil {
				t.Errorf("template_object 파싱 실패: %v", err)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"result_code":0}`))
		}))
		defer srv.Close()

		prev := kakaoAPIBase
		t.Cleanup(func() { kakaoAPIBase = prev })
		kakaoAPIBase = srv.URL

		tokenFile := writeSecretFile(t, 0o600, "access-secret\n")
		n, err := New(Config{
			Enabled: true, Backend: BackendKakao, AccessTokenFile: tokenFile,
			LinkURL: "https://example.com/tasks/101",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Notify(context.Background(), testNotifyEvent()); err != nil {
			t.Fatalf("Notify 실패: %v", err)
		}
		if gotPath != kakaoMemoSendPath || gotCT != "application/x-www-form-urlencoded" {
			t.Errorf("path=%q ct=%q", gotPath, gotCT)
		}
		if authorization != "Bearer access-secret" {
			t.Errorf("Authorization = %q", authorization)
		}
		link, _ := template["link"].(map[string]any)
		if template["object_type"] != "text" || template["text"] != FormatMessage(testNotifyEvent()) ||
			link["web_url"] != "https://example.com/tasks/101" || link["mobile_web_url"] != "https://example.com/tasks/101" {
			t.Errorf("template_object = %#v", template)
		}
	})
}

func TestWebhookFakeServerAndRedirectBlocked(t *testing.T) {
	t.Run("json payload via 0600 file secret", func(t *testing.T) {
		var got webhookPayload
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("payload 파싱 실패: %v", err)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		path := writeSecretFile(t, 0o600, srv.URL+"/from-file\n")
		n, err := New(Config{Enabled: true, Backend: BackendWebhook, WebhookURLFile: path})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Notify(context.Background(), testNotifyEvent()); err != nil {
			t.Fatalf("Notify 실패: %v", err)
		}
		if got.Message != FormatMessage(testNotifyEvent()) || got.TaskID != "task-101" ||
			got.Agent != "codex" || got.State != StateCompleted ||
			got.Project != "dok3orchestrator" || got.DurationSeconds != 65 {
			t.Errorf("payload = %+v", got)
		}
	})

	t.Run("redirects are not followed", func(t *testing.T) {
		var targetCalled atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetCalled.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		defer redirector.Close()

		t.Setenv("DOK3_TEST_REDIRECT_HOOK", redirector.URL+"/redirect-secret-token")
		n, err := New(Config{Enabled: true, Backend: BackendWebhook, WebhookURLEnv: "DOK3_TEST_REDIRECT_HOOK"})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Notify(context.Background(), testNotifyEvent()); err == nil {
			t.Fatal("리다이렉트 응답인데 nil 반환")
		}
		if targetCalled.Load() {
			t.Fatal("리다이렉트를 따라가 대상 서버를 호출함")
		}
	})
}

func testNotifyEvent() Event {
	return Event{
		TaskID: "task-101", Agent: "codex", State: StateCompleted,
		Project: "dok3orchestrator", Summary: "완료", Duration: 65 * time.Second,
	}
}
