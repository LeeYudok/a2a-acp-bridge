package notify

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQueueNotifierFakeSSHAndInjectionSafety(t *testing.T) {
	dir := t.TempDir()
	pwned := filepath.Join(dir, "pwned")
	sshArgsFile := filepath.Join(dir, "ssh_args.json")
	psqlLogFile := filepath.Join(dir, "psql_log.json")
	almEnv := filepath.Join(dir, "alm.env")
	pgEnv := filepath.Join(dir, "pg.env")

	if err := os.WriteFile(pgEnv, []byte("PG_HOST=127.0.0.1\nPG_PORT=5432\nPG_USER=bot\nPG_PASSWORD=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(almEnv, []byte("DISCORD_WEBHOOK_URL_DOK3ORCHESTRATOR=https://example.invalid/hook\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 가짜 psql: 인자·stdin·환경을 기록하고 실제 DB에는 붙지 않는다.
	fakePsql := filepath.Join(dir, "psql")
	psqlScript := `#!/usr/bin/env python3
import json, os, sys
with open(os.environ["FAKE_PSQL_LOG"], "w", encoding="utf-8") as f:
    json.dump({
        "args": sys.argv[1:],
        "stdin": sys.stdin.read(),
        "pg_password": os.environ.get("PGPASSWORD", ""),
    }, f)
`
	if err := os.WriteFile(fakePsql, []byte(psqlScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// 가짜 ssh: ssh 인자를 기록한 뒤 원격 명령 문자열을 로컬 sh 로 실행해 인젝션 회피와 psql 전달을 검증한다.
	fakeSSH := filepath.Join(dir, "ssh")
	sshScript := `#!/usr/bin/env python3
import json, os, subprocess, sys
with open(os.environ["FAKE_SSH_ARGS"], "w", encoding="utf-8") as f:
    json.dump(sys.argv[1:], f)
remote_cmd = sys.argv[-1]
rc = subprocess.call(["/bin/sh", "-c", remote_cmd])
sys.exit(rc)
`
	if err := os.WriteFile(fakeSSH, []byte(sshScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SSH_ARGS", sshArgsFile)
	t.Setenv("FAKE_PSQL_LOG", psqlLogFile)

	q := &QueueNotifier{
		Host:    "pig",
		Source:  "dok3orchestrator",
		DB:      "doksamlabs",
		EnvFile: pgEnv,
		SSHBin:  fakeSSH,
	}

	t.Run("project channel and injection payload", func(t *testing.T) {
		payload := "완료'; DROP TABLE notify_queue; -- $(touch " + pwned + ") `touch " + pwned + "` \"$PG_PASSWORD\" \\ 'quote'"
		ev := Event{
			TaskID:   "task-93",
			Agent:    "codex",
			State:    StateCompleted,
			Project:  "dok3orchestrator",
			Summary:  payload,
			Duration: 65 * time.Second,
		}
		if err := q.Notify(context.Background(), ev); err != nil {
			t.Fatalf("Notify 실패: %v", err)
		}
		if _, err := os.Stat(pwned); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("셸 인젝션이 실행됨: %s 존재", pwned)
		}
		sshArgs := readJSONStringSlice(t, sshArgsFile)
		if len(sshArgs) != 6 || sshArgs[0] != "-o" || sshArgs[1] != "ConnectTimeout=8" || sshArgs[2] != "-o" || sshArgs[3] != "BatchMode=yes" || sshArgs[4] != "pig" {
			t.Fatalf("ssh 인자 불일치: %#v", sshArgs)
		}
		var psqlRec struct {
			Args       []string `json:"args"`
			Stdin      string   `json:"stdin"`
			PGPassword string   `json:"pg_password"`
		}
		readJSON(t, psqlLogFile, &psqlRec)
		wantSQL := "INSERT INTO notify_queue(message,source,channel) VALUES (:'m',:'src',:'ch')\n"
		if psqlRec.Stdin != wantSQL {
			t.Errorf("SQL = %q, 원하는 값 %q", psqlRec.Stdin, wantSQL)
		}
		if psqlRec.PGPassword != "secret" {
			t.Errorf("PGPASSWORD = %q, 원하는 값 secret", psqlRec.PGPassword)
		}
		wantMsg := FormatMessage(ev)
		assertPsqlSet(t, psqlRec.Args, "m", wantMsg)
		assertPsqlSet(t, psqlRec.Args, "src", "dok3orchestrator")
		assertPsqlSet(t, psqlRec.Args, "ch", "discord:dok3orchestrator")
	})

	t.Run("invalid project name falls back to discord and blocks project injection", func(t *testing.T) {
		for _, proj := range []string{
			"bad'proj$(touch " + pwned + ");rm -rf /",
			"Dok3",
			"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", // 33 chars
		} {
			ev := Event{
				TaskID:  "task-94",
				Agent:   "agy",
				State:   StateFailed,
				Project: proj,
				Summary: "실패 테스트",
			}
			if err := q.Notify(context.Background(), ev); err != nil {
				t.Fatalf("Notify(%q) 실패: %v", proj, err)
			}
			if _, err := os.Stat(pwned); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("프로젝트명 인젝션이 실행됨: %s 존재", pwned)
			}
			var psqlRec struct {
				Args []string `json:"args"`
			}
			readJSON(t, psqlLogFile, &psqlRec)
			assertPsqlSet(t, psqlRec.Args, "ch", "discord")
		}
	})
}

func readJSON(t *testing.T, path string, dst any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s 읽기 실패: %v", path, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("%s 파싱 실패: %v", path, err)
	}
}

func readJSONStringSlice(t *testing.T, path string) []string {
	t.Helper()
	var out []string
	readJSON(t, path, &out)
	return out
}

func assertPsqlSet(t *testing.T, args []string, key, want string) {
	t.Helper()
	prefix := key + "="
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--set" && strings.HasPrefix(args[i+1], prefix) {
			if got := strings.TrimPrefix(args[i+1], prefix); got != want {
				t.Errorf("psql --set %s = %q, 원하는 값 %q", key, got, want)
			}
			return
		}
	}
	t.Errorf("psql 인자에 --set %s=... 가 없음: %#v", key, args)
}
