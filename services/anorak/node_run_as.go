// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	"gitea.dev/services/cron"
)

// NodeRunAsError is why a node can't run as anyone, worded as the node's failure.
type NodeRunAsError struct{ Message string }

func (e *NodeRunAsError) Error() string { return e.Message }

func runAsErr(format string, args ...any) error {
	return &NodeRunAsError{Message: fmt.Sprintf(format, args...)}
}

// ReadNodeDefinition reads a node of a CI repo's pipeline file at a commit. A file or node that isn't there is
// util.ErrNotExist.
func ReadNodeDefinition(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, file, node string) (*pipeline.NodeDefinition, error) {
	if !pipeline.IsPipelinePath(file) {
		return nil, util.NewNotExistErrorf("%s isn't a pipeline file", file)
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	return readNodeDefinition(ctx, gitRepo, commit, file, node)
}

func readNodeDefinition(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, file, node string) (*pipeline.NodeDefinition, error) {
	read := pipelineFileReader(ctx, gitRepo, commit)
	content, err := read(file)
	if err != nil {
		return nil, err
	}
	def, err := pipeline.ResolveNodeDefinition(file, content, node, commit.ID.String())
	if errors.Is(err, pipeline.ErrNoSuchNode) {
		return nil, util.NewNotExistErrorf("%s has no node %s", file, node)
	}
	return def, err
}

// NodeActor is who a node of an Actions run runs as: the writer who approved the run, else the person who started it,
// else the person its when-no-starter names, whose Run as OK, on any branch or tag, must be for the node as it is at
// the run's CI commit. A node test runs only as its tester, a draft run only as the person trying it. file is the
// pipeline file the node is in. A NodeRunAsError says why there's nobody.
func NodeActor(ctx context.Context, run *actions_model.ActionRun, file, node string) (*user_model.User, error) {
	if run.ID != 0 {
		test, err := anorak_model.GetNodeTestByActionRun(ctx, run.ID)
		if err != nil {
			return nil, err
		}
		if test != nil { // what a test runs, unsaved changes too, is no version anyone OKed
			if run.ApprovedBy != test.DoerID || run.TriggerUserID != test.DoerID {
				return nil, runAsErr("A node test runs only as the person testing it, never with someone else's Run as OK")
			}
			return person(ctx, test.DoerID, "the person testing this node")
		}
		if r, ok, err := RunOfActionRun(ctx, run); err != nil {
			return nil, err
		} else if ok && r.Draft {
			return draftRunActor(ctx, run, r, file, node)
		}
	}
	if run.ApprovedBy > 0 { // Anorak's own approval, as of a Before publishing run, is nobody's
		return person(ctx, run.ApprovedBy, "the writer who approved this run")
	}
	if run.TriggerUserID > 0 {
		u, err := person(ctx, run.TriggerUserID, "the person who started this run")
		if err != nil || u.IsIndividual() {
			return u, err
		}
		// a bot's run, like a scheduled one, has no person behind it
	}
	ciRepo, err := repo_model.GetRepositoryByID(ctx, run.WorkflowRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, runAsErr("the pipeline repo is gone")
	} else if err != nil {
		return nil, err
	}
	def, err := ReadNodeDefinition(ctx, ciRepo, run.WorkflowCommitSHA, file, node)
	if unreadableDefinition(err) {
		return nil, runAsErr("%s: %v", file, err)
	} else if err != nil {
		return nil, err
	}
	if def.WhenNoStarter == "" {
		return nil, runAsErr("No person started this run, and the node has no when-no-starter")
	}
	u, err := user_model.GetUserByName(ctx, def.WhenNoStarter)
	if user_model.IsErrUserNotExist(err) {
		return nil, runAsErr("when-no-starter names %s, who doesn't exist", def.WhenNoStarter)
	} else if err != nil {
		return nil, err
	}
	oks, err := anorak_model.ListNodeRunAsOKsOf(ctx, ciRepo.ID, file, node, u.ID)
	if err != nil {
		return nil, err
	}
	if len(oks) == 0 {
		return nil, runAsErr("%s hasn't given this node their Run as OK", u.Name)
	}
	if reads, err := readsCode(ctx, u, ciRepo); err != nil {
		return nil, err
	} else if !reads {
		for _, ok := range oks {
			if err := anorak_model.DeleteNodeRunAsOK(ctx, ok.ID); err != nil {
				return nil, err
			}
		}
		return nil, runAsErr("%s can't read %s any more, so their Run as OK is gone", u.Name, ciRepo.FullName())
	}
	// the hash is of the commit, so a match is the version they OKed or pushed, whichever branch it was on
	if !slices.ContainsFunc(oks, func(ok *anorak_model.NodeRunAsOK) bool { return ok.Hash == def.Hash }) {
		return nil, runAsErr("%s's Run as OK is for another version of this node", u.Name)
	}
	return u, nil
}

// draftRunActor is who a node of a draft run runs as: only the person trying the draft, never with someone's Run as OK.
// A node set to act as someone else when nobody starts it fails, since the try can't show how it runs as them.
func draftRunActor(ctx context.Context, run *actions_model.ActionRun, r *anorak_model.Run, file, node string) (*user_model.User, error) {
	if run.TriggerUserID != r.TriggerUserID || run.ApprovedBy != 0 && run.ApprovedBy != r.TriggerUserID {
		return nil, runAsErr("A draft run runs only as the person trying it")
	}
	u, err := person(ctx, r.TriggerUserID, "the person trying this draft")
	if err != nil {
		return nil, err
	}
	ciRepo, err := repo_model.GetRepositoryByID(ctx, run.WorkflowRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, runAsErr("the pipeline repo is gone")
	} else if err != nil {
		return nil, err
	}
	def, err := ReadNodeDefinition(ctx, ciRepo, run.WorkflowCommitSHA, file, node)
	if unreadableDefinition(err) {
		return nil, runAsErr("%s: %v", file, err)
	} else if err != nil {
		return nil, err
	}
	if def.WhenNoStarter != "" && !strings.EqualFold(def.WhenNoStarter, u.Name) {
		return nil, runAsErr("A draft run acts only as %s, and this node is set to act as %s", u.Name, def.WhenNoStarter)
	}
	return u, nil
}

// unreadableDefinition reports whether err is about the node's files, not about reading them.
func unreadableDefinition(err error) bool {
	return errors.Is(err, util.ErrNotExist) || errors.Is(err, ErrPipelineFileTooLarge) || errors.Is(err, pipeline.ErrBadDefinition) || git.IsErrNotExist(err)
}

func person(ctx context.Context, id int64, who string) (*user_model.User, error) {
	u, err := user_model.GetUserByID(ctx, id)
	if user_model.IsErrUserNotExist(err) {
		return nil, runAsErr("%s is gone", who)
	}
	return u, err
}

func readsCode(ctx context.Context, u *user_model.User, repo *repo_model.Repository) (bool, error) {
	if !u.IsActive || u.ProhibitLogin {
		return false, nil
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, u)
	return err == nil && perm.CanRead(unit_model.TypeCode), err
}

// CheckNodeActor checks that u may still run the node's model on the run's code repo: they read its code, may run its
// agents, its agent host maps them and they're signed in to the engine there, or its model server of theirs answers.
// A NodeRunAsError says what's missing.
func CheckNodeActor(ctx context.Context, u *user_model.User, codeRepo *repo_model.Repository, m agent.AIModel) error {
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, codeRepo, u)
	if err != nil {
		return err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return runAsErr("%s can't read %s", u.Name, codeRepo.FullName())
	}
	if can, err := CanRunAgents(ctx, u, perm, codeRepo); err != nil {
		return err
	} else if !can {
		return runAsErr("%s can't run agents in %s", u.Name, codeRepo.FullName())
	}
	code, err := repoStartCode(ctx, codeRepo, u.ID)
	if err != nil {
		return err
	}
	switch code {
	case StartNoHost:
		return runAsErr("Connect your agents: %s has no agent host", codeRepo.FullName())
	case StartNoOwnHost:
		return runAsErr("Connect your agents: %s runs agents in each person's own container, and %s has none yet", codeRepo.FullName(), u.Name)
	case StartNotMapped:
		return runAsErr("Connect your agents: %s's agent host has no account for %s", codeRepo.FullName(), u.Name)
	}
	engines, err := RepoAgentEngines(ctx, codeRepo, u)
	if err != nil {
		return err
	}
	if RunsOn(engines, m) {
		return nil
	}
	if m.Server != "" {
		return runAsErr("Connect your agents: %s's model server %s isn't set up for %s, or doesn't answer, on %s's agent host", u.Name, m.Server, m.Engine, codeRepo.FullName())
	}
	return runAsErr("Connect your agents: %s isn't signed in to %s on %s's agent host", u.Name, m.Engine, codeRepo.FullName())
}

