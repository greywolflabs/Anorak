// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// answerRules are what a heartbeat's answer may hold beyond today's workspace removals.
type answerRules struct {
	savedWork bool // save and remove saved, to a host whose capabilities list ext:save-intake
	// inventory is answers for mirrors and quarantined folders, which only a host that routes them may get: today's
	// cleanup would take a quarantined folder's removal for the live workspace with the same key.
	inventory bool
}

// heartbeatAnswer replaces the people a host maps with its report, unless it couldn't read them, and decides what the
// host should save and remove, in one section under the host's users lock, so no other report changes the snapshot
// between the decision and the save it creates.
func heartbeatAnswer(ctx context.Context, runner *anorak_model.AgentRunner, req *agent.HeartbeatRequest, format int, rules answerRules) (remove []agent.WorkspaceRemoval, save []agent.SaveOrder, err error) {
	err = globallock.LockAndDo(ctx, hostUsersLockKey(runner.ID), func(ctx context.Context) error {
		if beforeHostUsersReplace != nil {
			beforeHostUsersReplace()
		}
		// two overlapping reports must not merge: each replaces the whole snapshot, or two people could share an OS user;
		// a host that couldn't read its config leaves the last one as it was, no fresher
		if !req.UsersUnknown {
			// one write, so a failed sync leaves the old people for the next report to change again
			var tell []int64
			err := db.WithTx(ctx, func(ctx context.Context) error {
				changed, err := anorak_model.ReplaceAgentHostUsers(ctx, runner, req.Users, format)
				if err != nil || !changed {
					return err
				}
				tell, err = syncHostAdminServer(ctx, runner)
				return err
			})
			if errors.Is(err, anorak_model.ErrAgentHostGone) {
				return errRunnerUnauthorized // deleted, such as a retirement finished, while this heartbeat was under way
			} else if err != nil {
				return err
			}
			modelServerChanged(tell...)
		}
		if !runner.Active() && len(req.Inventory) > 0 {
			if err := anorak_model.ObserveAgentHostRetirement(ctx, runner.ID, req.Inventory); err != nil {
				return err
			}
		}
		e, err := newEvaluation(ctx, runner, rules, req.UsersUnknown)
		if err != nil {
			return err
		}
		entries := req.Inventory
		for _, w := range req.Workspaces {
			entries = append(entries, agent.InventoryEntry{WorkspaceReport: w})
		}
		if rules.savedWork && rules.inventory { // first, so the entries reported too see the saves a clear replaced
			for _, entry := range clearsOf(runner, req) {
				if err := e.evaluateClear(ctx, entry); err != nil {
					return err
				}
			}
		}
		for _, entry := range entries {
			if err := e.evaluate(ctx, entry); err != nil {
				return err
			}
		}
		remove, save = e.remove, e.save
		return nil
	})
	return remove, save, err
}

// evaluation decides one heartbeat's answers, reading each repo, setting, person and permission once.
type evaluation struct {
	runner   *anorak_model.AgentRunner
	rules    answerRules
	protocol int
	retiring bool // from the stored host, which a removal may have marked since the caller's copy was read
	// users is the host's snapshot, which says who has which OS user and UID only when valid: a format-3 report, fresh,
	// and read this time.
	users       map[int64]anorak_model.AgentHostUser
	validUsers  bool
	repos       map[int64]*repo_model.Repository // nil for a repo that is gone
	hostIDs     map[[2]int64]int64
	instance    *anorak_model.AgentInstance // for the default host and the built-in host's owner
	people      map[int64]*user_model.User  // nil for a deleted account
	writes      map[[2]int64]bool
	stillServes map[access]bool
	remove      []agent.WorkspaceRemoval
	save        []agent.SaveOrder
}

type access struct {
	repo, person int64
	osUser       string
}

