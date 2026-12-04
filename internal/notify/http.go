package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	telegramSendMessage = "/sendMessage"
	kakaoMemoSendPath   = "/v2/api/talk/memo/default/send"
)

var (
	telegramAPIBase = "https://api.telegram.org"
	kakaoAPIBase    = "https://kapi.kakao.com"
)

func init() {
	Register(BackendDiscord, func(cfg Config) (Notifier, error) {
		return newWebhookNotifier(BackendDiscord, cfg)
	})
	Register(BackendKakao, NewKakaoNotifier)
	Register(BackendWebhook, func(cfg Config) (Notifier, error) {
		return newWebhookNotifier(BackendWebhook, cfg)
	})
	Register(BackendTelegram, NewTelegramNotifier)
}

type httpNotifier struct {
	backend     string
	endpoint    string
	secret      string
	chatID      string
	linkURL     string
	accessToken string
	client      *http.Client
}

func newWebhookNotifier(backend string, cfg Config) (Notifier, error) {
	if err := validateBackendConfig(backend, cfg); err != nil {
		return nil, err
	}
	endpoint, err := resolveSecret(cfg.WebhookURLEnv, cfg.WebhookURLFile, "webhook_url")
	if err != nil {
		return nil, err
	}
	if err := validateHTTPURL(endpoint); err != nil {
		return nil, fmt.Errorf("%s webhook_url 오류: %w", backend, err)
	}
	return &httpNotifier{backend: backend, endpoint: endpoint, client: newHTTPClient()}, nil
}

// NewTelegramNotifier 는 Telegram Bot API 알림 백엔드를 만든다.
func NewTelegramNotifier(cfg Config) (Notifier, error) {
	if err := validateBackendConfig(BackendTelegram, cfg); err != nil {
		return nil, err
	}
	token, err := resolveSecret(cfg.BotTokenEnv, cfg.BotTokenFile, "bot_token")
	if err != nil {
		return nil, err
	}
	return &httpNotifier{
		backend:  BackendTelegram,
		endpoint: telegramAPIBase,
		secret:   token,
		chatID:   cfg.ChatID,
		client:   newHTTPClient(),
	}, nil
}

// NewKakaoNotifier 는 Kakao webhook 또는 access token 알림 백엔드를 만든다.
func NewKakaoNotifier(cfg Config) (Notifier, error) {
	if err := validateBackendConfig(BackendKakao, cfg); err != nil {
		return nil, err
	}
	if cfg.AccessTokenEnv != "" || cfg.AccessTokenFile != "" {
		token, err := resolveSecret(cfg.AccessTokenEnv, cfg.AccessTokenFile, "access_token")
		if err != nil {
			return nil, err
		}
		return &httpNotifier{
			backend:     BackendKakao,
			endpoint:    kakaoAPIBase + kakaoMemoSendPath,
			accessToken: token,
			linkURL:     cfg.LinkURL,
			client:      newHTTPClient(),
		}, nil
	}
	endpoint, err := resolveSecret(cfg.WebhookURLEnv, cfg.WebhookURLFile, "webhook_url")
	if err != nil {
		return nil, err
	}
	if err := validateHTTPURL(endpoint); err != nil {
		return nil, fmt.Errorf("kakao webhook_url 오류: %w", err)
	}
	return &httpNotifier{backend: BackendKakao, endpoint: endpoint, client: newHTTPClient()}, nil
}

