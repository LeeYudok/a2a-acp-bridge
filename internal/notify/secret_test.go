package notify

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretSources(t *testing.T) {
	t.Run("environment", func(t *testing.T) {
		t.Setenv("DOK3_TEST_SECRET", " env-secret\n")
		got, err := resolveSecret("DOK3_TEST_SECRET", "", "webhook_url")
		if err != nil {
			t.Fatalf("환경변수 비밀값 읽기 실패: %v", err)
		}
		if got != "env-secret" {
			t.Fatalf("비밀값 = %q, 원하는 값 env-secret", got)
		}
	})

	t.Run("missing environment", func(t *testing.T) {
		t.Setenv("DOK3_TEST_MISSING", "")
		_, err := resolveSecret("DOK3_TEST_MISSING", "", "webhook_url")
		if !errors.Is(err, ErrSecretMissing) {
			t.Fatalf("오류 = %v, 원하는 값 ErrSecretMissing", err)
		}
	})

	t.Run("file", func(t *testing.T) {
		path := writeSecretFile(t, 0o600, "file-secret\n")
		got, err := resolveSecret("", path, "webhook_url")
		if err != nil {
			t.Fatalf("비밀 파일 읽기 실패: %v", err)
		}
		if got != "file-secret" {
			t.Fatalf("비밀값 = %q, 원하는 값 file-secret", got)
		}
	})

	t.Run("file permissions", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			mode    os.FileMode
			wantErr bool
		}{
			{"0600 allowed", 0o600, false},
			{"0400 allowed", 0o400, false},
			{"0644 rejected", 0o644, true},
			{"0640 rejected", 0o640, true},
			{"0604 rejected", 0o604, true},
			{"0700 rejected", 0o700, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := writeSecretFile(t, tc.mode, "secret")
				_, err := resolveSecret("", path, "webhook_url")
				if tc.wantErr && !errors.Is(err, ErrSecretFilePerm) {
					t.Fatalf("mode %04o 오류 = %v, 원하는 값 ErrSecretFilePerm", tc.mode, err)
				}
				if !tc.wantErr && err != nil {
					t.Fatalf("mode %04o 허용되어야 하는데 오류: %v", tc.mode, err)
				}
			})
		}
	})

	t.Run("raw URL placed in env field is not echoed", func(t *testing.T) {
		const rawSecret = "https://discord.com/api/webhooks/1/super-secret-value"
		err := (Config{Enabled: true, Backend: BackendDiscord, WebhookURLEnv: rawSecret}).Validate()
		if err == nil {
			t.Fatal("오류가 나와야 하는데 nil")
		}
		if strings.Contains(err.Error(), "super-secret-value") || strings.Contains(err.Error(), "discord.com") {
			t.Fatalf("검증 오류에 비밀 URL 이 노출됨: %v", err)
		}
	})

	t.Run("symlink rejected", func(t *testing.T) {
		target := writeSecretFile(t, 0o600, "secret")
		link := filepath.Join(t.TempDir(), "secret-link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		_, err := resolveSecret("", link, "webhook_url")
		if !errors.Is(err, ErrSecretSymlink) {
			t.Fatalf("오류 = %v, 원하는 값 ErrSecretSymlink", err)
		}
	})

	t.Run("empty file", func(t *testing.T) {
		path := writeSecretFile(t, 0o600, " \n")
		_, err := resolveSecret("", path, "webhook_url")
		if !errors.Is(err, ErrSecretMissing) {
			t.Fatalf("오류 = %v, 원하는 값 ErrSecretMissing", err)
		}
	})

	t.Run("file size limit", func(t *testing.T) {
		path := writeSecretFile(t, 0o600, strings.Repeat("x", maxSecretFileBytes+1))
		_, err := resolveSecret("", path, "webhook_url")
		if err == nil || !strings.Contains(err.Error(), "허용 상한") {
			t.Fatalf("오류 = %v, 원하는 값 크기 상한 오류", err)
		}
	})
}

func TestSecretFileTildeCannotEscapeHome(t *testing.T) {
	if _, err := expandSecretPath("~/../outside"); err == nil {
		t.Fatal("~/.. 경로가 홈 밖으로 나가는데 허용됨")
	}
}

func writeSecretFile(t *testing.T, mode os.FileMode, value string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(value), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}
