package notify

import (
	"context"
	"encoding/base64"
	"fmt"
	"os/exec"
	"strings"
)

const (
	defaultQueueHost   = "pig"
	defaultQueueSource = "dok3orchestrator"
	defaultQueueDB     = "doksamlabs"
	defaultQueueEnv    = "~/workspace/.env"
	defaultAlmEnv      = "/data/opt/podman/alm-server/app/.env"
)

func init() {
	Register(DefaultBackend, NewQueueNotifier)
}

// QueueNotifier 는 ~/.claude/hooks/notify-stop.sh 와 같은 방식으로
// ssh 경유 pig PG(doksamlabs.public.notify_queue)에 알림을 insert 한다.
type QueueNotifier struct {
	Host    string
	Source  string
	DB      string
	EnvFile string
	AlmEnv  string
	SSHBin  string
}

// NewQueueNotifier 는 notify_queue 백엔드를 생성한다.
func NewQueueNotifier(cfg Config) (Notifier, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &QueueNotifier{
		Host:    orDefault(cfg.Host, defaultQueueHost),
		Source:  orDefault(cfg.Source, defaultQueueSource),
		DB:      orDefault(cfg.DB, defaultQueueDB),
		EnvFile: defaultQueueEnv,
		AlmEnv:  defaultAlmEnv,
		SSHBin:  "ssh",
	}, nil
}

// Notify 는 ssh 로 원격 psql INSERT 를 실행한다. 메시지·소스는 base64 와 psql 바인딩으로 인젝션을 막는다.
func (q *QueueNotifier) Notify(ctx context.Context, ev Event) error {
	if ev.Project == "" {
		ev.Project = ResolveProject(ctx, ev.Cwd)
	}
	host := orDefault(q.Host, defaultQueueHost)
	if strings.HasPrefix(host, "-") || !hostPattern.MatchString(host) {
		return fmt.Errorf("올바르지 않은 ssh host: %q", host)
	}
	sshBin := orDefault(q.SSHBin, "ssh")
	script := q.BuildRemoteScript(ev)
	cmd := exec.CommandContext(ctx, sshBin, "-o", "ConnectTimeout=8", "-o", "BatchMode=yes", host, script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("ssh notify_queue 실행 실패(%s): %w: %s", host, err, detail)
		}
		return fmt.Errorf("ssh notify_queue 실행 실패(%s): %w", host, err)
	}
	return nil
}

// BuildRemoteScript 는 원격 호스트에서 실행할 셸 명령 문자열을 만든다.
func (q *QueueNotifier) BuildRemoteScript(ev Event) string {
	msg := FormatMessage(ev)
	msgB64 := base64.StdEncoding.EncodeToString([]byte(msg))
	srcB64 := base64.StdEncoding.EncodeToString([]byte(orDefault(q.Source, defaultQueueSource)))
	db := orDefault(q.DB, defaultQueueDB)

	chanName := SanitizeChannelName(ev.Project)
	chExpr := "ch='discord'"
	if chanName != "" {
		envKey := EnvKeyForChannel(chanName)
		almEnv := shellQuote(orDefault(q.AlmEnv, defaultAlmEnv))
		chExpr = fmt.Sprintf(
			"if grep -qE '^%s=.+' %s 2>/dev/null; then ch='discord:%s'; else ch='discord'; fi",
			envKey, almEnv, chanName,
		)
	}

	envExpr := envLoadExpr(orDefault(q.EnvFile, defaultQueueEnv))
	return fmt.Sprintf(
		"%s; %s; m=\"$(printf %%s '%s' | base64 -d)\"; src=\"$(printf %%s '%s' | base64 -d)\"; "+
			"printf \"INSERT INTO notify_queue(message,source,channel) VALUES (:'m',:'src',:'ch')\\n\" "+
			"| PGPASSWORD=\"$PG_PASSWORD\" psql -h \"$PG_HOST\" -p \"$PG_PORT\" -U \"$PG_USER\" -d %s "+
			"-v ON_ERROR_STOP=1 --set m=\"$m\" --set src=\"$src\" --set ch=\"$ch\"",
		envExpr, chExpr, msgB64, srcB64, shellQuote(db),
	)
}

// SanitizeChannelName 은 프로젝트명을 alm-server discord 채널 규칙([a-z0-9_-])으로 정규화한다.
func SanitizeChannelName(project string) string {
	var b strings.Builder
	hasAlnum := false
	for _, r := range project {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
			hasAlnum = true
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			hasAlnum = true
		case r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if !hasAlnum {
		return ""
	}
	return b.String()
}

// EnvKeyForChannel 은 정규화된 채널명에 대응하는 alm-server 웹훅 환경변수 이름을 돌려준다.
func EnvKeyForChannel(chanName string) string {
	return "DISCORD_WEBHOOK_URL_" + strings.ToUpper(strings.ReplaceAll(chanName, "-", "_"))
}

func envLoadExpr(envFile string) string {
	if envFile == defaultQueueEnv {
		return `set -a; . "$HOME/workspace/.env" 2>/dev/null; set +a`
	}
	return fmt.Sprintf("set -a; . %s 2>/dev/null; set +a", shellQuote(envFile))
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func orDefault(v, def string) string {
	if v != "" {
		return v
	}
	return def
}
