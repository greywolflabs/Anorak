// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	issue_service "gitea.dev/services/issue"
	projects_service "gitea.dev/services/projects"
)

// Epics (docs/anorak/agents.md, "Epics"): a job of several steps becomes an epic issue with a checklist of step issues
// and a project board. The projection reserves the epic with its steps when the plan is approved or a build turn ends
// with steps; syncEpic then makes each piece in its own transaction with what records it, under the task's own lock,
// and writes the events once all are made, so a crash carries on from the pieces recorded.

// The epic's checklist block in its issue's body.
var epicMarkers = bodyBlock{"<!-- anorak:steps -->", "<!-- /anorak:steps -->"}

const maxEpicProjectTitle = 100 // Gitea's project title limit

// validEpicCreated reports whether epic.created's data has the form of one: an epic, its steps numbered upward from 1
// with an issue each, and where they came from.
func validEpicCreated(d *agent.EpicCreated) bool {
	if d.Epic <= 0 || d.Project < 0 || len(d.Steps) > agent.MaxSteps || d.From != agent.EpicFromPlan && d.From != agent.EpicFromTurn ||
		d.From == agent.EpicFromTurn && d.RevisionID != "" || len(d.Steps) < agent.MinSteps && !d.Incomplete {
		return false
	}
	for i, s := range d.Steps {
		if s.Issue <= 0 || s.Number <= 0 || s.Number > agent.MaxSteps || i > 0 && s.Number <= d.Steps[i-1].Number {
			return false
		}
	}
	return true
}

// reserveEpic reserves the epic a live projection's event asks for: steps from the approved plan revision or a build
// turn's end, of a task that has none and is no step task or node task, whose driver lets agents do everyday work. The
// unique maker key keeps a task from ever holding two.
func reserveEpic(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, from, revisionID string, steps []agent.Step) error {
	if len(steps) == 0 || task.NodeRunID != 0 || task.Permissions[agent.GroupEveryday] == agent.PermissionNever {
		return nil
	}
	if _, has, err := anorak_model.GetTaskEpic(ctx, task.ID); err != nil || has {
		return err
	}
	if step, err := anorak_model.IsStepTask(ctx, task.ID); err != nil || step {
		return err
	}
	epic := &anorak_model.AgentEpic{
		RepoID: repo.ID, OwnerID: repo.OwnerID, MakerKey: anorak_model.EpicMakerKey(task.ID), MakerTaskID: task.ID, MakerIndex: task.Index,
		EditorID: task.DriverID, State: anorak_model.EpicMaking, MadeFrom: from, RevisionID: revisionID, Making: steps, StepCount: len(steps),
	}
	if err := db.Insert(ctx, epic); err != nil {
		return err
	}
	for i := range steps {
		if err := db.Insert(ctx, &anorak_model.AgentEpicStep{EpicID: epic.ID, Number: i + 1}); err != nil {
			return err
		}
	}
	return nil
}

