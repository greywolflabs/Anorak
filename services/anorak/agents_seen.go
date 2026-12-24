// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
)

// SeeAgentTask records that the person saw the task up to seq, its driver only, as nobody else's lists mark it. When
// that clears its unread mark, their other pages and devices hear of it.
func SeeAgentTask(ctx context.Context, userID int64, task *anorak_model.AgentTask, seq int64) error {
	if task.DriverID != userID {
		return nil
	}
	cleared, err := anorak_model.MarkAgentTaskSeen(ctx, userID, task, seq)
	if err == nil && cleared {
		publishAgentTasks(userID)
	}
	return err
}