func newEvaluation(ctx context.Context, runner *anorak_model.AgentRunner, rules answerRules, usersUnknown bool) (*evaluation, error) {
	// the stored snapshot's format and age, not the caller's copy of the host, which another request may have outdated
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runner.ID)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errRunnerNotFound
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	var rows []anorak_model.AgentHostUser
	cond := builder.Eq{"host_id": runner.ID}
	if only, ok := hostOnlyMaps(host, instance); ok { // it maps that one person only, whatever it reports
		cond["user_id"] = only
	}
	if err := db.GetEngine(ctx).Where(cond).Find(&rows); err != nil {
		return nil, err
	}
	e := &evaluation{
		runner: runner, rules: rules, protocol: runner.Protocol, retiring: !host.Active(), users: map[int64]anorak_model.AgentHostUser{},
		// a host that couldn't read its config says nothing about who it maps now, however fresh the last report
		validUsers: !usersUnknown && host.UsersFormat == agent.ReportFormat3 && host.UsersUnix > 0 && time.Since(host.UsersUnix.AsTime()) < hostUsersFresh,
		repos:      map[int64]*repo_model.Repository{}, hostIDs: map[[2]int64]int64{}, people: map[int64]*user_model.User{}, instance: instance,
		writes: map[[2]int64]bool{}, stillServes: map[access]bool{},
	}
	for _, r := range rows {
		e.users[r.UserID] = r
	}
	return e, nil
}

// evaluate decides one entry, in a fixed order, and only where the server's evidence says the host was given work for
// that person in that repo: a deleted repo's goes without a save, a quarantined folder waits for its admin, a save
// already made is carried on, a permanent change saves the work, and a finished task's folder goes. A read error fails
// the whole heartbeat rather than read as an absence.
func (e *evaluation) evaluate(ctx context.Context, entry agent.InventoryEntry) error {
	r := entry.WorkspaceReport
	if r.Person == 0 || entry.State == "refused" {
		return nil // an unattributed mirror, or one kept only to say why it wasn't made
	}
	if (r.Kind == agent.WorkspaceMirror || entry.Quarantine != "") && !e.rules.inventory {
		return nil
	}
	evidence, has, err := anorak_model.GetAgentHostWorkspace(ctx, e.runner.ID, r.Repo, r.Person)
	if err != nil || !has {
		return err
	}
	repo, err := e.repo(ctx, r.Repo)
	if err != nil {
		return err
	}
	if evidence.RepoDeleted || repo == nil {
		e.removal(entry, agent.RemovalRepoDeleted, nil)
		return nil
	}
	if entry.Quarantine != "" {
		return nil
	}
	if done, err := e.existingSave(ctx, entry); done || err != nil {
		return err
	}
	reason, err := e.permanentChange(ctx, repo, r)
	if err != nil {
		return err
	}
	if reason != "" {
		return e.startSave(ctx, entry, reason)
	}
	return e.taskDone(ctx, repo, r)
}

// existingSave carries on a save already made for exactly this generation, whatever happened since: access coming
// back never cancels it, and a bound generation never takes task_done.
func (e *evaluation) existingSave(ctx context.Context, entry agent.InventoryEntry) (bool, error) {
	save, has, err := anorak_model.GetAgentSaveBySubject(ctx, anorak_model.AgentSaveSubjectKey(e.runner.ID, entry.WorkspaceReport))
	if err != nil || !has {
		return false, err
	}
	e.answerSave(entry, save)
	return true, nil
}

// answerSave carries on the entry's save as it stands: ordered while pending, the entry removed on its receipt once
// done, or for a deleted repo once cancelled (never for a save of no one's, which a deleted repo's rule doesn't reach).
func (e *evaluation) answerSave(entry agent.InventoryEntry, save *anorak_model.AgentSave) {
	switch save.State {
	case anorak_model.SaveCancelled:
		if save.UserID != 0 {
			e.removal(entry, agent.RemovalRepoDeleted, nil)
		}
	case anorak_model.SavePending:
		e.order(save)
	case anorak_model.SaveComplete:
		e.removal(entry, agent.RemovalSaved, agentSaveReceipt(save))
	case anorak_model.SaveEmpty:
		e.removal(entry, agent.RemovalSaved, &agent.SaveReceipt{Operation: save.Operation, Empty: true})
	}
}