// projectEpicCreated records a made epic on its rows: the reserved ones, or new ones on a rebuild from refs, skipping
// pieces that are gone. Its steps' markers are noted here, as steps after the first have no issue.created.
func projectEpicCreated(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, d agent.EpicCreated) error {
	if _, has, err := lockedIssue(ctx, d.Epic); err != nil || !has {
		return err
	}
	epic, has, err := anorak_model.GetTaskEpic(ctx, task.ID)
	if err != nil {
		return err
	}
	if !has {
		epic = &anorak_model.AgentEpic{
			RepoID: repo.ID, OwnerID: repo.OwnerID, MakerKey: anorak_model.EpicMakerKey(task.ID), MakerTaskID: task.ID, MakerIndex: task.Index,
			EditorID: task.DriverID, MadeFrom: d.From, RevisionID: d.RevisionID, ProjectDecided: true,
		}
		if len(d.Steps) > 0 {
			epic.StepCount = d.Steps[len(d.Steps)-1].Number // a rebuild knows no steps missing after the last made
		}
		if d.Project > 0 {
			if _, err := project_model.GetProjectByID(ctx, d.Project); project_model.IsErrProjectNotExist(err) {
				d.Project, d.Columns, epic.ProjectNote = 0, agent.EpicColumns{}, anorak_model.EpicBoardDeleted
			} else if err != nil {
				return err
			}
		}
	}
	epic.IssueID, epic.ProjectID, epic.ColTodo, epic.ColDoing, epic.ColDone = d.Epic, d.Project, d.Columns.Todo, d.Columns.Doing, d.Columns.Done
	epic.State, epic.Making, epic.StepsSeq = anorak_model.EpicReady, nil, epic.StepsSeq+1
	if d.Incomplete {
		epic.State = anorak_model.EpicIncomplete
	}
	if !has {
		if err := db.Insert(ctx, epic); err != nil {
			return err
		}
	} else if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "issue_id", "project_id", "col_todo", "col_doing", "col_done", "state", "making", "steps_seq"); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("epic_id = ?", epic.ID).NotIn("number", stepNumbers(d.Steps)).Delete(new(anorak_model.AgentEpicStep)); err != nil {
		return err
	}
	for _, s := range d.Steps {
		if _, exists, err := lockedIssue(ctx, s.Issue); err != nil {
			return err
		} else if !exists {
			if _, err := db.GetEngine(ctx).Where("epic_id = ? AND number = ?", epic.ID, s.Number).Delete(new(anorak_model.AgentEpicStep)); err != nil {
				return err
			}
			continue
		}
		step := &anorak_model.AgentEpicStep{EpicID: epic.ID, Number: s.Number, IssueID: s.Issue}
		if n, err := db.GetEngine(ctx).Where("epic_id = ? AND number = ?", epic.ID, s.Number).Cols("issue_id").Update(step); err != nil {
			return err
		} else if n == 0 {
			if err := db.Insert(ctx, step); err != nil {
				return err
			}
		}
		if err := anorak_model.NoteAgentMadeIssue(ctx, &anorak_model.AgentMadeIssue{
			IssueID: s.Issue, IssueRepoID: repo.ID, TaskID: task.ID, TaskRepoID: repo.ID, TaskIndex: task.Index, Kind: agent.MadeIssueStep, Closes: s.Number == 1,
		}); err != nil {
			return err
		}
	}
	return nil
}

func stepNumbers(steps []agent.EpicStepRef) []int {
	n := make([]int, len(steps))
	for i, s := range steps {
		n[i] = s.Number
	}
	return n
}

// syncEpicIfMaking runs syncEpic after a write when the task's epic waits to be made.
func syncEpicIfMaking(ctx context.Context, repo *repo_model.Repository, index int64) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil || !has {
		logAgentError("epic", repo, index, err)
		return
	}
	if epic, has, err := anorak_model.GetTaskEpic(ctx, task.ID); err != nil {
		logAgentError("epic", repo, index, err)
	} else if has && epic.State == anorak_model.EpicMaking {
		logAgentError("epic", repo, index, syncEpic(ctx, repo, index))
	}
}

// syncEpic makes the task's reserved epic under the task's own lock, outside the repo's agent lock, since Gitea's
// creates and edits notify and run triggers. It reads the task, its links and its markers afresh under the lock, so an
// issue the task made a moment before becomes the epic.
func syncEpic(ctx context.Context, repo *repo_model.Repository, index int64) error {
	return globallock.LockAndDo(ctx, madeIssuesLockKey(repo.ID, index), func(ctx context.Context) error {
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		if err != nil || !has {
			return err
		}
		epic, has, err := anorak_model.GetTaskEpic(ctx, task.ID)
		if err != nil || !has || epic.State != anorak_model.EpicMaking {
			return err
		}
		return makeEpic(ctx, repo, task, epic)
	})
}

// epicSkip says why an epic isn't made, empty when it is: the task is damaged, the repo makes no issues for tasks, or
// its editor can't post an issue there.
func epicSkip(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, editor *user_model.User) (string, error) {
	if task == nil || task.Damaged {
		return "the task is gone or damaged", nil
	}
	setting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return "", err
	}
	switch {
	case setting.AutoIssuesOff:
		return "the repository makes no issues for tasks", nil
	case editor == nil:
		return "the driver's account is gone", nil
	case !editor.IsActive || editor.ProhibitLogin:
		return editor.Name + " can't sign in", nil
	}
	bar, err := cantPostIssue(ctx, editor, repo)
	return bar.why, err
}

