package board

import "fmt"

// DelegationGroup records a batch of workers sharing a pinned revision.
type DelegationGroup struct {
	ID         string        `json:"group_id"`
	BaseCommit string        `json:"base_commit"`
	Quorum     int           `json:"quorum"`
	Members    []GroupMember `json:"members"`
}

// GroupMember holds the task link or admission error for one worker.
type GroupMember struct {
	Agent   string `json:"agent"`
	TaskID  string `json:"task_id,omitempty"`
	Done    bool   `json:"done"`
	Warning string `json:"warning,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (b *Board) CreateGroup(commit string, agents []string, quorum int) (DelegationGroup, error) {
	id, err := newID("group")
	if err != nil {
		return DelegationGroup{}, err
	}
	if quorum <= 0 {
		quorum = min(2, len(agents))
	}
	group := DelegationGroup{ID: id, BaseCommit: commit, Quorum: quorum, Members: make([]GroupMember, len(agents))}
	for i, agent := range agents {
		group.Members[i].Agent = agent
	}
	err = b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if st.Groups == nil {
			st.Groups = make(map[string]DelegationGroup)
		}
		st.Groups[id] = group
		return b.save(st)
	})
	return group, err
}

func (b *Board) Group(id string) (DelegationGroup, []Task, error) {
	var group DelegationGroup
	tasks := []Task{}
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		group, err = findGroup(st, id)
		if err != nil {
			return err
		}
		for _, task := range st.Tasks {
			if task.GroupID == id {
				tasks = append(tasks, attachMessages(task, st.Messages))
			}
		}
		return nil
	})
	return group, tasks, err
}

func (b *Board) CompleteGroupMember(id string, member int, warning, failure string) error {
	return b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		group, err := findGroup(st, id)
		if err != nil {
			return err
		}
		if member < 0 || member >= len(group.Members) {
			return fmt.Errorf("invalid group member index")
		}
		group.Members[member].Done = true
		group.Members[member].Warning = warning
		group.Members[member].Error = failure
		st.Groups[id] = group
		return b.save(st)
	})
}

func findGroup(st boardState, id string) (DelegationGroup, error) {
	group, ok := st.Groups[id]
	if !ok {
		return DelegationGroup{}, fmt.Errorf("group %q not found", id)
	}
	return group, nil
}

func linkGroupTask(st *boardState, id string, member int, taskID string) error {
	if id == "" {
		return nil
	}
	group, err := findGroup(*st, id)
	if err != nil {
		return err
	}
	if member < 0 || member >= len(group.Members) || group.Members[member].TaskID != "" {
		return fmt.Errorf("group member cannot accept another task")
	}
	group.Members[member].TaskID = taskID
	st.Tasks[len(st.Tasks)-1].GroupID = id
	return nil
}
