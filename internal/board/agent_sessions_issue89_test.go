package board

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init 실패: %v (%s)", err, out)
	}
	return dir
}

func TestRegisterAgentSessionNameHeartbeatAndOwnerCheck(t *testing.T) {
	b := newTestBoard(t)
	ctx := context.Background()

	first, err := b.RegisterAgentSessionInputContext(ctx, AgentSessionInput{
		Agent: "claude", Name: "frontend", Workspace: "/work/external-app",
	})
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	if first.Name != "frontend" || first.LastSeenAt <= 0 || first.CreatedAt <= 0 {
		t.Fatalf("등록 필드 불일치: %+v", first)
	}

	// 같은 작업 폴더라도 이름이 다르면 별도 창으로 등록된다.
	second, err := b.RegisterAgentSessionInputContext(ctx, AgentSessionInput{
		Agent: "claude", Name: "backend", Workspace: "/work/external-app",
	})
	if err != nil {
		t.Fatalf("두 번째 창 등록 실패: %v", err)
	}
	if second.SessionID == first.SessionID {
		t.Fatal("이름이 다른 창이 같은 세션 ID를 재사용함")
	}

	// 다른 에이전트가 기존 세션 ID를 덮어쓰려 하면 거절한다.
	_, err = b.RegisterAgentSessionInputContext(ctx, AgentSessionInput{
		SessionID: first.SessionID, Agent: "agy", Workspace: "/work/external-app",
	})
	if !errors.Is(err, ErrAgentSessionOwnerMismatch) {
		t.Fatalf("소유자 불일치 에러 = %v, 원하는 값 ErrAgentSessionOwnerMismatch", err)
	}
}

func TestListAgentSessionsFilteredAliveAndGitToplevel(t *testing.T) {
	b := newTestBoard(t)
	ctx := context.Background()
	repoA := initTestGitRepo(t)
	subA1 := filepath.Join(repoA, "apps", "web")
	subA2 := filepath.Join(repoA, "packages", "core")
	if err := os.MkdirAll(subA1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subA2, 0o755); err != nil {
		t.Fatal(err)
	}
	repoB := initTestGitRepo(t)

	sessA, err := b.RegisterAgentSessionInputContext(ctx, AgentSessionInput{
		Agent: "agy", Name: "external-app-agy", Workspace: subA1,
	})
	if err != nil {
		t.Fatalf("repoA 세션 등록 실패: %v", err)
	}
	if sessA.RepoRoot == "" {
		t.Fatalf("git 레포 루트가 기록되지 않았습니다: %+v", sessA)
	}
	if _, err := b.RegisterAgentSessionInputContext(ctx, AgentSessionInput{
		Agent: "claude", Name: "other-repo", Workspace: repoB,
	}); err != nil {
		t.Fatalf("repoB 세션 등록 실패: %v", err)
	}
	stale, err := b.RegisterAgentSessionInputContext(ctx, AgentSessionInput{
		Agent: "codex", Name: "stale", Workspace: repoA,
	})
	if err != nil {
		t.Fatalf("stale 세션 등록 실패: %v", err)
	}

	// stale 세션의 heartbeat 를 과거(10분 전)로 되돌린다.
	err = b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for i := range st.AgentSessions {
			if st.AgentSessions[i].SessionID == stale.SessionID {
				st.AgentSessions[i].LastSeenAt = nowSeconds() - 600
				st.AgentSessions[i].UpdatedAt = st.AgentSessions[i].LastSeenAt
			}
		}
		return b.save(st)
	})
	if err != nil {
		t.Fatalf("stale 시간 조정 실패: %v", err)
	}

	// 다른 하위 디렉터리(subA2)로 조회해도 같은 git toplevel 인 sessA 만 살아 있는 세션으로 나온다.
	got, err := b.ListAgentSessionsFiltered(AgentSessionFilter{
		AliveOnly: true, Cwd: subA2, Now: time.Now(), TTL: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("ListAgentSessionsFiltered 실패: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != sessA.SessionID {
		t.Fatalf("alive + git toplevel 결과 = %+v, 원하는 세션 %s", got, sessA.SessionID)
	}
}

func TestReceiveInboxForSessionAndFinishOwnedJobToSession(t *testing.T) {
	b := newTestBoard(t)
	s1, err := b.RegisterAgentSession("", "claude", "/repo/a")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := b.RegisterAgentSession("", "claude", "/repo/b")
	if err != nil {
		t.Fatal(err)
	}

	// s1 이 위임한 작업 기록(CreatorSession=s1.SessionID)
	msg, err := b.StartDelegation("claude", "agy", "작업", "", map[string]string{"agy": "agy"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.UpdateTaskJob(msg.TaskID, &TaskJob{
		Agent: "agy", Prompt: "작업", Cwd: "/repo/a", Resume: ResumeSession, Phase: JobRunning, MaxAttempts: 1, Runner: "r1",
	}, func(task *Task) error {
		task.CreatorSession = s1.SessionID
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.FinishOwnedJob(msg.TaskID, "r1", "agy", "claude", "완료 결과", "completed", "acp-1", nil); err != nil {
		t.Fatalf("FinishOwnedJob 실패: %v", err)
	}
	// 종류 전체 앞 메시지도 하나 추가한다.
	if _, err := b.SendMessage("codex", "claude", "종류 전체 공지", "sync", ""); err != nil {
		t.Fatal(err)
	}

	in1, err := b.ReceiveInboxForSession("claude", s1.SessionID, true, false, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(in1.Messages) != 2 || in1.Messages[0].ToSession != s1.SessionID || in1.Messages[1].Content != "종류 전체 공지" {
		t.Fatalf("s1 수신함 = %+v, 완료 reply(to_session=s1) + 종류 전체 공지가 필요", in1.Messages)
	}
	in2, err := b.ReceiveInboxForSession("claude", s2.SessionID, true, false, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(in2.Messages) != 1 || in2.Messages[0].Content != "종류 전체 공지" {
		t.Fatalf("s2 수신함 = %+v, s1 완료 reply 를 받으면 안 됩니다", in2.Messages)
	}
}