// clearsOf is what the server takes of a heartbeat's clears: all of them when valid, otherwise none, with a log line,
// never failing the heartbeat.
func clearsOf(runner *anorak_model.AgentRunner, req *agent.HeartbeatRequest) []agent.InventoryEntry {
	if len(req.Clears) == 0 {
		return nil
	}
	if err := agent.ValidateClears(req.Clears); err != nil || agent.FormatOf(req.ReportFormat) != agent.ReportFormat3 {
		log.Warn("agent host %d sent clears the server doesn't take: %v", runner.ID, err)
		return nil
	}
	return req.Clears
}

// evaluateClear answers an entry the host's admin cleared: it is saved, reason cleared, under a new operation for each
// higher attempt, and goes only on that save's receipt. A clear asks for nothing else: a deleted repo's entry goes as
// the deleted repo's rule says, as when it is only reported. A mirror no one could be told of is saved as no one's.
func (e *evaluation) evaluateClear(ctx context.Context, entry agent.InventoryEntry) error {
	r := entry.WorkspaceReport
	if entry.State == "refused" || !e.savesAllowed() {
		return nil // a refused mirror only reports why it wasn't made: nothing of anyone's is behind it
	}
	if r.Person != 0 {
		evidence, has, err := anorak_model.GetAgentHostWorkspace(ctx, e.runner.ID, r.Repo, r.Person)
		if err != nil || !has {
			return err
		}
		if repo, err := e.repo(ctx, r.Repo); err != nil {
			return err
		} else if evidence.RepoDeleted || repo == nil {
			e.removal(entry, agent.RemovalRepoDeleted, nil)
			return nil
		}
	}
	var supersede *anorak_model.AgentSave
	if entry.Quarantine != "" && agent.ValidOperation(entry.Operation) { // the save the folder carried from the workspace it was
		old, has, err := anorak_model.GetAgentSaveByOperation(ctx, entry.Operation)
		if err != nil {
			return err
		}
		if has && old.HostID == e.runner.ID && old.SubjectKey == anorak_model.AgentSaveSubjectKey(e.runner.ID, r) {
			supersede = old
		}
	}
	save, err := ensureAgentSave(ctx, e.runner, entry, agent.SaveCleared, nil, supersede)
	switch {
	case errors.Is(err, errSaveRepoDeleted):
		if r.Person != 0 {
			e.removal(entry, agent.RemovalRepoDeleted, nil)
		}
		return nil
	case errors.Is(err, errSaveNoEvidence), errors.Is(err, errSaveBadArguments):
		return nil
	case err != nil:
		return err
	}
	e.answerSave(entry, save)
	return nil
}

// savesAllowed is whether the answer may hold save and remove saved: the gate is open and the host speaks protocol 3.
func (e *evaluation) savesAllowed() bool {
	return e.rules.savedWork && e.protocol >= agent.ReportFormat3
}

func (e *evaluation) order(save *anorak_model.AgentSave) {
	if !e.savesAllowed() {
		return
	}
	if slices.ContainsFunc(e.save, func(o agent.SaveOrder) bool { return o.Operation == save.Operation }) {
		return
	}
	subject := agent.WorkspaceReport{Person: save.UserID, OSUser: save.OSUser, OSUID: save.OSUID, Repo: save.RepoID, Kind: save.Kind, Task: save.Task, Gen: save.Gen}
	e.save = append(e.save, agent.SaveOrder{Subject: subject, Quarantine: save.Quarantine, Reason: save.Reason, Operation: save.Operation, Token: AgentSaveToken(e.runner, save.Operation, time.Now())})
}

