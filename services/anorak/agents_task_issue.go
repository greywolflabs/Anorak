// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strconv"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	issue_service "gitea.dev/services/issue"

	"xorm.io/builder"
)

// The issue a task makes for itself when the agent first changes a file (docs/anorak/agents.md, "The task's issue").

// fileEditTools are the file-editing tools as the journal names their calls: Codex's file changes come as Edit.
var fileEditTools = map[string]bool{"Edit": true, "MultiEdit": true, "Write": true, "NotebookEdit": true}

const (
	maxTaskIssueText = 8 * 1024
	taskIssueCut     = " […]"
)

// The task page's reasons a driver couldn't post the task's issue.
const (
	NoIssueCantSignIn = "cant_sign_in"
	NoIssueCantRead   = "cant_read"
	NoIssueBlocked    = "blocked"
)

// projectTaskIssue follows an event for the task's issue, after applyEventState: the agent's first file change in a
// build turn makes the issue due, and an automatic title the agent or the system replaces marks it for a rename. A
// rebuild from refs (live false) only follows the journal, so it makes nothing due.
func projectTaskIssue(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope, wasAuto, live bool) error {
	if live && wasAuto && !task.AutoTitle && task.FileChanged && e.Actor.Type != agent.ActorUser {
		if _, err := db.GetEngine(ctx).Table(task).ID(task.ID).Update(map[string]any{"issue_retitle": true}); err != nil {
			return err
		}
	}
	if task.FileChanged {
		return nil
	}
	switch e.Kind {
	case agent.KindTurnStarted:
		task.TurnEdits = nil
	case agent.KindToolCall:
		var d agent.ToolCall
		if json.Unmarshal(e.Data, &d) != nil || !fileEditTools[d.Tool] {
			return nil
		}
		if build, err := inBuildTurn(ctx, e.Turn); err != nil || !build {
			return err
		}
		task.TurnEdits = append(slices.Clone(task.TurnEdits), d.CallID)
	case agent.KindToolResult:
		var d agent.ToolResult
		if json.Unmarshal(e.Data, &d) != nil {
			return nil
		}
		i := slices.Index(task.TurnEdits, d.CallID)
		if i < 0 {
			return nil
		}
		task.TurnEdits = slices.Delete(slices.Clone(task.TurnEdits), i, i+1)
		if d.Status == agent.ToolOK {
			return firstFileChange(ctx, task, live)
		}
	case agent.KindCheckpoint:
		var d agent.Checkpoint
		if json.Unmarshal(e.Data, &d) != nil || d.Adopted || d.SHA == task.BranchSHA {
			return nil
		}
		if build, err := inBuildTurn(ctx, e.Turn); err != nil || !build {
			return err
		}
		return firstFileChange(ctx, task, live)
	}
	return nil
}

func inBuildTurn(ctx context.Context, turnID string) (bool, error) {
	turn, has, err := anorak_model.GetAgentTurn(ctx, turnID)
	return has && turn.Mode == agent.PhaseBuild, err
}

// firstFileChange makes the task's issue due, unless it is a node task, has a linked issue (one waiting to be unlinked
// counts as none) or made its issue already.
func firstFileChange(ctx context.Context, task *anorak_model.AgentTask, live bool) error {
	task.FileChanged, task.TurnEdits = true, nil
	if !live || task.NodeRunID != 0 {
		return nil
	}
	if skip, err := hasTaskIssue(ctx, task.ID); err != nil || skip {
		return err
	}
	_, err := db.GetEngine(ctx).Table(task).ID(task.ID).Update(map[string]any{"issue_due": true})
	return err
}

// hasTaskIssue reports whether the task has a linked issue or made its own once.
func hasTaskIssue(ctx context.Context, taskID int64) (bool, error) {
	if linked, err := db.Exist[anorak_model.AgentIssueLink](ctx, builder.Eq{"task_id": taskID, "pending_unlink": false}); err != nil || linked {
		return linked, err
	}
	n, err := anorak_model.CountAgentMadeIssues(ctx, taskID, agent.MadeIssueTask)
	return n > 0, err
}

// syncTaskIssue makes the task's issue when it is due and renames it when its title is, under the task's own lock and
// outside the repo's agent lock, since Gitea's create and rename notify and run triggers.
func syncTaskIssue(ctx context.Context, repo *repo_model.Repository, index int64) error {
	return globallock.LockAndDo(ctx, madeIssuesLockKey(repo.ID, index), func(ctx context.Context) error {
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		if err != nil || !has {
			return err
		}
		if task.IssueDue {
			if err := makeTaskIssue(ctx, repo, task); err != nil {
				return err
			}
		}
		if task, has, err = anorak_model.GetAgentTask(ctx, repo.ID, index); err != nil || !has || !task.IssueRetitle {
			return err
		}
		return retitleTaskIssue(ctx, repo, task)
	})
}

// syncTaskIssueIfDue runs syncTaskIssue after a write when the task's issue waits to be made or renamed.
func syncTaskIssueIfDue(ctx context.Context, repo *repo_model.Repository, index int64) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err == nil && has && (task.IssueDue || task.IssueRetitle) {
		err = syncTaskIssue(ctx, repo, index)
	}
	logAgentError("task issue", repo, index, err)
}