// makeEpic makes what the reservation still lacks, then writes the events. A reason to skip found before any piece is
// made drops the reservation; found after, it ends the epic as incomplete with the pieces made. A failure to post
// leaves it making, for the next pass.
func makeEpic(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, epic *anorak_model.AgentEpic) error {
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return err
	}
	madeAny := epic.IssueID != 0 || epic.ProjectID != 0 || slices.ContainsFunc(steps, func(s *anorak_model.AgentEpicStep) bool { return s.IssueID != 0 })
	editor, err := user_model.GetUserByID(ctx, epic.EditorID)
	if user_model.IsErrUserNotExist(err) {
		editor = nil
	} else if err != nil {
		return err
	}
	why, err := epicSkip(ctx, repo, task, editor)
	if err != nil {
		return err
	}
	if why != "" {
		if !madeAny {
			log.Info("%s %s#%d makes no epic: %s", logPrefix, repo.FullName(), epic.MakerIndex, why)
			return anorak_model.DeleteAgentEpic(ctx, epic.ID)
		}
		return finishEpic(ctx, repo, task, epic, true)
	}
	if epic.IssueID == 0 {
		if err := chooseEpicIssue(ctx, repo, task, epic, editor); err != nil {
			return err
		}
	}
	epicIssue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
	if err != nil {
		return err
	}
	for _, s := range steps {
		if s.IssueID == 0 && s.Number <= len(epic.Making) {
			if err := makeStepIssue(ctx, repo, task, epic, epicIssue, editor, s); err != nil {
				return err
			}
		}
	}
	if !epic.ProjectDecided {
		if err := makeEpicBoard(ctx, repo, epic, epicIssue, editor, steps); err != nil {
			return err
		}
	}
	return finishEpic(ctx, repo, task, epic, false)
}

// chooseEpicIssue picks the epic's issue and records it: the task's first linked issue in its repo with closes on that
// the editor may edit and that is no epic or step already; else the task's own made issue; else a new one, titled and
// written as the task's issue would be.
func chooseEpicIssue(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, epic *anorak_model.AgentEpic, editor *user_model.User) error {
	links, err := anorak_model.AgentIssueLinks(ctx, task.ID)
	if err != nil {
		return err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, editor)
	if err != nil {
		return err
	}
	usable := func(issueID int64) (bool, error) {
		issue, err := issues_model.GetIssueByID(ctx, issueID)
		if issues_model.IsErrIssueNotExist(err) {
			return false, nil
		} else if err != nil || issue.RepoID != repo.ID || issue.IsPull {
			return false, err
		}
		if taken, err := anorak_model.IsEpicIssue(ctx, issueID); err != nil || taken {
			return false, err
		}
		return issue.PosterID == editor.ID || perm.CanWriteIssuesOrPulls(false), nil
	}
	for _, l := range links {
		if l.IssueRepoID != repo.ID || !l.Closes {
			continue
		}
		if ok, err := usable(l.IssueID); err != nil {
			return err
		} else if ok {
			epic.IssueID = l.IssueID
			return anorak_model.UpdateAgentEpicCols(ctx, epic, "issue_id")
		}
	}
	var own []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentMadeIssue)).Where("task_id = ? AND kind = ?", task.ID, agent.MadeIssueTask).Cols("issue_id").Find(&own); err != nil {
		return err
	}
	for _, id := range own {
		if ok, err := usable(id); err != nil {
			return err
		} else if ok {
			epic.IssueID = id
			return anorak_model.UpdateAgentEpicCols(ctx, epic, "issue_id")
		}
	}
	text, err := firstInstruction(ctx, repo, task)
	if err != nil {
		return err
	}
	made := &anorak_model.AgentMadeIssue{TaskID: task.ID, TaskRepoID: repo.ID, TaskIndex: task.Index, Kind: agent.MadeIssueEpic, CallKey: fmt.Sprintf("epic:%d", epic.ID)}
	return postMadeIssue(ctx, editor, repo, taskIssueTitle(task.Title), taskIssueBody(repo, task.Index, text), nil, made, func(ctx context.Context) error {
		epic.IssueID = made.IssueID
		if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "issue_id"); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).Table(task).ID(task.ID).Update(map[string]any{"issue_due": false}) // the epic is the task's issue
		return err
	})
}

