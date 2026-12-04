package notify

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	BackendDiscord  = "discord"
	BackendTelegram = "telegram"
	BackendKakao    = "kakao"
	BackendWebhook  = "webhook"
	BackendCommand  = "command"
)

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateBackendConfig(name string, cfg Config) error {
	switch name {
	case BackendDiscord, BackendWebhook:
		return validateSecretSource(name, "webhook_url", cfg.WebhookURLEnv, cfg.WebhookURLFile)
	case BackendTelegram:
		return validateTelegramConfig(cfg)
	case BackendKakao:
		return validateKakaoConfig(cfg)
	case BackendCommand:
		return validateCommandConfig(cfg)
	default:
		return nil
	}
}

func validateTelegramConfig(cfg Config) error {
	if err := validateSecretSource(BackendTelegram, "bot_token", cfg.BotTokenEnv, cfg.BotTokenFile); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.ChatID) == "" {
		return fmt.Errorf("telegram 백엔드는 chat_id 가 필요합니다")
	}
	if containsControl(cfg.ChatID) {
		return fmt.Errorf("chat_id 에 제어 문자를 넣을 수 없습니다")
	}
	return nil
}

func validateKakaoConfig(cfg Config) error {
	hasToken := cfg.AccessTokenEnv != "" || cfg.AccessTokenFile != ""
	hasWebhook := cfg.WebhookURLEnv != "" || cfg.WebhookURLFile != ""
	if hasToken == hasWebhook {
		return fmt.Errorf("kakao 백엔드는 access_token_* 또는 webhook_url_* 중 하나만 지정해야 합니다")
	}
	if hasToken {
		if err := validateSecretSource(BackendKakao, "access_token", cfg.AccessTokenEnv, cfg.AccessTokenFile); err != nil {
			return err
		}
		if strings.TrimSpace(cfg.LinkURL) == "" {
			return fmt.Errorf("kakao access_token 방식은 link_url 이 필요합니다")
		}
		if err := validateHTTPURL(cfg.LinkURL); err != nil {
			return fmt.Errorf("kakao link_url 오류: %w", err)
		}
		return nil
	}
	return validateSecretSource(BackendKakao, "webhook_url", cfg.WebhookURLEnv, cfg.WebhookURLFile)
}

func validateCommandConfig(cfg Config) error {
	if len(cfg.Command) == 0 || strings.TrimSpace(cfg.Command[0]) == "" {
		return fmt.Errorf("command 백엔드는 비어 있지 않은 command 배열이 필요합니다")
	}
	for _, arg := range cfg.Command {
		if strings.ContainsRune(arg, '\x00') {
			return fmt.Errorf("command 인자에 NUL 문자를 넣을 수 없습니다")
		}
	}
	return nil
}

func validateSecretSource(backend, base, envName, filePath string) error {
	if envName != "" && filePath != "" {
		return fmt.Errorf("%s 백엔드는 %s_env 와 %s_file 중 하나만 지정해야 합니다", backend, base, base)
	}
	if envName == "" && filePath == "" {
		return fmt.Errorf("%s 백엔드는 %s_env 또는 %s_file 이 필요합니다", backend, base, base)
	}
	if envName != "" {
		if !envNamePattern.MatchString(envName) {
			return fmt.Errorf("올바르지 않은 %s_env 환경변수 이름 형식", base)
		}
		return nil
	}
	return validateSecretFilePath(filePath, base+"_file")
}

func validateSecretFilePath(path, field string) error {
	if strings.TrimSpace(path) == "" || containsControl(path) {
		return fmt.Errorf("올바르지 않은 %s 경로 형식", field)
	}
	if !filepath.IsAbs(path) && !strings.HasPrefix(path, "~/") {
		return fmt.Errorf("%s 경로는 절대 경로 또는 ~/ 경로여야 합니다", field)
	}
	return nil
}

func validateHTTPURL(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("올바른 http 또는 https URL 형식이 아닙니다")
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return fmt.Errorf("올바른 http 또는 https URL 형식이 아닙니다")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("http 또는 https URL 이어야 합니다")
	}
	if u.Host == "" {
		return fmt.Errorf("URL 호스트가 비어 있습니다")
	}
	return nil
}

func containsControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
