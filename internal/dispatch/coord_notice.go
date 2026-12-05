package dispatch

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// ErrNotCoordinatorCapable 은 coordinator_capable 이 false 인 에이전트로 force 없이 지휘권을 넘기려 할 때 반환한다(#103).
var ErrNotCoordinatorCapable = errors.New("에이전트 카드의 coordinator_capable 이 false 임")

// checkCoordinatorCapable 은 지휘권 대상 카드의 coordinator_capable 을 검사한다(#103).
// false 인 카드는 운영자가 force=true 와 reason 을 명시했을 때만 우회를 허용한다.
func checkCoordinatorCapable(action, target string, force bool, reason string) (bool, error) {
	if card, ok := agents.Find(target); ok && card.CoordinatorCapable {
		return false, nil
	}
	if !force {
		return false, fmt.Errorf("a2a_coordinator_lease %s: %q 의 coordinator_capable 이 false 입니다 (force=true 와 reason 필요): %w", action, target, ErrNotCoordinatorCapable)
	}
	if strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("a2a_coordinator_lease %s: coordinator_capable=false 대상 %q 강제 지정에는 사유(reason)가 필요합니다: %w", action, target, board.ErrReasonRequired)
	}
	return true, nil
}

// resolveActiveAgents 는 active_agents 가 비어 있으면 실행 가능한 카드 전체로 채우고,
// 일부만 지정했으면 빠진 실행 가능 에이전트 경고를 돌려준다(#103).
func resolveActiveAgents(requested []string, target string) ([]string, []string) {
	execIDs := agents.ExecutableIDs()
	if len(requested) == 0 {
		return execIDs, nil
	}
	missing := missingExecutableAgents(requested, target)
	if len(missing) == 0 {
		return requested, nil
	}
	warn := fmt.Sprintf("active_agents에 실행 가능한 에이전트가 빠졌습니다: %s", strings.Join(missing, ", "))
	return requested, []string{warn}
}