func (e *evaluation) removal(entry agent.InventoryEntry, reason agent.RemovalReason, receipt *agent.SaveReceipt) {
	rm := agent.WorkspaceRemoval{WorkspaceReport: entry.WorkspaceReport, Quarantine: entry.Quarantine, Reason: reason}
	if slices.ContainsFunc(e.remove, func(o agent.WorkspaceRemoval) bool {
		return o.WorkspaceReport == rm.WorkspaceReport && o.Quarantine == rm.Quarantine
	}) {
		return // an entry both reported and cleared is answered once
	}
	if reason == agent.RemovalSaved {
		if !e.savesAllowed() {
			return
		}
		rm.Operation, rm.Disposition = receipt.Operation, receipt
	}
	e.remove = append(e.remove, rm)
}

// startSave makes the save a permanent change asks for, only through the gate: a suppressed save answers nothing,
// never task_done. Its tasks come from the host's frozen list, not from the report.
func (e *evaluation) startSave(ctx context.Context, entry agent.InventoryEntry, reason agent.SaveReason) error {
	if !e.savesAllowed() || !agent.ValidSaveSubject(entry.WorkspaceReport) {
		return nil
	}
	save, err := EnsureAgentSave(ctx, e.runner, entry.WorkspaceReport, reason, nil)
	switch {
	case errors.Is(err, errSaveRepoDeleted):
		e.removal(entry, agent.RemovalRepoDeleted, nil) // the repo was deleted since the evidence was read
		return nil
	case errors.Is(err, errSaveNoEvidence):
		return nil
	case err != nil:
		return err
	}
	e.order(save)
	return nil
}

// permanentChange is the first change, in a fixed order, that means the host keeps the person's work in the repo for
// nothing: the host is retiring, so everything it holds is saved, mapped or not; the repo was transferred where the
// host can't serve it, or the person's tasks there moved to another host (or none), such as the repo switching
// between its host and each person's own; the host maps
// the person to another OS user or UID, or not at all; the account was deleted; or the person can't write Code there
// anymore. What can come back is not one: an archived repo, a disabled Code unit, Agents off, a disabled account, an OS
// account that can't be resolved. The mapping counts only from a valid snapshot, so it defers otherwise.
func (e *evaluation) permanentChange(ctx context.Context, repo *repo_model.Repository, r agent.WorkspaceReport) (agent.SaveReason, error) {
	if e.retiring {
		return agent.SaveRetired, nil
	}
	hostID, err := e.hostID(ctx, repo.ID, r.Person)
	if err != nil {
		return "", err
	}
	switch {
	case hostID == e.runner.ID && !IsPersonHost(e.runner) && !hostLevelFits(e.runner, repo): // a person's host fits by the repo's choice
		return agent.SaveTransferred, nil
	case hostID != e.runner.ID:
		return agent.SaveMoved, nil
	}
	if e.validUsers {
		u, mapped := e.users[r.Person]
		switch {
		case !mapped:
			return agent.SaveRemoved, nil
		case u.OSUser != r.OSUser || u.OSUID >= 0 && u.OSUID != r.OSUID:
			return agent.SaveRemapped, nil
		}
	}
	person, err := e.person(ctx, r.Person)
	if err != nil {
		return "", err
	}
	if person == nil {
		return agent.SaveRemoved, nil
	}
	key := [2]int64{repo.ID, person.ID}
	write, known := e.writes[key]
	if !known {
		if write, err = keepsCodeWrite(ctx, repo, person); err != nil {
			return "", err
		}
		e.writes[key] = write
	}
	if !write {
		return agent.SaveRemoved, nil
	}
	return "", nil
}

var completedWorkspaceGrace = 7 * 24 * time.Hour // a completed task keeps its folders for a reopen (TJ); any change restarts it

