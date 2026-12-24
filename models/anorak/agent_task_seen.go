// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentTaskSeen is how far a person has seen a task: the head of its journal when they last had its page open. Like a
// pin it's their view of the task, keyed by the task's index, which a rebuild of the projection keeps.
type AgentTaskSeen struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE(user_repo_index) NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE(user_repo_index) INDEX NOT NULL"`
	TaskIndex   int64              `xorm:"UNIQUE(user_repo_index) NOT NULL"`
	Seq         int64              `xorm:"NOT NULL DEFAULT 0"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentTaskSeen) TableName() string { return "anorak_agent_task_seen" }

func init() {
	db.RegisterModel(new(AgentTaskSeen))
}

// MarkAgentTaskSeen moves how far the person has seen the task up to seq, never back, and says whether that cleared
// its unread mark.
func MarkAgentTaskSeen(ctx context.Context, userID int64, task *AgentTask, seq int64) (cleared bool, err error) {
	seq = min(seq, task.HeadSeq)
	if seq <= 0 {
		return false, nil
	}
	for range 3 { // a compare-and-set: a write that raced this one wins if it went further, else this one tries again
		seen := &AgentTaskSeen{UserID: userID, RepoID: task.RepoID, TaskIndex: task.Index}
		var has bool
		if has, err = db.GetEngine(ctx).Get(seen); err != nil || has && seen.Seq >= seq {
			return false, err
		}
		was := seen.Seq
		if !has {
			seen.Seq = seq
			err = db.Insert(ctx, seen) // fails when another request inserted the row meanwhile
		} else {
			var n int64
			if n, err = db.GetEngine(ctx).ID(seen.ID).Where("seq = ?", was).Cols("seq").Update(&AgentTaskSeen{Seq: seq}); err == nil && n == 0 {
				continue
			}
		}
		if err == nil {
			return was < task.NoticeSeq && task.NoticeSeq <= seq, nil
		}
	}
	if err == nil {
		err = errors.New("seen: other writes kept winning") // the page sends it again
	}
	return false, err
}

// unreadCond selects the person's tasks with activity they haven't seen.
func unreadCond(userID int64) builder.Cond {
	return builder.Eq{"anorak_agent_task.driver_id": userID}.And(builder.Expr("anorak_agent_task.notice_seq > COALESCE((SELECT s.seq FROM anorak_agent_task_seen s"+
		" WHERE s.user_id = ? AND s.repo_id = anorak_agent_task.repo_id AND s.task_index = anorak_agent_task.`index`), 0)", userID))
}

// AgentTasksUnread answers which of the tasks have activity the person hasn't seen, by task ID: only the tasks they
// drive can.
func AgentTasksUnread(ctx context.Context, userID int64, tasks []*AgentTask) (map[int64]bool, error) {
	unread := map[int64]bool{}
	ids := make([]int64, 0, len(tasks))
	for _, t := range tasks {
		if t.DriverID == userID && t.NoticeSeq > 0 {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return unread, nil
	}
	var found []int64
	if err := db.GetEngine(ctx).Table(new(AgentTask)).Where(builder.In("anorak_agent_task.id", ids).And(unreadCond(userID))).Cols("anorak_agent_task.id").Find(&found); err != nil {
		return nil, err
	}
	for _, id := range found {
		unread[id] = true
	}
	return unread, nil
}

// UnreadAgentRepos answers which of the repos hold a listed, unarchived task of the person's with activity they
// haven't seen, other than the task open (openRepo, openIndex) as they look.
func UnreadAgentRepos(ctx context.Context, userID int64, repoIDs []int64, openRepo, openIndex int64) (map[int64]bool, error) {
	repos := map[int64]bool{}
	if len(repoIDs) == 0 {
		return repos, nil
	}
	var found []int64
	err := db.GetEngine(ctx).Table(new(AgentTask)).Distinct("anorak_agent_task.repo_id").
		Where(builder.In("anorak_agent_task.repo_id", repoIDs).And(builder.Eq{"anorak_agent_task.archived": false, "anorak_agent_task.unlisted": false}, unreadCond(userID),
			builder.Not{builder.Eq{"anorak_agent_task.repo_id": openRepo, "anorak_agent_task.`index`": openIndex}})).
		Find(&found)
	for _, id := range found {
		repos[id] = true
	}
	return repos, err
}