// makeStepIssue posts a step's issue as the editor with its marker and records it on the step's row, in one transaction.
func makeStepIssue(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, epic *anorak_model.AgentEpic, epicIssue *issues_model.Issue, editor *user_model.User, step *anorak_model.AgentEpicStep) error {
	s := epic.Making[step.Number-1]
	body := fmt.Sprintf("Step %d of #%d", step.Number, epicIssue.Index)
	if s.Text != "" {
		body = s.Text + "\n\n" + body
	}
	made := &anorak_model.AgentMadeIssue{
		TaskID: task.ID, TaskRepoID: repo.ID, TaskIndex: task.Index, Kind: agent.MadeIssueStep, Closes: step.Number == 1, CallKey: fmt.Sprintf("step:%d:%d", epic.ID, step.Number),
	}
	return postMadeIssue(ctx, editor, repo, s.Title, body, nil, made, func(ctx context.Context) error {
		step.IssueID = made.IssueID
		_, err := db.GetEngine(ctx).ID(step.ID).Cols("issue_id").Update(step)
		return err
	})
}

// mayMakeOwnerProject reports whether user may make a project for the repo's owner: the owner themself, or for an org
// its owner or someone with Projects write on one of its repos, Gitea's rule.
func mayMakeOwnerProject(ctx context.Context, owner, user *user_model.User) (bool, error) {
	if !owner.IsOrganization() {
		return owner.ID == user.ID, nil
	}
	org := organization.OrgFromUser(owner)
	if owned, err := org.IsOwnedBy(ctx, user.ID); err != nil || owned {
		return owned, err
	}
	return org.AnyRepoUnitPermission(ctx, user, unit_model.TypeProjects) >= perm.AccessModeWrite, nil
}

// epicProject is a new project for the epic: named as its issue, cut to Gitea's limit, described by a link to it.
func epicProject(ctx context.Context, epicIssue *issues_model.Issue, creator *user_model.User) (*project_model.Project, error) {
	if err := epicIssue.LoadRepo(ctx); err != nil {
		return nil, err
	}
	title := []rune(epicIssue.Title)
	return &project_model.Project{
		Title: string(title[:min(len(title), maxEpicProjectTitle)]), CreatorID: creator.ID, TemplateType: project_model.TemplateTypeNone, CardType: project_model.CardTypeTextOnly,
		Description: fmt.Sprintf("Epic [#%d](%s)", epicIssue.Index, epicIssue.HTMLURL(ctx)),
	}, nil
}

// makeEpicBoard makes the epic's project with its columns and cards and records it on the epic's row, in one
// transaction: the owner's when the editor may make one there, else the repo's, else none.
func makeEpicBoard(ctx context.Context, repo *repo_model.Repository, epic *anorak_model.AgentEpic, epicIssue *issues_model.Issue, editor *user_model.User, steps []*anorak_model.AgentEpicStep) error {
	if err := repo.LoadOwner(ctx); err != nil {
		return err
	}
	p, err := epicProject(ctx, epicIssue, editor)
	if err != nil {
		return err
	}
	owner, err := mayMakeOwnerProject(ctx, repo.Owner, editor)
	if err != nil {
		return err
	}
	switch {
	case owner && repo.Owner.IsOrganization():
		p.OwnerID, p.Type = repo.OwnerID, project_model.TypeOrganization
	case owner:
		p.OwnerID, p.Type = repo.OwnerID, project_model.TypeIndividual
	case repo.UnitEnabled(ctx, unit_model.TypeProjects):
		p.RepoID, p.Type, epic.ProjectNote = repo.ID, project_model.TypeRepository, anorak_model.EpicBoardRepo
	default:
		epic.ProjectDecided, epic.ProjectNote = true, anorak_model.EpicBoardNone
		return anorak_model.UpdateAgentEpicCols(ctx, epic, "project_decided", "project_note")
	}
	cards := []epicCard{{epicIssue, 1}}
	for _, s := range steps {
		if s.IssueID == 0 {
			continue
		}
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if err != nil {
			return err
		}
		column := 0
		if s.Number == 1 { // its task is working on it
			column = 1
		}
		cards = append(cards, epicCard{issue, column})
	}
	return createEpicBoard(ctx, epic, p, editor, cards)
}

