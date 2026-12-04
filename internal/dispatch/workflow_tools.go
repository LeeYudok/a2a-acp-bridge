package dispatch

func workflowTools() []ToolSchema {
	return []ToolSchema{
		{Name: "a2a_delegate_group", Description: "Run workers in parallel in separate worktrees from one Git commit. Quorum defaults to 2 and the response reports success, failure, pending and quorum status. Set mission=true to let surviving group members automatically take over failed or rate-limited tasks.",
			InputSchema: objectSchema(withJobProps(map[string]any{
				"agents": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 2, "maxItems": 16},
				"prompt": strProp("Prompt for every worker"), "cwd": strProp("Source repository"),
				"worktree_base":   strProp("Git revision (default HEAD)"),
				"sandbox":         enumProp([]string{"read-only", "workspace-write"}),
				"permission_mode": strProp("Claude permission mode"),
				"mode":            strProp("ACP execution mode"),
				"quorum":          map[string]any{"type": "integer", "minimum": 1, "maximum": 16, "description": "성공해야 하는 작업자 수(기본 2)"},
				"async":           map[string]any{"type": "boolean", "description": "true면 그룹 멤버 작업을 백그라운드 큐에 등록하고 즉시 반환"},
				"mission":         map[string]any{"type": "boolean", "description": "true면 실패·중단·한도에 걸린 멤버 작업을 같은 그룹의 생존 에이전트가 자동 이어받음(#100)"},
				"from_agent":      fromProp(),
			}), "agents", "prompt")},
		{Name: "a2a_group_status", Description: "Get a delegation group and its saved task results.",
			InputSchema: objectSchema(map[string]any{"group_id": strProp("Delegation group ID")}, "group_id")},
		{Name: "a2a_task_checkpoint", Description: "Capture a finished task's tracked and non-ignored files in Git.",
			InputSchema: objectSchema(map[string]any{"task_id": strProp("Finished task ID")}, "task_id")},
		{Name: "a2a_cleanup_worktree", Description: "Remove a finished checkout after verifying publication on origin/main.",
			InputSchema: objectSchema(map[string]any{
				"task_id": strProp("Finished task ID"), "published_commit": strProp("Published commit or merge commit SHA")}, "task_id", "published_commit")},
		{Name: "a2a_restore_checkpoint", Description: "Restore a task checkpoint into a new worktree.",
			InputSchema: objectSchema(map[string]any{"task_id": strProp("Source task ID"), "commit": strProp("Checkpoint commit SHA")}, "task_id", "commit")},
	}
}
