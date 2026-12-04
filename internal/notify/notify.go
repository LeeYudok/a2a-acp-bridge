// Package notify 는 작업 상태 변화 알림 인터페이스와 백엔드 레지스트리를 제공한다(#93).
package notify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// 알림 대상 작업 상태
const (
	StateCompleted     = "completed"
	StateFailed        = "failed"
	StateInputRequired = "input-required"
	StateSuspended     = "suspended"
	StateCoordinator   = "coordinator"

	DefaultBackend      = "notify_queue"
	DefaultSummaryLimit = 200
	DefaultTimeout      = 15 * time.Second
	DefaultRetryDelay   = 1 * time.Second
	gitResolveTimeout   = 5 * time.Second
)

var (
	// ErrUnknownBackend 는 등록되지 않은 알림 백엔드를 지정했을 때 반환한다.
	ErrUnknownBackend = errors.New("등록되지 않은 notify 백엔드")

	hostPattern   = regexp.MustCompile(`^[A-Za-z0-9._@-]+$`)
	sourcePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	dbPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	registryMu sync.RWMutex
	registry   = map[string]Factory{}
)

// Event 는 알림 백엔드에 전달하는 작업 상태 변화 이벤트다.
type Event struct {
	TaskID   string
	Agent    string
	State    string
	Cwd      string
	Project  string
	Summary  string
	Duration time.Duration
}

// Config 는 jobs.json 의 notify 설정이다. 비밀값은 직접 두지 않고 환경변수나 파일로 참조한다.
type Config struct {
	Enabled         bool     `json:"enabled"`
	Backend         string   `json:"backend,omitempty"`
	States          []string `json:"states,omitempty"`
	Host            string   `json:"host,omitempty"`
	Source          string   `json:"source,omitempty"`
	DB              string   `json:"db,omitempty"`
	WebhookURLEnv   string   `json:"webhook_url_env,omitempty"`
	WebhookURLFile  string   `json:"webhook_url_file,omitempty"`
	BotTokenEnv     string   `json:"bot_token_env,omitempty"`
	BotTokenFile    string   `json:"bot_token_file,omitempty"`
	AccessTokenEnv  string   `json:"access_token_env,omitempty"`
	AccessTokenFile string   `json:"access_token_file,omitempty"`
	ChatID          string   `json:"chat_id,omitempty"`
	LinkURL         string   `json:"link_url,omitempty"`
	Command         []string `json:"command,omitempty"`
}

// Notifier 는 작업 상태 변화 이벤트를 외부 알림 채널로 보낸다.
type Notifier interface {
	Notify(ctx context.Context, ev Event) error
}

// Factory 는 설정으로 Notifier 를 생성한다. 후속 채널(#101)은 Register 로 등록한다.
type Factory func(cfg Config) (Notifier, error)

// Register 는 이름으로 알림 백엔드 팩토리를 등록한다.
func Register(name string, f Factory) {
	if name == "" || f == nil {
		return
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[name] = f
}

// Registered 는 등록된 알림 백엔드 이름 목록을 정렬해 돌려준다.
func Registered() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func lookupBackend(name string) (Factory, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	f, ok := registry[name]
	return f, ok
}

// IsValidState 는 알림 대상으로 허용된 작업 상태인지 알려 준다.
func IsValidState(state string) bool {
	switch state {
	case StateCompleted, StateFailed, StateInputRequired, StateSuspended, StateCoordinator:
		return true
	default:
		return false
	}
}

// Validate 는 Config 의 백엔드 이름, 상태 필터, 식별자 형식을 검사한다.
func (c Config) Validate() error {
	for _, st := range c.States {
		if !IsValidState(st) {
			return fmt.Errorf("허용되지 않은 상태 %q (completed|failed|input-required|suspended|coordinator 중 선택)", st)
		}
	}
	if c.Host != "" && (strings.HasPrefix(c.Host, "-") || !hostPattern.MatchString(c.Host)) {
		return fmt.Errorf("올바르지 않은 host 값: %q", c.Host)
	}
	if c.Source != "" && !sourcePattern.MatchString(c.Source) {
		return fmt.Errorf("올바르지 않은 source 값: %q", c.Source)
	}
	if c.DB != "" && !dbPattern.MatchString(c.DB) {
		return fmt.Errorf("올바르지 않은 db 값: %q", c.DB)
	}
	if c.Enabled || c.Backend != "" {
		name := c.backendName()
		if _, ok := lookupBackend(name); !ok {
			return fmt.Errorf("%w: %q", ErrUnknownBackend, name)
		}
		if err := validateBackendConfig(name, c); err != nil {
			return err
		}
	}
	return nil
}

// AllowsState 는 설정된 상태 필터가 state 를 통과시키는지 반환한다.
func (c Config) AllowsState(state string) bool {
	if !IsValidState(state) {
		return false
	}
	if len(c.States) == 0 {
		return true
	}
	return slices.Contains(c.States, state)
}

func (c Config) backendName() string {
	if c.Backend != "" {
		return c.Backend
	}
	return DefaultBackend
}

// New 는 Config 에 맞는 Notifier 를 만든다. Enabled 가 false 면 (nil, nil) 을 돌려준다.
func New(cfg Config) (Notifier, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, nil
	}
	name := cfg.backendName()
	f, ok := lookupBackend(name)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownBackend, name)
	}
	return f(cfg)
}

