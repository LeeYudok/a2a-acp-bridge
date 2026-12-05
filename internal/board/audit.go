package board

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const maxAuditFieldRunes = 160

// AuditEntry records a security-relevant action without credentials or message bodies(#107).
type AuditEntry struct {
	Timestamp string `json:"timestamp"`
	Event     string `json:"event"`
	Actor     string `json:"actor"`
	SessionID string `json:"session_id,omitempty"`
	Target    string `json:"target,omitempty"`
	Outcome   string `json:"outcome"`
	Term      uint64 `json:"term,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (b *Board) auditPath() string {
	return filepath.Join(filepath.Dir(b.path), "audit.jsonl")
}

// RecordAudit appends one sanitized audit event to audit.jsonl under an exclusive lock.
// Callers must never pass credentials, token digests, or message contents in any field.
func (b *Board) RecordAudit(entry AuditEntry) error {
	if b == nil {
		return nil
	}
	clean := sanitizeAuditEntry(entry)
	line, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("감사 기록 직렬화 실패: %w", err)
	}
	line = append(line, '\n')

	b.auditMu.Lock()
	defer b.auditMu.Unlock()

	unlock, err := lockFile(b.auditPath())
	if err != nil {
		return err
	}
	defer unlock()

	f, err := os.OpenFile(b.auditPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("감사 로그 열기 실패: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("감사 로그 쓰기 실패: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("감사 로그 닫기 실패: %w", err)
	}
	return nil
}

// ReadAudit returns up to limit recent audit entries (0 returns all).
func (b *Board) ReadAudit(limit int) ([]AuditEntry, error) {
	b.auditMu.Lock()
	defer b.auditMu.Unlock()

	unlock, err := lockFile(b.auditPath())
	if err != nil {
		return nil, err
	}
	defer unlock()

	f, err := os.Open(b.auditPath())
	if errors.Is(err, os.ErrNotExist) {
		return []AuditEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("감사 로그 읽기 실패: %w", err)
	}
	defer f.Close()

	out := []AuditEntry{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 8*1024), 256*1024)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("감사 로그 스캔 실패: %w", err)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func sanitizeAuditEntry(e AuditEntry) AuditEntry {
	if e.Timestamp == "" {
		e.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if e.Actor == "" {
		e.Actor = "anonymous"
	}
	if e.Outcome == "" {
		e.Outcome = "denied"
	}
	e.Event = sanitizeAuditText(e.Event, 64)
	e.Actor = sanitizeAuditText(e.Actor, 64)
	e.SessionID = sanitizeAuditText(e.SessionID, 128)
	e.Target = sanitizeAuditText(e.Target, 128)
	e.Outcome = sanitizeAuditText(e.Outcome, 32)
	e.Reason = sanitizeAuditText(e.Reason, maxAuditFieldRunes)
	return e
}

func sanitizeAuditText(value string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(value) {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
