package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const commandOutputLimit = 8 << 10

func init() {
	Register(BackendCommand, NewCommandNotifier)
}

type commandPayload struct {
	Message         string  `json:"message"`
	TaskID          string  `json:"task_id,omitempty"`
	Agent           string  `json:"agent,omitempty"`
	State           string  `json:"state"`
	Cwd             string  `json:"cwd,omitempty"`
	Project         string  `json:"project,omitempty"`
	Summary         string  `json:"summary,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
}

// CommandNotifier 는 이벤트 JSON 을 stdin 으로, 메타데이터를 DOK3_NOTIFY_* 환경변수로 넘겨 로컬 명령을 실행한다.
type CommandNotifier struct {
	Command []string
}

// NewCommandNotifier 는 command 알림 백엔드를 만든다.
func NewCommandNotifier(cfg Config) (Notifier, error) {
	if err := validateBackendConfig(BackendCommand, cfg); err != nil {
		return nil, err
	}
	return &CommandNotifier{Command: slices.Clone(cfg.Command)}, nil
}

// Notify 는 셸을 거치지 않고 command[0] 과 나머지 인자를 실행하며 stdin 으로 이벤트 JSON 을 전달한다.
func (n *CommandNotifier) Notify(ctx context.Context, ev Event) error {
	if len(n.Command) == 0 {
		return fmt.Errorf("command notify 명령이 비어 있습니다")
	}
	if ev.Project == "" && ev.Cwd != "" {
		ev.Project = ResolveProject(ctx, ev.Cwd)
	}
	message := FormatMessage(ev)
	payload, err := json.Marshal(commandPayload{
		Message:         message,
		TaskID:          ev.TaskID,
		Agent:           ev.Agent,
		State:           ev.State,
		Cwd:             ev.Cwd,
		Project:         ev.Project,
		Summary:         ev.Summary,
		DurationSeconds: ev.Duration.Seconds(),
	})
	if err != nil {
		return fmt.Errorf("command notify payload 생성 실패: %w", err)
	}
	cmd := exec.CommandContext(ctx, n.Command[0], n.Command[1:]...)
	cmd.Stdin = bytes.NewReader(append(payload, '\n'))
	cmd.Env = append(os.Environ(), eventEnv(ev, message)...)
	cmd.WaitDelay = 2 * time.Second
	var output limitedBuffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err = cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("command notify 취소: %w", ctxErr)
	}
	if err != nil {
		if detail := strings.TrimSpace(output.String()); detail != "" {
			return fmt.Errorf("command notify 실행 실패(%s): %w: %s", n.Command[0], err, detail)
		}
		return fmt.Errorf("command notify 실행 실패(%s): %w", n.Command[0], err)
	}
	return nil
}

func eventEnv(ev Event, message string) []string {
	return []string{
		"DOK3_NOTIFY_MESSAGE=" + cleanEnvValue(message),
		"DOK3_NOTIFY_TASK_ID=" + cleanEnvValue(ev.TaskID),
		"DOK3_NOTIFY_AGENT=" + cleanEnvValue(ev.Agent),
		"DOK3_NOTIFY_STATE=" + cleanEnvValue(ev.State),
		"DOK3_NOTIFY_CWD=" + cleanEnvValue(ev.Cwd),
		"DOK3_NOTIFY_PROJECT=" + cleanEnvValue(ev.Project),
		"DOK3_NOTIFY_SUMMARY=" + cleanEnvValue(ev.Summary),
		"DOK3_NOTIFY_DURATION_SECONDS=" + strconv.FormatFloat(ev.Duration.Seconds(), 'f', -1, 64),
	}
}

func cleanEnvValue(value string) string {
	return strings.ReplaceAll(value, "\x00", "")
}

type limitedBuffer struct {
	bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	remaining := commandOutputLimit - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.Buffer.Write(p)
	}
	return original, nil
}
