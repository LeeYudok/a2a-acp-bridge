package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type coordState struct {
	Coordinator         *CoordinatorLease `json:"coordinator,omitempty"`
	ExpiredNotifiedTerm uint64            `json:"expired_notified_term,omitempty"`
}

func (b *Board) coordPath() string {
	return filepath.Join(filepath.Dir(b.path), "coord.json")
}

func (b *Board) withCoordLock(fn func() error) error {
	b.coordMu.Lock()
	defer b.coordMu.Unlock()

	unlock, err := lockFile(b.coordPath())
	if err != nil {
		return err
	}
	defer unlock()

	return fn()
}

func (b *Board) loadCoordState() (coordState, bool, error) {
	raw, err := os.ReadFile(b.coordPath())
	if errors.Is(err, os.ErrNotExist) {
		return coordState{}, false, nil
	}
	if err != nil {
		return coordState{}, false, fmt.Errorf("coord 파일 읽기 실패: %w", err)
	}
	if len(raw) == 0 {
		return coordState{}, true, nil
	}
	var st coordState
	if err := json.Unmarshal(raw, &st); err != nil {
		return coordState{}, true, fmt.Errorf("coord JSON 파싱 실패: %w", err)
	}
	st.Coordinator = cloneCoordinator(st.Coordinator)
	return st, true, nil
}

func (b *Board) loadCoordFile() (*CoordinatorLease, bool, error) {
	st, exists, err := b.loadCoordState()
	if err != nil || !exists {
		return nil, exists, err
	}
	return st.Coordinator, true, nil
}

func (b *Board) saveCoordFile(lease *CoordinatorLease) error {
	return b.saveCoordState(coordState{Coordinator: lease})
}

func (b *Board) saveCoordState(st coordState) error {
	copied := cloneCoordinator(st.Coordinator)
	if copied != nil {
		copied.Warnings = nil
	}
	return writeAtomicJSON(b.coordPath(), coordState{
		Coordinator:         copied,
		ExpiredNotifiedTerm: st.ExpiredNotifiedTerm,
	}, "coord")
}

// MarkCoordinatorExpiredNotified 는 만료된 현재 임기의 공지 기록을 원자적으로 1회 선점한다(#103).
// 아직 만료 공지를 보내지 않은 만료 리스면 true 와 해당 리스를 돌려준다.
func (b *Board) MarkCoordinatorExpiredNotified(now time.Time) (*CoordinatorLease, bool, error) {
	if err := b.ensureCoordMigrated(); err != nil {
		return nil, false, err
	}
	var expired *CoordinatorLease
	var marked bool
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil || st.Coordinator == nil {
			return err
		}
		if CoordinatorStatus(st.Coordinator, now) != "expired" || st.ExpiredNotifiedTerm == st.Coordinator.Term {
			return nil
		}
		st.ExpiredNotifiedTerm = st.Coordinator.Term
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		expired = cloneCoordinator(st.Coordinator)
		marked = true
		return nil
	})
	return expired, marked, err
}

// ensureCoordMigrated 는 #20 이전 보드의 리스를 coord.json 으로 한 번만 옮긴다.
// 보드와 coord 락을 동시에 잡지 않아 기존 보드 쓰기와 교착되지 않는다.
func (b *Board) ensureCoordMigrated() error {
	_, exists, err := b.loadCoordFile()
	if err != nil || exists {
		return err
	}

	var legacy *CoordinatorLease
	err = b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		legacy = cloneCoordinator(st.Coordinator)
		return nil
	})
	if err != nil || legacy == nil {
		return err
	}

	return b.withCoordLock(func() error {
		_, exists, err := b.loadCoordFile()
		if err != nil || exists {
			return err
		}
		return b.saveCoordFile(legacy)
	})
}

func cloneCoordinator(lease *CoordinatorLease) *CoordinatorLease {
	if lease == nil {
		return nil
	}
	copied := *lease
	copied.ActiveAgents = slices.Clone(lease.ActiveAgents)
	copied.Warnings = slices.Clone(lease.Warnings)
	return &copied
}