// createEpicBoard makes project p with the columns To do, In progress and Done and the cards in them as creator, and
// records it on the epic's row, in one transaction.
func createEpicBoard(ctx context.Context, epic *anorak_model.AgentEpic, p *project_model.Project, creator *user_model.User, cards []epicCard) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := project_model.NewProject(ctx, p); err != nil {
			return err
		}
		cols := make([]*project_model.Column, 3)
		for i, title := range []string{"To do", "In progress", "Done"} {
			cols[i] = &project_model.Column{Title: title, ProjectID: p.ID, CreatorID: creator.ID, Sorting: int8(i), Default: i == 0}
			if err := project_model.NewColumn(ctx, cols[i]); err != nil {
				return err
			}
		}
		for _, c := range cards {
			if err := projects_service.AddIssueToColumn(ctx, creator, c.issue, cols[c.column]); err != nil {
				return err
			}
		}
		epic.ProjectDecided, epic.ProjectID, epic.ColTodo, epic.ColDoing, epic.ColDone = true, p.ID, cols[0].ID, cols[1].ID, cols[2].ID
		return anorak_model.UpdateAgentEpicCols(ctx, epic, "project_decided", "project_id", "project_note", "col_todo", "col_doing", "col_done")
	})
}

// epicEventIDs are the IDs of the events recording an epic: the same on every try, so the task gets them once.
func epicEventID(kind string, epicID int64) string {
	return derivedEventID(fmt.Appendf(nil, "%s\x00%d", kind, epicID))
}

// finishEpic writes the events recording the epic in one batch, whose projection marks it ready or incomplete, then
// writes its checklist. A task that is gone or damaged takes no events: its epic ends as recorded on its row alone.
func finishEpic(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, epic *anorak_model.AgentEpic, incomplete bool) error {
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return err
	}
	var refs []agent.EpicStepRef
	for _, s := range steps {
		if s.IssueID != 0 {
			refs = append(refs, agent.EpicStepRef{Number: s.Number, Issue: s.IssueID})
		}
	}
	incomplete = incomplete || len(refs) < epic.StepCount
	endOnRow := func() error {
		epic.State, epic.Making = anorak_model.EpicIncomplete, nil
		if !incomplete {
			epic.State = anorak_model.EpicReady
		}
		if epic.IssueID == 0 {
			return anorak_model.DeleteAgentEpic(ctx, epic.ID)
		}
		if _, err := db.GetEngine(ctx).Where("epic_id = ? AND issue_id = 0", epic.ID).Delete(new(anorak_model.AgentEpicStep)); err != nil {
			return err
		}
		return anorak_model.UpdateAgentEpicCols(ctx, epic, "state", "making")
	}
	if task == nil || task.Damaged || epic.IssueID == 0 {
		return endOnRow()
	}
	_, err = appendAgentTask(ctx, repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		events, err := epicEvents(ctx, repo, task, epic, refs, incomplete)
		if err != nil || len(events) == 0 {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: events}, nil
	})
	if errors.Is(err, errAgentsDamaged) {
		return endOnRow()
	} else if err != nil {
		return err
	}
	if fresh, has, err := anorak_model.GetAgentEpic(ctx, epic.ID); err != nil || !has {
		return err
	} else if fresh.State == anorak_model.EpicMaking {
		return endOnRow() // the task was gone when the events were to be written
	}
	logAgentError("epic checklist", repo, task.Index, syncEpicChecklist(ctx, epic.ID))
	if t, has, err := anorak_model.GetAgentTask(ctx, repo.ID, task.Index); err == nil && has && needsPullLines(t) {
		logAgentError("pull lines", repo, task.Index, syncTaskPullLines(ctx, repo, task.Index))
	}
	return nil
}