func (n *httpNotifier) Notify(ctx context.Context, ev Event) error {
	if ev.Project == "" && ev.Cwd != "" {
		ev.Project = ResolveProject(ctx, ev.Cwd)
	}
	message := FormatMessage(ev)
	switch n.backend {
	case BackendDiscord:
		return postJSON(ctx, n.client, n.backend, n.endpoint, discordPayload{
			Content:         message,
			AllowedMentions: discordAllowedMentions{Parse: []string{}},
		}, n.endpoint)
	case BackendTelegram:
		endpoint := strings.TrimRight(n.endpoint, "/") + "/bot" + url.PathEscape(n.secret) + telegramSendMessage
		return postJSON(ctx, n.client, n.backend, endpoint, telegramPayload{
			ChatID:                n.chatID,
			Text:                  message,
			DisableWebPagePreview: true,
		}, n.secret, endpoint)
	case BackendKakao:
		if n.accessToken != "" {
			return n.postKakaoMemo(ctx, message)
		}
		return postJSON(ctx, n.client, n.backend, n.endpoint, textPayload{Text: message}, n.endpoint)
	case BackendWebhook:
		return postJSON(ctx, n.client, n.backend, n.endpoint, webhookPayload{
			Message:         message,
			TaskID:          ev.TaskID,
			Agent:           ev.Agent,
			State:           ev.State,
			Project:         ev.Project,
			Summary:         ev.Summary,
			DurationSeconds: ev.Duration.Seconds(),
		}, n.endpoint)
	default:
		return fmt.Errorf("지원하지 않는 HTTP notify 백엔드: %q", n.backend)
	}
}

func (n *httpNotifier) postKakaoMemo(ctx context.Context, message string) error {
	template, err := json.Marshal(map[string]any{
		"object_type": "text",
		"text":        message,
		"link": map[string]string{
			"web_url":        n.linkURL,
			"mobile_web_url": n.linkURL,
		},
	})
	if err != nil {
		return fmt.Errorf("kakao notify payload 생성 실패: %w", err)
	}
	form := url.Values{"template_object": {string(template)}}
	return postForm(ctx, n.client, n.backend, n.endpoint, form, "Bearer "+n.accessToken, n.accessToken)
}

type discordPayload struct {
	Content         string                 `json:"content"`
	AllowedMentions discordAllowedMentions `json:"allowed_mentions"`
}

type discordAllowedMentions struct {
	Parse []string `json:"parse"`
}

type telegramPayload struct {
	ChatID                string `json:"chat_id"`
	Text                  string `json:"text"`
	DisableWebPagePreview bool   `json:"disable_web_page_preview"`
}

type textPayload struct {
	Text string `json:"text"`
}

type webhookPayload struct {
	Message         string  `json:"message"`
	TaskID          string  `json:"task_id,omitempty"`
	Agent           string  `json:"agent,omitempty"`
	State           string  `json:"state"`
	Project         string  `json:"project,omitempty"`
	Summary         string  `json:"summary,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
}

func postJSON(ctx context.Context, client *http.Client, backend, endpoint string, payload any, secrets ...string) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("%s notify payload 생성 실패: %w", backend, err)
	}
	return doRequest(ctx, client, backend, endpoint, bytes.NewReader(body), "application/json", "", secrets...)
}

func postForm(ctx context.Context, client *http.Client, backend, endpoint string, form url.Values, authorization string, secrets ...string) error {
	return doRequest(ctx, client, backend, endpoint, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", authorization, secrets...)
}

func doRequest(ctx context.Context, client *http.Client, backend, endpoint string, body io.Reader, contentType, authorization string, secrets ...string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return sanitizeHTTPError(backend, err, secrets...)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "dok3orchestrator-notify")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if client == nil {
		client = newHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return sanitizeHTTPError(backend, err, secrets...)
	}
	defer resp.Body.Close()
	detail, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if readErr != nil {
		return sanitizeHTTPError(backend, readErr, secrets...)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		text := strings.TrimSpace(redactSecrets(string(detail), secrets...))
		if text != "" {
			return fmt.Errorf("%s notify 응답 %s: %s", backend, resp.Status, text)
		}
		return fmt.Errorf("%s notify 응답 %s", backend, resp.Status)
	}
	if backend == BackendTelegram {
		return checkTelegramOK(detail, secrets...)
	}
	return nil
}

func checkTelegramOK(body []byte, secrets ...string) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var resp struct {
		OK          *bool  `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.OK == nil || *resp.OK {
		return nil
	}
	desc := strings.TrimSpace(redactSecrets(resp.Description, secrets...))
	if desc != "" {
		return fmt.Errorf("telegram notify API 오류: %s", desc)
	}
	return fmt.Errorf("telegram notify API 오류")
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: DefaultTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
