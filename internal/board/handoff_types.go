package board

import (
	"errors"
	"slices"
)

// Metric observability states (#106).
const (
	MetricKnown   = "known"
	MetricUnknown = "unknown"
)

// Preemptive handoff lifecycle states (#106).
const (
	HandoffPreparing   = "preparing"
	HandoffOffered     = "offered"
	HandoffAccepted    = "accepted"
	HandoffCompleted   = "completed"
	HandoffNoCandidate = "no_candidate"
)

var (
	// ErrHandoffDuplicate is returned when a handoff for this sender already completed or moved on.
	ErrHandoffDuplicate = errors.New("이미 인계가 완료되었거나 다른 담당자로 넘어간 작업임")
	// ErrHandoffStale is returned when an offer or acceptance references an outdated handoff or candidate.
	ErrHandoffStale = errors.New("만료되었거나 현재 대상과 일치하지 않는 인계 요청임")
	// ErrHandoffClosed is returned when mutating a completed or terminated handoff.
	ErrHandoffClosed = errors.New("이미 종료된 인계임")
	// ErrNoHandoff is returned when no handoff record exists on the task.
	ErrNoHandoff = errors.New("저장된 인계 기록이 없음")
)

// UsageMetrics records observable context window and account quota metrics.
type UsageMetrics struct {
	ContextStatus           string   `json:"context_status"`
	ContextUsedTokens       int64    `json:"context_used_tokens,omitempty"`
	ContextWindowTokens     int64    `json:"context_window_tokens,omitempty"`
	ContextUsedPercent      *float64 `json:"context_used_percent,omitempty"`
	ContextRemainingPercent *float64 `json:"context_remaining_percent,omitempty"`
	AccountStatus           string   `json:"account_status"`
	AccountUsedPercent      *float64 `json:"account_used_percent,omitempty"`
	AccountResetsAt         float64  `json:"account_resets_at,omitempty"`
	Source                  string   `json:"source,omitempty"`
	ObservedAt              float64  `json:"observed_at,omitempty"`
}

// HandoffAttempt tracks delivery and acceptance for one candidate agent.
type HandoffAttempt struct {
	Candidate string  `json:"candidate"`
	MessageID string  `json:"message_id,omitempty"`
	Delivered bool    `json:"delivered"`
	Accepted  bool    `json:"accepted"`
	Reason    string  `json:"reason,omitempty"`
	At        float64 `json:"at"`
}

// HandoffRecord stores the durable handoff snapshot and transfer state (#106).
type HandoffRecord struct {
	ID                   string           `json:"id"`
	TaskID               string           `json:"task_id"`
	FromAgent            string           `json:"from_agent"`
	OfferedTo            string           `json:"offered_to,omitempty"`
	ToAgent              string           `json:"to_agent,omitempty"`
	Status               string           `json:"status"`
	TriggerMetric        string           `json:"trigger_metric"`
	TriggerReason        string           `json:"trigger_reason"`
	Usage                *UsageMetrics    `json:"usage,omitempty"`
	Issue                string           `json:"issue,omitempty"`
	Completed            string           `json:"completed,omitempty"`
	Remaining            string           `json:"remaining,omitempty"`
	Branch               string           `json:"branch,omitempty"`
	Commit               string           `json:"commit,omitempty"`
	CheckpointCommit     string           `json:"checkpoint_commit,omitempty"`
	CheckpointRef        string           `json:"checkpoint_ref,omitempty"`
	PR                   string           `json:"pr,omitempty"`
	VerifyResult         string           `json:"verify_result,omitempty"`
	NextCommand          string           `json:"next_command,omitempty"`
	Evidence             []string         `json:"evidence,omitempty"`
	Unverified           []string         `json:"unverified,omitempty"`
	NoteFile             string           `json:"note_file,omitempty"`
	NoteCaptured         bool             `json:"note_captured,omitempty"`
	Attempts             []HandoffAttempt `json:"attempts,omitempty"`
	SkippedCandidates    []string         `json:"skipped_candidates,omitempty"`
	WasCoordinator       bool             `json:"was_coordinator,omitempty"`
	ExpectedTerm         uint64           `json:"expected_term,omitempty"`
	LeaseHandedOff       bool             `json:"lease_handed_off,omitempty"`
	ConfirmedLeader      string           `json:"confirmed_leader,omitempty"`
	ConfirmedTerm        uint64           `json:"confirmed_term,omitempty"`
	LeaseError           string           `json:"lease_error,omitempty"`
	NotifiedParticipants []string         `json:"notified_participants,omitempty"`
	CreatedAt            float64          `json:"created_at"`
	UpdatedAt            float64          `json:"updated_at"`
}

func isActiveHandoffStatus(status string) bool {
	return status == HandoffPreparing || status == HandoffOffered || status == HandoffAccepted
}

func cloneHandoff(in HandoffRecord) HandoffRecord {
	out := in
	out.Usage = cloneUsage(in.Usage)
	out.Evidence = slices.Clone(in.Evidence)
	out.Unverified = slices.Clone(in.Unverified)
	out.Attempts = slices.Clone(in.Attempts)
	out.SkippedCandidates = slices.Clone(in.SkippedCandidates)
	out.NotifiedParticipants = slices.Clone(in.NotifiedParticipants)
	return out
}

func cloneUsage(in *UsageMetrics) *UsageMetrics {
	if in == nil {
		return nil
	}
	out := *in
	if in.ContextUsedPercent != nil {
		v := *in.ContextUsedPercent
		out.ContextUsedPercent = &v
	}
	if in.ContextRemainingPercent != nil {
		v := *in.ContextRemainingPercent
		out.ContextRemainingPercent = &v
	}
	if in.AccountUsedPercent != nil {
		v := *in.AccountUsedPercent
		out.AccountUsedPercent = &v
	}
	return &out
}
