package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const maxSecretFileBytes = 8 << 10

var (
	// ErrSecretMissing 은 설정된 환경변수나 비밀 파일에 값이 없을 때 반환한다.
	ErrSecretMissing = errors.New("알림 비밀값이 비어 있습니다")
	// ErrSecretFilePerm 은 비밀 파일 권한이 0600보다 넓을 때 반환한다.
	ErrSecretFilePerm = errors.New("알림 비밀 파일 권한은 0600 이하여야 합니다")
	// ErrSecretSymlink 는 비밀 파일 경로가 심볼릭 링크일 때 반환한다.
	ErrSecretSymlink = errors.New("알림 비밀 파일에 심볼릭 링크는 허용되지 않습니다")
)

func resolveSecret(envName, filePath, base string) (string, error) {
	if envName != "" {
		return lookupEnvSecret(envName, base+"_env")
	}
	return readSecretFile(filePath, base+"_file")
}

func lookupEnvSecret(name, field string) (string, error) {
	value, ok := os.LookupEnv(name)
	value = strings.TrimSpace(value)
	if !ok || value == "" {
		return "", fmt.Errorf("%s 환경변수 %s: %w", field, name, ErrSecretMissing)
	}
	if containsControl(value) {
		return "", fmt.Errorf("%s 환경변수 %s 값에 제어 문자가 포함되었습니다", field, name)
	}
	return value, nil
}

func readSecretFile(path, field string) (string, error) {
	resolved, err := expandSecretPath(path)
	if err != nil {
		return "", fmt.Errorf("%s 경로 해석 실패: %w", field, err)
	}
	linkInfo, err := os.Lstat(resolved)
	if err != nil {
		return "", fmt.Errorf("%s 파일 확인 실패: %w", field, err)
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s: %w", field, ErrSecretSymlink)
	}
	if !linkInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s 일반 파일이 아닙니다", field)
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", fmt.Errorf("%s 파일 열기 실패: %w", field, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%s 파일 상태 확인 실패: %w", field, err)
	}
	if !os.SameFile(linkInfo, info) || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s 파일이 검사 중 변경되었습니다", field)
	}
	if perm := info.Mode().Perm(); perm&0o177 != 0 {
		return "", fmt.Errorf("%s 권한 %04o: %w", field, perm, ErrSecretFilePerm)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSecretFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("%s 파일 읽기 실패: %w", field, err)
	}
	if len(raw) > maxSecretFileBytes {
		return "", fmt.Errorf("%s 파일 크기가 허용 상한(%dB)을 넘었습니다", field, maxSecretFileBytes)
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return "", fmt.Errorf("%s: %w", field, ErrSecretMissing)
	}
	if containsControl(value) {
		return "", fmt.Errorf("%s 파일 값에 제어 문자가 포함되었습니다", field)
	}
	return value, nil
}

func expandSecretPath(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return filepath.Clean(path), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	resolved := filepath.Join(home, strings.TrimPrefix(path, "~/"))
	rel, err := filepath.Rel(home, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("~/ 경로가 홈 디렉터리를 벗어납니다")
	}
	return resolved, nil
}

func sanitizeHTTPError(backend string, err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s notify 전송 취소: %w", backend, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s notify 전송 시간 초과: %w", backend, context.DeadlineExceeded)
	}
	cause := err
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		cause = urlErr.Err
	}
	return fmt.Errorf("%s notify 전송 실패: %s", backend, redactSecrets(cause.Error(), secrets...))
}

func redactSecrets(text string, secrets ...string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	out := text
	for _, needle := range secretNeedles(secrets) {
		out = strings.ReplaceAll(out, needle, "[REDACTED]")
	}
	return out
}

func secretNeedles(secrets []string) []string {
	seen := make(map[string]struct{}, len(secrets)*8)
	add := func(s string) {
		if s != "" && s != "/" {
			seen[s] = struct{}{}
		}
	}
	for _, secret := range secrets {
		add(secret)
		add(url.PathEscape(secret))
		add(url.QueryEscape(secret))
		addURLNeedles(add, secret)
	}
	out := make([]string, 0, len(seen))
	for needle := range seen {
		out = append(out, needle)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func addURLNeedles(add func(string), raw string) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return
	}
	add(u.Host)
	add(u.Hostname())
	add(u.Path)
	add(u.EscapedPath())
	add(u.RawQuery)
	add(u.Fragment)
	for _, seg := range strings.Split(u.Path, "/") {
		if len(seg) >= 8 {
			add(seg)
		}
	}
	for _, vals := range u.Query() {
		for _, v := range vals {
			if len(v) >= 4 {
				add(v)
			}
		}
	}
	if u.User != nil {
		add(u.User.String())
		add(u.User.Username())
		if pw, ok := u.User.Password(); ok {
			add(pw)
		}
	}
}