// epicEvents are the events recording the epic, in order: the issue.created of the epic issue when Anorak made it and of
// step 1, the issue.linked that sets the epic's closes off when it was an issue already, then epic.created.
func epicEvents(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, epic *anorak_model.AgentEpic, refs []agent.EpicStepRef, incomplete bool) ([]agent.Envelope, error) {
	createdID := epicEventID("epic.created", epic.ID)
	if held, err := anorak_model.AgentEventIDsHeld(ctx, task.ID, []string{createdID}); err != nil || held.Contains(createdID) {
		return nil, err
	}
	system := agent.Actor{Type: agent.ActorSystem}
	var events []agent.Envelope
	add := func(id string, kind agent.Kind, data any) error {
		b, err := json.Marshal(data)
		if err == nil {
			events = append(events, agent.Envelope{ID: id, Kind: kind, Actor: system, Data: b})
		}
		return err
	}
	m, has, err := anorak_model.GetAgentMadeIssue(ctx, epic.IssueID)
	if err != nil {
		return nil, err
	}
	if has && m.Kind == agent.MadeIssueEpic && m.TaskID == task.ID {
		if err := add(madeIssueEventID(repo.ID, epic.IssueID), agent.KindIssueCreated, agent.IssueCreated{IssueID: epic.IssueID, Kind: agent.MadeIssueEpic, Closes: false}); err != nil {
			return nil, err
		}
	} else if err := add(epicEventID("epic.linked", epic.ID), agent.KindIssueLinked, agent.IssueLink{IssueID: epic.IssueID, Closes: false}); err != nil {
		return nil, err
	}
	if len(refs) > 0 && refs[0].Number == 1 {
		if err := add(madeIssueEventID(repo.ID, refs[0].Issue), agent.KindIssueCreated, agent.IssueCreated{IssueID: refs[0].Issue, Kind: agent.MadeIssueStep, Closes: true}); err != nil {
			return nil, err
		}
	}
	project := epic.ProjectID
	created := agent.EpicCreated{Epic: epic.IssueID, Project: project, Steps: refs, From: epic.MadeFrom, RevisionID: epic.RevisionID, Incomplete: incomplete}
	if project > 0 {
		created.Columns = agent.EpicColumns{Todo: epic.ColTodo, Doing: epic.ColDoing, Done: epic.ColDone}
	}
	if err := add(createdID, agent.KindEpicCreated, created); err != nil {
		return nil, err
	}
	return events, nil
}

// syncMakingEpics carries on with every epic still being made: a crash or a failed post left it so.
func syncMakingEpics(ctx context.Context) {
	epics, err := anorak_model.MakingEpics(ctx)
	if err != nil {
		log.Error("%s epics being made: %v", logPrefix, err)
		return
	}
	for _, e := range epics {
		repo, err := repo_model.GetRepositoryByID(ctx, e.RepoID)
		if err != nil {
			log.Error("%s repo of epic %d: %v", logPrefix, e.ID, err)
			continue
		}
		if e.MakerTaskID == 0 { // the task is gone: finish with the pieces made
			err = globallock.LockAndDo(ctx, madeIssuesLockKey(repo.ID, e.MakerIndex), func(ctx context.Context) error {
				fresh, has, err := anorak_model.GetAgentEpic(ctx, e.ID)
				if err != nil || !has || fresh.State != anorak_model.EpicMaking {
					return err
				}
				return finishEpic(ctx, repo, nil, fresh, true)
			})
			logAgentError("epic", repo, e.MakerIndex, err)
			continue
		}
		logAgentError("epic", repo, e.MakerIndex, syncEpic(ctx, repo, e.MakerIndex))
	}
}