// ErrRunAsRefMoved is an OK for a version the ref no longer points at.
var ErrRunAsRefMoved = errors.New("the ref moved since the node was shown")

// OKNodeRunAs records doer's OK for the node to run as them when no person starts its run, for the node as it is at
// commit, which the ref must still resolve to (else ErrRunAsRefMoved). The OK is for that branch, or for the tags; a
// commit's is for the default branch. Their OK of another version there is moved to this one. doer must write the CI
// repo's code. It holds the CI repo's lock, so a push's reconcile sees every OK given before the ref moved.
func OKNodeRunAs(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, refType, ref, commit, file, node string) error {
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, ciRepo, doer)
	if err != nil {
		return err
	}
	if !perm.CanWrite(unit_model.TypeCode) {
		return util.NewPermissionDeniedErrorf("only those who write %s may give a Run as OK", ciRepo.FullName())
	}
	release, err := globallock.Lock(ctx, anorak_model.NodeRunAsLockKey(ciRepo.ID))
	if err != nil {
		return err
	}
	defer release()
	resolved, err := ResolvePipelineRef(ctx, ciRepo, refType, ref)
	if err != nil {
		return err
	}
	if resolved.Commit != commit {
		return ErrRunAsRefMoved
	}
	def, err := ReadNodeDefinition(ctx, ciRepo, commit, file, node)
	if err != nil {
		return err
	}
	onType, on := RunAsRef(ciRepo, resolved)
	return anorak_model.SaveNodeRunAsOK(ctx, &anorak_model.NodeRunAsOK{OwnerID: ciRepo.OwnerID, CIRepoID: ciRepo.ID, File: file, Node: node, UserID: doer.ID, RefType: onType, Ref: on, Hash: def.Hash})
}

