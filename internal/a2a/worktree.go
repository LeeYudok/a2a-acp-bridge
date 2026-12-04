package a2a

import (
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func hideWorktreePaths(result any) any {
	switch value := result.(type) {
	case board.Task:
		return taskWithoutWorktreePath(value)
	case agents.Discovery:
		for i, task := range value.RecentTasks {
			value.RecentTasks[i] = taskWithoutWorktreePath(task)
		}
		return value
	case dispatch.TaskListResponse:
		for i, task := range value.Tasks {
			value.Tasks[i] = taskWithoutWorktreePath(task)
		}
		return value
	case dispatch.QueueActionResult:
		value.Task = taskWithoutWorktreePath(value.Task)
		return value
	case dispatch.QueueStatusResult:
		for i, task := range value.Tasks {
			value.Tasks[i] = taskWithoutWorktreePath(task)
		}
		return value
	case dispatch.GroupResult:
		for i, task := range value.Tasks {
			value.Tasks[i] = taskWithoutWorktreePath(task)
		}
		return value
	default:
		return result
	}
}

func taskWithoutWorktreePath(task board.Task) board.Task {
	if task.Worktree != nil {
		task.Worktree = &board.TaskWorktree{BaseCommit: task.Worktree.BaseCommit}
	}
	if task.Job != nil {
		job := *task.Job
		job.Cwd = ""
		task.Job = &job
	}
	if task.Queue != nil {
		q := *task.Queue
		q.Cwd = ""
		task.Queue = &q
	}
	return task
}