// taskDone removes a deleted task's build and planning folders, or a completed one's after completedWorkspaceGrace
// unchanged, while the repo still uses this host, which still maps the person to the OS user that made them, and the
// person can still run agents there.
func (e *evaluation) taskDone(ctx context.Context, repo *repo_model.Repository, r agent.WorkspaceReport) error {
	if r.Kind != agent.WorkspaceBuild && r.Kind != agent.WorkspacePlan {
		return nil
	}
	key := access{r.Repo, r.Person, r.OSUser}
	allowed, known := e.stillServes[key]
	if !known {
		var err error
		if allowed, err = e.serves(ctx, repo, r); err != nil {
			return err
		}
		e.stillServes[key] = allowed
	}
	if !allowed {
		return nil
	}
	task, has, err := anorak_model.GetAgentTask(ctx, r.Repo, r.Task)
	if err != nil {
		return err
	}
	if !has || task.Status == agent.StatusDone && time.Since(task.UpdatedUnix.AsTime()) >= completedWorkspaceGrace {
		e.removal(agent.InventoryEntry{WorkspaceReport: r}, agent.RemovalTaskDone, nil)
	}
	return nil
}

func (e *evaluation) serves(ctx context.Context, repo *repo_model.Repository, r agent.WorkspaceReport) (bool, error) {
	if host, err := hostFor(ctx, repo, r.Person); err != nil || host == nil || host.ID != e.runner.ID {
		return false, err
	}
	if u, mapped := e.users[r.Person]; !mapped || u.OSUser != r.OSUser {
		return false, nil
	}
	person, err := e.person(ctx, r.Person)
	if err != nil || person == nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, person)
	if err != nil {
		return false, err
	}
	return CanRunAgents(ctx, person, perm, repo)
}

func (e *evaluation) repo(ctx context.Context, id int64) (*repo_model.Repository, error) {
	if repo, known := e.repos[id]; known {
		return repo, nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, id)
	if repo_model.IsErrRepoNotExist(err) {
		repo, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.repos[id] = repo
	return repo, nil
}

// hostID is the host the repo's settings give the person's tasks, even one they can't use anymore, as hostIDFor.
func (e *evaluation) hostID(ctx context.Context, repoID, personID int64) (int64, error) {
	key := [2]int64{repoID, personID}
	if id, known := e.hostIDs[key]; known {
		return id, nil
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repoID)
	if err != nil {
		return 0, err
	}
	id, err := hostIDFor(ctx, s, e.instance, personID)
	if err != nil {
		return 0, err
	}
	e.hostIDs[key] = id
	return id, nil
}

func (e *evaluation) person(ctx context.Context, id int64) (*user_model.User, error) {
	if u, known := e.people[id]; known {
		return u, nil
	}
	u, err := user_model.GetUserByID(ctx, id)
	if user_model.IsErrUserNotExist(err) {
		u, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.people[id] = u
	return u, nil
}

// keepsCodeWrite reports whether a person can write Code in a repo, as though its Code unit were enabled: disabling
// the unit, archiving the repo or the person's account being disabled can all be undone, and none of them is losing
// access. Owners, admins, collaborators, teams and the unit's public access count as they always do.
func keepsCodeWrite(ctx context.Context, repo *repo_model.Repository, person *user_model.User) (bool, error) {
	var units []*repo_model.RepoUnit
	if err := db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Find(&units); err != nil {
		return false, err
	}
	if !slices.ContainsFunc(units, func(u *repo_model.RepoUnit) bool { return u.Type == unit_model.TypeCode }) {
		units = append(units, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeCode})
	}
	enabled := *repo // a copy, so the unit added here reaches no one else
	enabled.Units = units
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, &enabled, person)
	if err != nil {
		return false, err
	}
	return perm.CanWrite(unit_model.TypeCode), nil
}

// saveLimits are the server's limits on a saved bundle, which a protocol-3 host checks before it uploads anything.
func saveLimits() *agent.SaveLimits {
	return &agent.SaveLimits{MaxSize: setting.AnorakAgents.SavedWorkMaxSize, MaxObjectSize: setting.AnorakAgents.SavedWorkMaxObjectSize}
}
