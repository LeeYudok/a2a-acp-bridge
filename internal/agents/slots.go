package agents

import (
	"fmt"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// FamilySlots 는 실제 등록된 카드 기준으로 한 계열의 남은 병렬 슬롯을 보여준다(#97).
type FamilySlots struct {
	Family    string   `json:"family"`
	Agents    []string `json:"agents"`
	Running   int      `json:"running"`
	Stale     int      `json:"stale,omitempty"`
	Max       *int     `json:"max,omitempty"`
	FreeSlots *int     `json:"free_slots"`
	Unlimited bool     `json:"unlimited,omitempty"`
}

// SlotSummary 는 전체와 실제 등록된 카드 계열별 여유 슬롯 요약이다(#97).
type SlotSummary struct {
	MaxTotal  *int          `json:"max_total,omitempty"`
	Running   int           `json:"running"`
	Stale     int           `json:"stale,omitempty"`
	FreeSlots *int          `json:"free_slots"`
	Unlimited bool          `json:"unlimited,omitempty"`
	Families  []FamilySlots `json:"families"`
}

// BuildSlotSummary 는 등록된 에이전트 카드 목록(cards)과 풀 상태(pool)로
// 실제 등록된 계열만의 여유 슬롯 요약을 만든다(#97).
func BuildSlotSummary(cards []Card, pool board.PoolStatus) SlotSummary {
	byFamily := map[string][]string{}
	for _, card := range cards {
		family := card.Family
		if family == "" {
			family = card.ID
		}
		byFamily[family] = append(byFamily[family], card.ID)
	}
	names := make([]string, 0, len(byFamily))
	for family := range byFamily {
		slices.Sort(byFamily[family])
		names = append(names, family)
	}
	slices.Sort(names)

	families := make([]FamilySlots, 0, len(names))
	for _, family := range names {
		entry := FamilySlots{
			Family:    family,
			Agents:    byFamily[family],
			FreeSlots: cloneIntPtr(pool.FreeSlots),
			Unlimited: pool.FreeSlots == nil,
		}
		if st, ok := pool.Families[family]; ok {
			entry.Running = st.Running
			entry.Stale = st.Stale
			entry.Max = cloneIntPtr(st.Max)
			entry.FreeSlots = cloneIntPtr(st.FreeSlots)
			entry.Unlimited = st.FreeSlots == nil
		}
		families = append(families, entry)
	}
	return SlotSummary{
		MaxTotal:  cloneIntPtr(pool.MaxTotal),
		Running:   pool.Running,
		Stale:     pool.Stale,
		FreeSlots: cloneIntPtr(pool.FreeSlots),
		Unlimited: pool.FreeSlots == nil,
		Families:  families,
	}
}

// FormatSummary 는 여유 슬롯 요약을 한 줄 문자열로 돌려준다.
func (s SlotSummary) FormatSummary() string {
	parts := []string{"전체=" + formatSlotCount(s.FreeSlots)}
	for _, f := range s.Families {
		parts = append(parts, fmt.Sprintf("%s=%s", f.Family, formatSlotCount(f.FreeSlots)))
	}
	return "현재 여유 슬롯: " + strings.Join(parts, ", ")
}

// Equal 은 두 슬롯 요약이 같은지 비교한다(watch 변동 감지용).
func (s SlotSummary) Equal(other SlotSummary) bool {
	if s.Running != other.Running || s.Stale != other.Stale || s.Unlimited != other.Unlimited ||
		!sameIntPtr(s.MaxTotal, other.MaxTotal) || !sameIntPtr(s.FreeSlots, other.FreeSlots) ||
		len(s.Families) != len(other.Families) {
		return false
	}
	for i := range s.Families {
		a, b := s.Families[i], other.Families[i]
		if a.Family != b.Family || a.Running != b.Running || a.Stale != b.Stale ||
			a.Unlimited != b.Unlimited || !sameIntPtr(a.Max, b.Max) || !sameIntPtr(a.FreeSlots, b.FreeSlots) ||
			!slices.Equal(a.Agents, b.Agents) {
			return false
		}
	}
	return true
}

func formatSlotCount(v *int) string {
	if v == nil {
		return "무제한"
	}
	return fmt.Sprintf("%d", *v)
}

func cloneIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	n := *v
	return &n
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