// epicChecklistBlock is the epic's checklist block: a line per step, ticked once its issue is closed.
func epicChecklistBlock(ctx context.Context, epicIssue *issues_model.Issue, steps []*anorak_model.AgentEpicStep) (string, error) {
	lines := make([]string, 0, len(steps))
	for _, s := range steps {
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return "", err
		}
		box := "[ ]"
		if issue.IsClosed {
			box = "[x]"
		}
		lines = append(lines, fmt.Sprintf("- %s %s", box, pullIssueRef(epicIssue.RepoID, issue)))
	}
	return epicMarkers.block(lines), nil
}

// syncEpicChecklist writes the epic's checklist block as its editor when it is due, and records whether that worked; a
// change during the write leaves it due for the next try or pass.
func syncEpicChecklist(ctx context.Context, epicID int64) error {
	return globallock.LockAndDo(ctx, fmt.Sprintf("anorak_epic_checklist_%d", epicID), func(ctx context.Context) error {
		epic, has, err := anorak_model.GetAgentEpic(ctx, epicID)
		if err != nil || !has || !epicShown(epic) || epic.StepsSeq <= epic.StepsDone && !epic.StepsFailed {
			return err
		}
		writeErr := writeEpicChecklist(ctx, epic)
		if writeErr != nil {
			epic.StepsFailed = true
			if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "steps_failed"); err != nil {
				return err
			}
			return writeErr
		}
		_, err = db.GetEngine(ctx).ID(epic.ID).Where("steps_done = ?", epic.StepsDone).Cols("steps_done", "steps_failed").NoAutoTime().
			Update(&anorak_model.AgentEpic{StepsDone: epic.StepsSeq, StepsFailed: false})
		return err
	})
}

// writeEpicChecklist rewrites the block in the epic's body as its editor, who must still be able to edit it, re-reading
// the body before each try so a person's text outside the markers is kept, and leaving a body that wouldn't change.
func writeEpicChecklist(ctx context.Context, epic *anorak_model.AgentEpic) error {
	editor, err := user_model.GetUserByID(ctx, epic.EditorID)
	if err != nil {
		return err
	}
	issue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
	if err != nil {
		return err
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return err
	}
	if issue.Repo.IsArchived {
		return fmt.Errorf("%s is archived", issue.Repo.FullName())
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, editor)
	if err != nil {
		return err
	}
	if !editor.IsActive || editor.ProhibitLogin || issue.PosterID != editor.ID && !perm.CanWriteIssuesOrPulls(false) {
		return fmt.Errorf("%s can't edit epic %s#%d", editor.Name, issue.Repo.FullName(), issue.Index)
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return err
	}
	block, err := epicChecklistBlock(ctx, issue, steps)
	if err != nil {
		return err
	}
	for range 3 {
		body, changed := epicMarkers.rewrite(issue.Content, block)
		if !changed {
			return nil
		}
		if err := issue_service.ChangeContent(ctx, issue, editor, body, issue.ContentVersion); !errors.Is(err, issues_model.ErrIssueAlreadyChanged) {
			return err
		}
		if issue, err = issues_model.GetIssueByID(ctx, epic.IssueID); err != nil {
			return err
		}
		if err := issue.LoadRepo(ctx); err != nil {
			return err
		}
	}
	return issues_model.ErrIssueAlreadyChanged
}

// syncDueEpicChecklists writes the checklists still due, for every epic: a failed edit, or a change during one.
func syncDueEpicChecklists(ctx context.Context) {
	epics, err := anorak_model.EpicsWithChecklistDue(ctx)
	if err != nil {
		log.Error("%s epic checklists due: %v", logPrefix, err)
		return
	}
	for _, e := range epics {
		if err := syncEpicChecklist(ctx, e.ID); err != nil {
			log.Warn("%s checklist of epic %d: %v", logPrefix, e.ID, err)
		}
	}
}

// epicStepsLeft says which of an incomplete epic's steps are missing, by number.
func epicStepsLeft(epic *anorak_model.AgentEpic, steps []*anorak_model.AgentEpicStep) []int {
	var left []int
	for n := 1; n <= epic.StepCount; n++ {
		if !slices.ContainsFunc(steps, func(s *anorak_model.AgentEpicStep) bool { return s.Number == n && s.IssueID != 0 }) {
			left = append(left, n)
		}
	}
	return left
}