func missingExecutableAgents(active []string, extraInclude ...string) []string {
	execIDs := agents.ExecutableIDs()
	if len(execIDs) == 0 {
		return nil
	}
	present := make(map[string]bool, len(active)+len(extraInclude))
	for _, id := range active {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			present[trimmed] = true
		}
	}
	for _, id := range extraInclude {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			present[trimmed] = true
		}
	}
	var missing []string
	for _, id := range execIDs {
		if !present[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

// prepareTurnPrompt 는 작업 턴 프롬프트에 완료 계약·현재 지휘자 정보·자율 실행·보고 계약을 덧붙인다(#67·#98·#103·#114).
func (d *Dispatcher) prepareTurnPrompt(basePrompt string, job board.TaskJob, from string) string {
	prompt := basePrompt
	if job.UntilDone {
		prompt = withDoneContract(prompt)
	}
	var lease *board.CoordinatorLease
	if d.Board != nil {
		lease, _ = d.Board.GetCoordinator()
	}
	prompt = withCoordinatorInfo(prompt, lease, from, time.Now())
	return withContractAppendix(prompt, job.Verify)
}

// withCoordinatorInfo 는 위임 프롬프트에 현재 지휘자와 결과 보고 대상을 덧붙인다(#103).
func withCoordinatorInfo(prompt string, lease *board.CoordinatorLease, from string, now time.Time) string {
	reporter := strings.TrimSpace(from)
	if reporter == "" {
		reporter = agents.User
	}
	var line string
	switch board.CoordinatorStatus(lease, now) {
	case "active":
		line = fmt.Sprintf("현재 지휘자: %s (term %d, 기한 %s), 결과 보고 대상: %s",
			lease.Leader, lease.Term, formatLeaseTime(lease.LeaseUntil), reporter)
	case "expired":
		line = fmt.Sprintf("현재 지휘자: 없음 (만료: %s, term %d, 기한 %s), 결과 보고 대상: %s",
			lease.Leader, lease.Term, formatLeaseTime(lease.LeaseUntil), reporter)
	case "handed_off":
		line = fmt.Sprintf("현재 지휘자: 없음 (개방 이양: %s, term %d), 결과 보고 대상: %s",
			lease.Leader, lease.Term, reporter)
	default:
		line = fmt.Sprintf("현재 지휘자: 없음 (vacant), 결과 보고 대상: %s", reporter)
	}
	return prompt + "\n\n---\n지휘 정보(#103): " + line + "\n지휘자 확인: `dok3orchestrator coord status` (단일 출처: coord.json)"
}

// announceCoordinatorChange 는 지휘권 변경(claim·handoff·expired)을 등록된 모든 에이전트 받은편지함에
// sync 공지로 남기고 #93 알림 훅으로도 보낸다(#103).
func (d *Dispatcher) announceCoordinatorChange(kind, actor string, lease board.CoordinatorLease) {
	if d.Board == nil {
		return
	}
	from := strings.TrimSpace(actor)
	if from == "" {
		from = lease.Leader
	}
	if from == "" {
		from = agents.User
	}
	notice := formatCoordinatorNotice(kind, from, lease)
	recipients := coordinatorRecipients(lease)
	if _, err := d.Board.BroadcastSync(from, recipients, notice); err != nil {
		log.Printf("dok3orchestrator coordinator sync broadcast failed (%s term=%d): %v", kind, lease.Term, err)
	}
	d.notifyCoordinator(lease.Leader, lease.Term, notice)
}

// checkCoordinatorExpiry 는 리스가 만료됐고 아직 공지하지 않았으면 1회만 만료 공지와 알림을 보낸다(#103).
func (d *Dispatcher) checkCoordinatorExpiry(now time.Time) {
	if d.Board == nil {
		return
	}
	expired, marked, err := d.Board.MarkCoordinatorExpiredNotified(now)
	if err != nil || !marked || expired == nil {
		return
	}
	d.announceCoordinatorChange("expired", expired.Leader, *expired)
}

func coordinatorRecipients(lease board.CoordinatorLease) []string {
	candidates := append(agents.IDs(), lease.ActiveAgents...)
	candidates = append(candidates, lease.Leader, lease.PreviousLeader)
	out := make([]string, 0, len(candidates))
	for _, id := range candidates {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || trimmed == agents.User || !agents.IsValidSlug(trimmed) || slices.Contains(out, trimmed) {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func formatCoordinatorNotice(kind, actor string, lease board.CoordinatorLease) string {
	var b strings.Builder
	switch kind {
	case "expired":
		fmt.Fprintf(&b, "[지휘권 만료] 이전 지휘자: %s (term %d, 만료 시각: %s). 새 지휘자는 `dok3orchestrator coord claim -expected-term %d` 로 승계하세요.",
			lease.Leader, lease.Term, formatLeaseTime(lease.LeaseUntil), lease.Term)
	case "handoff":
		if lease.HandedOffTo != "" {
			fmt.Fprintf(&b, "[지휘권 개방 이양] 이전 지휘자: %s (term %d, 상태: handed_off)", actor, lease.Term)
			if lease.Reason != "" {
				fmt.Fprintf(&b, ", 사유: %s", lease.Reason)
			}
			fmt.Fprintf(&b, ". 새 지휘자는 `dok3orchestrator coord claim -expected-term %d` 로 승계하세요.", lease.Term)
		} else {
			fmt.Fprintf(&b, "[지휘권 이양] 현재 지휘자: %s (term %d, 기한 %s, 이전: %s)",
				lease.Leader, lease.Term, formatLeaseTime(lease.LeaseUntil), actor)
			appendNoticeDetails(&b, lease)
		}
	default:
		fmt.Fprintf(&b, "[지휘권 공지] 현재 지휘자: %s (term %d, 기한 %s)",
			lease.Leader, lease.Term, formatLeaseTime(lease.LeaseUntil))
		if lease.PreviousLeader != "" {
			fmt.Fprintf(&b, ", 이전: %s", lease.PreviousLeader)
		}
		appendNoticeDetails(&b, lease)
	}
	return b.String()
}

func appendNoticeDetails(b *strings.Builder, lease board.CoordinatorLease) {
	if lease.CapableOverride {
		b.WriteString(" [coordinator_capable=false force 우회]")
	}
	if lease.Reason != "" {
		fmt.Fprintf(b, ", 사유: %s", lease.Reason)
	}
	if len(lease.ActiveAgents) > 0 {
		fmt.Fprintf(b, ", 참여: %s", strings.Join(lease.ActiveAgents, ","))
	}
	b.WriteString(". 확인: `dok3orchestrator coord status`")
}

func formatLeaseTime(sec float64) string {
	if sec <= 0 {
		return "미정"
	}
	whole := int64(sec)
	nanos := int64((sec - float64(whole)) * 1e9)
	return time.Unix(whole, nanos).UTC().Format(time.RFC3339)
}