// Deliver 는 알림을 최대 2회(초기 1회 + 실패 시 1회 재시도) 전송한다.
func Deliver(ctx context.Context, n Notifier, ev Event, retryDelay, attemptTimeout time.Duration) error {
	if n == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if attemptTimeout <= 0 {
		attemptTimeout = DefaultTimeout
	}
	err := runAttempt(ctx, n, ev, attemptTimeout)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if retryDelay > 0 {
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("notify 재시도 대기 중 취소: %w", ctx.Err())
		case <-timer.C:
		}
	}
	if retryErr := runAttempt(ctx, n, ev, attemptTimeout); retryErr != nil {
		return fmt.Errorf("notify 재시도 실패: %w", retryErr)
	}
	return nil
}

func runAttempt(ctx context.Context, n Notifier, ev Event, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return n.Notify(actx, ev)
}

// ResolveProject 는 cwd 의 git-common-dir 부모 폴더명을 프로젝트명으로 돌려준다.
// worktree 나 하위 폴더에서도 본 저장소 이름으로 수렴하며, git 밖이면 cwd 폴더명을 쓴다.
func ResolveProject(ctx context.Context, cwd string) string {
	if cwd == "" {
		return "unknown"
	}
	gctx, cancel := context.WithTimeout(ctx, gitResolveTimeout)
	defer cancel()
	out, err := exec.CommandContext(gctx, "git", "-C", cwd, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err == nil {
		if common := strings.TrimSpace(string(out)); common != "" {
			if filepath.Base(common) == ".git" {
				if proj := filepath.Base(filepath.Dir(common)); proj != "" && proj != "." && proj != string(filepath.Separator) {
					return proj
				}
			}
			if proj := strings.TrimSuffix(filepath.Base(common), ".git"); proj != "" && proj != "." && proj != string(filepath.Separator) {
				return proj
			}
		}
	}
	if base := filepath.Base(filepath.Clean(cwd)); base != "" && base != "." && base != string(filepath.Separator) {
		return base
	}
	return "unknown"
}

// Summarize 는 줄바꿈·연속 공백을 한 줄로 정리하고 maxRunes 글자 이내로 자른다.
func Summarize(text string, maxRunes int) string {
	compact := strings.Join(strings.Fields(text), " ")
	if maxRunes <= 0 {
		return compact
	}
	runes := []rune(compact)
	if len(runes) <= maxRunes {
		return compact
	}
	return string(runes[:maxRunes]) + "…"
}

// FormatMessage 는 이벤트를 notify_queue 전송용 한 줄 메시지로 조립한다.
func FormatMessage(ev Event) string {
	proj := ev.Project
	if proj == "" {
		proj = "unknown"
	}
	parts := []string{ev.State}
	if ev.Agent != "" {
		parts = append(parts, ev.Agent)
	}
	if ev.TaskID != "" {
		parts = append(parts, ev.TaskID)
	}
	if ev.Duration > 0 {
		parts = append(parts, formatDuration(ev.Duration))
	}
	head := fmt.Sprintf("[%s] %s", proj, strings.Join(parts, " | "))
	if summary := Summarize(ev.Summary, DefaultSummaryLimit); summary != "" {
		return head + " — " + summary
	}
	return head
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}
