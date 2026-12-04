package notify

import "testing"

func TestBackendConfigValidation(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{
			name: "discord env",
			cfg:  Config{Enabled: true, Backend: BackendDiscord, WebhookURLEnv: "DISCORD_WEBHOOK"},
		},
		{
			name:    "discord missing source",
			cfg:     Config{Enabled: true, Backend: BackendDiscord},
			wantErr: true,
		},
		{
			name:    "discord ambiguous source",
			cfg:     Config{Enabled: true, Backend: BackendDiscord, WebhookURLEnv: "HOOK", WebhookURLFile: "/tmp/hook"},
			wantErr: true,
		},
		{
			name:    "discord invalid env name",
			cfg:     Config{Enabled: true, Backend: BackendDiscord, WebhookURLEnv: "BAD-NAME"},
			wantErr: true,
		},
		{
			name:    "discord relative file",
			cfg:     Config{Enabled: true, Backend: BackendDiscord, WebhookURLFile: "hook.txt"},
			wantErr: true,
		},
		{
			name: "telegram",
			cfg:  Config{Enabled: true, Backend: BackendTelegram, BotTokenEnv: "BOT_TOKEN", ChatID: "123"},
		},
		{
			name:    "telegram missing chat",
			cfg:     Config{Enabled: true, Backend: BackendTelegram, BotTokenEnv: "BOT_TOKEN"},
			wantErr: true,
		},
		{
			name:    "telegram control in chat",
			cfg:     Config{Enabled: true, Backend: BackendTelegram, BotTokenEnv: "BOT_TOKEN", ChatID: "1\n2"},
			wantErr: true,
		},
		{
			name: "kakao token",
			cfg: Config{
				Enabled: true, Backend: BackendKakao, AccessTokenEnv: "KAKAO_TOKEN",
				LinkURL: "https://example.com/tasks",
			},
		},
		{
			name:    "kakao token missing link",
			cfg:     Config{Enabled: true, Backend: BackendKakao, AccessTokenEnv: "KAKAO_TOKEN"},
			wantErr: true,
		},
		{
			name: "kakao webhook",
			cfg:  Config{Enabled: true, Backend: BackendKakao, WebhookURLEnv: "KAKAO_WEBHOOK"},
		},
		{
			name:    "kakao missing source",
			cfg:     Config{Enabled: true, Backend: BackendKakao},
			wantErr: true,
		},
		{
			name: "kakao ambiguous source",
			cfg: Config{
				Enabled: true, Backend: BackendKakao, AccessTokenEnv: "KAKAO_TOKEN",
				WebhookURLEnv: "KAKAO_WEBHOOK", LinkURL: "https://example.com/tasks",
			},
			wantErr: true,
		},
		{
			name: "command",
			cfg:  Config{Enabled: true, Backend: BackendCommand, Command: []string{"/bin/echo"}},
		},
		{
			name:    "command empty",
			cfg:     Config{Enabled: true, Backend: BackendCommand},
			wantErr: true,
		},
		{
			name:    "command NUL",
			cfg:     Config{Enabled: true, Backend: BackendCommand, Command: []string{"/bin/echo", "a\x00b"}},
			wantErr: true,
		},
		{
			name: "generic webhook",
			cfg:  Config{Enabled: true, Backend: BackendWebhook, WebhookURLFile: "/tmp/webhook"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("오류가 나와야 하는데 nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("유효한 설정 거부: %v", err)
			}
		})
	}
}

func TestRegisteredNotifyBackends(t *testing.T) {
	got := Registered()
	for _, want := range []string{
		DefaultBackend, BackendDiscord, BackendTelegram, BackendKakao, BackendWebhook, BackendCommand,
	} {
		found := false
		for _, name := range got {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("등록된 백엔드에 %q 없음: %v", want, got)
		}
	}
}
