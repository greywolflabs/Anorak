// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
)

// openAgentTurn is the task's turn that started and hasn't ended: at most one, as a task runs one turn at a time.
func openAgentTurn(ctx context.Context, taskID int64) (*AgentTurn, bool, error) {
	turn := &AgentTurn{}
	has, err := db.GetEngine(ctx).Where("task_id = ? AND started_unix > 0 AND ended_unix = 0", taskID).Desc("seq").Get(turn)
	return turn, has, err
}

// LastAgentTurnEnd is when the task's last turn to end did, 0 when none has.
func LastAgentTurnEnd(ctx context.Context, taskID int64) (int64, error) {
	var turn AgentTurn
	_, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Desc("ended_unix").Cols("ended_unix").Get(&turn)
	return turn.EndedUnix, err
}

// EndAgentTurn ends the task's running turn at unix time at, and the wait it was in.
func EndAgentTurn(ctx context.Context, taskID, at int64) error {
	turn, has, err := openAgentTurn(ctx, taskID)
	if err != nil || !has {
		return err
	}
	turn.EndedUnix = max(at, turn.StartedUnix)
	stopWaiting(turn, turn.EndedUnix)
	_, err = db.GetEngine(ctx).ID(turn.ID).Cols("ended_unix", "waits").Update(turn)
	return err
}

// WaitAgentTurn starts a wait for an answer in the task's running turn, unless it waits already.
func WaitAgentTurn(ctx context.Context, taskID, at int64) error {
	turn, has, err := openAgentTurn(ctx, taskID)
	if err != nil || !has || len(turn.Waits) > 0 && turn.Waits[len(turn.Waits)-1].To == 0 {
		return err
	}
	turn.Waits = append(turn.Waits, TurnWait{From: max(at, turn.StartedUnix)})
	_, err = db.GetEngine(ctx).ID(turn.ID).Cols("waits").Update(turn)
	return err
}

// AnsweredAgentTurn ends the running turn's wait.
func AnsweredAgentTurn(ctx context.Context, taskID, at int64) error {
	turn, has, err := openAgentTurn(ctx, taskID)
	if err != nil || !has || !stopWaiting(turn, at) {
		return err
	}
	_, err = db.GetEngine(ctx).ID(turn.ID).Cols("waits").Update(turn)
	return err
}

func stopWaiting(turn *AgentTurn, at int64) bool {
	if n := len(turn.Waits); n > 0 && turn.Waits[n-1].To == 0 {
		turn.Waits[n-1].To = max(at, turn.Waits[n-1].From)
		return true
	}
	return false
}