// RunAsRef is the branch, or the tags, whose Run as OKs a page at ref gives and lists: a commit has no branch, so it's
// the default branch's, as production.
func RunAsRef(ciRepo *repo_model.Repository, ref PipelineRef) (refType, name string) {
	switch ref.Type {
	case "branch":
		return anorak_model.RunAsOnBranch, ref.Name
	case "tag":
		return anorak_model.RunAsOnTag, ref.Name
	}
	return anorak_model.RunAsOnBranch, ciRepo.DefaultBranch
}

// reconcileNodeRunAsOKs follows a push to a CI repo's branch or tag, which touches only the OKs given on that branch,
// or for a tag, on the tags. An OK for a node the push changed moves to the new version when the pusher (or the
// merger, whose merge is the push) is its holder, and is deleted otherwise, also when the pusher is unknown. A push
// that leaves a node as it was, or brings the version OKed, changes nothing. An OK it can't check is deleted, so a
// failure never leaves one standing that the push revoked.
func reconcileNodeRunAsOKs(ctx context.Context, pusher *user_model.User, ciRepo *repo_model.Repository, ref git.RefName, oldSHA, newSHA string) error {
	if !isRealCommitID(newSHA) {
		return nil // a deleted ref's OKs go with DeleteRef
	}
	refType, name, ok := runAsRefOf(ref)
	if !ok {
		return nil // no OK is given on any other ref
	}
	release, err := globallock.Lock(ctx, anorak_model.NodeRunAsLockKey(ciRepo.ID))
	if err != nil {
		return err
	}
	defer release()
	oks, err := anorak_model.ListNodeRunAsOKs(ctx, ciRepo.ID, refType, name, "", "")
	if err != nil || len(oks) == 0 {
		return err
	}
	var errs []error
	settle := func(ok *anorak_model.NodeRunAsOK, why error) {
		log.Info("%s Run as OK of user %d for %s %s cleared: %v", logPrefix, ok.UserID, ok.File, ok.Node, why)
		if err := anorak_model.DeleteNodeRunAsOK(ctx, ok.ID); err != nil {
			errs = append(errs, err)
		}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	var newCommit, oldCommit *git.Commit
	if err == nil {
		defer closer.Close()
		newCommit, err = gitRepo.GetCommit(ctx, newSHA)
	}
	if err == nil && isRealCommitID(oldSHA) {
		if oldCommit, err = gitRepo.GetCommit(ctx, oldSHA); git.IsErrNotExist(err) {
			oldCommit, err = nil, nil
		}
	}
	if err != nil {
		for _, ok := range oks {
			settle(ok, err)
		}
		return errors.Join(append(errs, err)...)
	}
	hashAt := func(commit *git.Commit, ok *anorak_model.NodeRunAsOK) (string, error) {
		def, err := readNodeDefinition(ctx, gitRepo, commit, ok.File, ok.Node)
		if unreadableDefinition(err) {
			return "", nil // a version that doesn't read is no version anyone OKed
		} else if err != nil {
			return "", err
		}
		return def.Hash, nil
	}
	for _, ok := range oks {
		now, err := hashAt(newCommit, ok)
		before := ""
		if err == nil && oldCommit != nil {
			before, err = hashAt(oldCommit, ok)
		}
		switch {
		case err != nil:
			settle(ok, err)
		case now == ok.Hash || oldCommit != nil && before == now:
		case pusher != nil && pusher.ID == ok.UserID && now != "":
			if err := anorak_model.MoveNodeRunAsOK(ctx, ok.ID, ok.Hash, now, name); err != nil {
				settle(ok, err)
			}
		default:
			settle(ok, fmt.Errorf("a push to %s changed it", ciRepo.FullName()))
		}
	}
	return errors.Join(errs...)
}

// runAsRefOf is the Run as ref type and name of a pushed branch or tag; no other ref has OKs.
func runAsRefOf(ref git.RefName) (refType, name string, ok bool) {
	switch {
	case ref.IsBranch():
		return anorak_model.RunAsOnBranch, ref.BranchName(), true
	case ref.IsTag():
		return anorak_model.RunAsOnTag, ref.TagName(), true
	}
	return "", "", false
}

// dropNodeRunAsOKsOnRef deletes the OKs given on a CI repo's branch or tag, which was deleted. A renamed branch's
// were moved to its new name before its old name's DeleteRef.
func dropNodeRunAsOKsOnRef(ctx context.Context, ciRepo *repo_model.Repository, ref git.RefName) error {
	refType, name, ok := runAsRefOf(ref)
	if !ok {
		return nil
	}
	release, err := globallock.Lock(ctx, anorak_model.NodeRunAsLockKey(ciRepo.ID))
	if err != nil {
		return err
	}
	defer release()
	return anorak_model.DeleteNodeRunAsOKsOnRef(ctx, ciRepo.ID, refType, name)
}

// registerSweepNodeRunAsTask is replaced in tests, which load no locale for the task's name.
var registerSweepNodeRunAsTask = func() error {
	return cron.RegisterTask("anorak_sweep_node_run_as", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 24h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return SweepNodeRunAsOKs(ctx) })
}

// SweepNodeRunAsOKs deletes the Run as OKs whose holder can't read their CI repo's code any more, or whose repo or
// holder is gone. A node's run checks this too; the sweep keeps the node page's list true.
func SweepNodeRunAsOKs(ctx context.Context) error {
	return anorak_model.IterateNodeRunAsOKs(ctx, func(ctx context.Context, ok *anorak_model.NodeRunAsOK) error {
		keep, err := nodeRunAsOKHolds(ctx, ok)
		if err != nil || keep {
			return err
		}
		return anorak_model.DeleteNodeRunAsOK(ctx, ok.ID)
	})
}

func nodeRunAsOKHolds(ctx context.Context, ok *anorak_model.NodeRunAsOK) (bool, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, ok.CIRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	u, err := user_model.GetUserByID(ctx, ok.UserID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return readsCode(ctx, u, repo)
}