// makeTaskIssue posts the task's issue as its driver and links it, or, when it is to be skipped, clears issue_due with
// the reason the task page shows for a driver who couldn't post it. A failure to post leaves it due, for the next pass.
func makeTaskIssue(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	skip := func(reason string) error {
		_, err := db.GetEngine(ctx).Table(task).ID(task.ID).Update(map[string]any{"issue_due": false, "no_issue": reason})
		return err
	}
	if task.Damaged || task.NodeRunID != 0 {
		return skip("")
	}
	if had, err := hasTaskIssue(ctx, task.ID); err != nil {
		return err
	} else if had {
		return skip("")
	}
	setting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return err
	}
	if setting.AutoIssuesOff {
		return skip("")
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return skip("")
	} else if err != nil {
		return err
	}
	if !driver.IsActive || driver.ProhibitLogin {
		return skip(NoIssueCantSignIn)
	}
	bar, err := cantPostIssue(ctx, driver, repo)
	if err != nil {
		return err
	}
	switch bar.code {
	case "":
	case barCantRead:
		return skip(NoIssueCantRead)
	case barBlocked:
		return skip(NoIssueBlocked)
	default:
		return skip("")
	}
	text, err := firstInstruction(ctx, repo, task)
	if err != nil {
		return err
	}
	made := &anorak_model.AgentMadeIssue{
		TaskID: task.ID, TaskRepoID: repo.ID, TaskIndex: task.Index, Kind: agent.MadeIssueTask, Closes: true, CallKey: anorak_model.TaskIssueKey(task.ID),
	}
	if err := postMadeIssue(ctx, driver, repo, taskIssueTitle(task.Title), taskIssueBody(repo, task.Index, text), nil, made, func(ctx context.Context) error {
		_, err := db.GetEngine(ctx).Table(task).ID(task.ID).Update(map[string]any{"issue_due": false, "no_issue": ""})
		return err
	}); err != nil {
		return err
	}
	logAgentError("note made issues", repo, task.Index, writeMadeIssueEvents(ctx, repo, task.Index)) // else reconciliation writes it
	return nil
}

// taskIssueTitle is the task's title cut to an issue's.
func taskIssueTitle(title string) string {
	if utf8.RuneCountInString(title) <= agent.MaxNewIssueTitle {
		return title
	}
	return string([]rune(title)[:agent.MaxNewIssueTitle])
}

// taskIssueBody is the task's first instruction, cut, then the line naming the task.
func taskIssueBody(repo *repo_model.Repository, index int64, text string) string {
	if len(text) > maxTaskIssueText {
		text = cutUTF8(text, maxTaskIssueText-len(taskIssueCut)) + taskIssueCut
	}
	line := "Made by Anorak task " + repo.HTMLURL() + "/agents/" + strconv.FormatInt(index, 10)
	if text == "" {
		return line
	}
	return text + "\n\n" + line
}

// retitleTaskIssue renames the task's issue, then ends the rename, unless it failed and the next pass retries it.
func retitleTaskIssue(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if err := renameTaskIssue(ctx, repo, task); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Table(task).ID(task.ID).Update(map[string]any{"issue_retitle": false})
	return err
}

// renameTaskIssue gives the task's issue the task's new title, once, while nobody changed the issue's title since it
// was made (any title change on it is after Anorak made it), as the driver while they could still post it.
func renameTaskIssue(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if task.TitleLocked { // a person's rename is theirs, not the issue's
		return nil
	}
	m, has, err := db.Get[anorak_model.AgentMadeIssue](ctx, builder.Eq{"task_id": task.ID, "kind": agent.MadeIssueTask})
	if err != nil || !has {
		return err
	}
	issue, err := issues_model.GetIssueByID(ctx, m.IssueID)
	if issues_model.IsErrIssueNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	title := taskIssueTitle(task.Title)
	if issue.Title == title || issue.RepoID != repo.ID {
		return nil
	}
	if edited, err := db.Exist[issues_model.Comment](ctx, builder.Eq{"issue_id": issue.ID, "type": issues_model.CommentTypeChangeTitle}); err != nil || edited {
		return err
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if !driver.IsActive || driver.ProhibitLogin {
		return nil
	}
	if bar, err := cantPostIssue(ctx, driver, repo); err != nil || bar.code != "" {
		return err
	}
	return issue_service.ChangeTitle(ctx, issue, driver, title)
}

// syncDueTaskIssues makes the issues still due and the renames still waiting, for every task: a crash or a failed
// post left them.
func syncDueTaskIssues(ctx context.Context) {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.Eq{"issue_due": true}.Or(builder.Eq{"issue_retitle": true})).Cols("id", "repo_id", "`index`").Find(&tasks); err != nil {
		log.Error("%s task issues due: %v", logPrefix, err)
		return
	}
	for _, t := range tasks {
		repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
		if err != nil {
			log.Error("%s task issue of task %d: %v", logPrefix, t.ID, err)
			continue
		}
		logAgentError("task issue", repo, t.Index, syncTaskIssue(ctx, repo, t.Index))
	}
}
