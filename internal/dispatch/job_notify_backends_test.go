package dispatch

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestJobNotifyWebhookAndSecretRedactionEndToEnd(t *testing.T) {
	fastNotifyRetry(t)

	t.Run("webhook backend delivers JSON on completion", func(t *testing.T) {
		var mu sync.Mutex
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("webhook JSON 파싱 실패: %v", err)
			}
			mu.Lock()
			got = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		t.Setenv("DOK3_TEST_E2E_WEBHOOK", srv.URL+"/notify-hook")
		writeJobsOffContract(t, `{"notify":{"enabled":true,"backend":"webhook","webhook_url_env":"DOK3_TEST_E2E_WEBHOOK","states":["completed"]}}`)
		d := newTestDispatcher(t, newMockPool(t))
		task := delegateAgy(t, d, map[string]any{"prompt": "hello webhook", "verify": "true"})
		d.Wait()
		if task.State != "completed" {
			t.Fatalf("state = %s, want completed", task.State)
		}
		mu.Lock()
		defer mu.Unlock()
		if got == nil || got["task_id"] != task.TaskID || got["state"] != "completed" || got["agent"] != "agy" {
			t.Fatalf("webhook payload = %#v", got)
		}
	})

	t.Run("failed discord webhook does not leak secret to logs or board", func(t *testing.T) {
		const secretToken = "discord-e2e-secret-token-xyz"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom " + r.URL.String() + " " + secretToken))
		}))
		defer srv.Close()

		endpoint := srv.URL + "/api/webhooks/99/" + secretToken
		t.Setenv("DOK3_TEST_E2E_DISCORD_SECRET", endpoint)
		writeJobsOffContract(t, `{"notify":{"enabled":true,"backend":"discord","webhook_url_env":"DOK3_TEST_E2E_DISCORD_SECRET","states":["completed"]}}`)

		var logBuf bytes.Buffer
		prevOut := log.Writer()
		log.SetOutput(&logBuf)
		t.Cleanup(func() { log.SetOutput(prevOut) })

		d := newTestDispatcher(t, newMockPool(t))
		task := delegateAgy(t, d, map[string]any{"prompt": "fail discord notify", "verify": "true"})
		d.Wait()
		if task.State != "completed" {
			t.Fatalf("state = %s, want completed", task.State)
		}
		logs := logBuf.String()
		if !strings.Contains(logs, "dok3orchestrator notify failed") {
			t.Fatalf("실패 로그가 기록되지 않음: %s", logs)
		}
		if strings.Contains(logs, secretToken) || strings.Contains(logs, endpoint) {
			t.Fatalf("로그에 비밀값이 노출됨: %s", logs)
		}
		rawTask, err := json.Marshal(task)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawTask), secretToken) {
			t.Fatalf("보드 태스크에 비밀값이 노출됨: %s", string(rawTask))
		}
	})
}

func TestJobNotifyCommandBackendEndToEnd(t *testing.T) {
	fastNotifyRetry(t)
	outFile := filepath.Join(t.TempDir(), "event.json")
	cfgJSON, err := json.Marshal(map[string]any{
		"prompt_contract": "off",
		"notify": map[string]any{
			"enabled": true,
			"backend": "command",
			"states":  []string{"completed"},
			"command": []string{"sh", "-c", `cat > "$1"`, "notify", outFile},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeJobsConfig(t, string(cfgJSON))

	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "hello command hook", "verify": "true"})
	d.Wait()
	if task.State != "completed" {
		t.Fatalf("state = %s, want completed", task.State)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("command 훅 출력 파일 없음: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("command stdin JSON 파싱 실패 (%q): %v", string(raw), err)
	}
	if got["task_id"] != task.TaskID || got["state"] != "completed" || got["agent"] != "agy" {
		t.Fatalf("command JSON = %#v", got)
	}
}
