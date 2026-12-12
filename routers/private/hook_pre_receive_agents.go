// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"errors"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git/gitcmd"
	anorak_service "gitea.dev/services/anorak"
)

// preReceiveAgentPush applies an agent push token's limits to the whole push, before the ordinary checks that still
// follow: only the task branch, or the task's branch in a linked CI repo, only updated and only fast-forward, also where
// the branch is unprotected, only while the attempt holds its lease, and never changing the fleet repo's runners/.
func preReceiveAgentPush(ctx *preReceiveContext) bool {
	repo := ctx.Repo.Repository
	_, branch, err := anorak_service.CheckAgentGitAccessBranch(ctx, repo, ctx.Doer, ctx.opts.AnorakAttempt, true)
	if err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.PrivateUserErrorf(http.StatusForbidden, "%s", ae.Msg)
		} else {
			ctx.PrivateInternalErrorf("CheckAgentGitAccessBranch: %v", err)
		}
		return false
	}
	empty := ctx.Repo.GetObjectFormat().EmptyObjectID().String()
	for i, ref := range ctx.opts.RefFullNames {
		oldID, newID := ctx.opts.OldCommitIDs[i], ctx.opts.NewCommitIDs[i]
		if !ref.IsBranch() || ref.BranchName() != branch || oldID == empty || newID == empty {
			ctx.PrivateUserErrorf(http.StatusForbidden, "an agent push token only updates %s, and never creates or deletes a ref", branch)
			return false
		}
		behind, _, err := gitcmd.NewCommand("rev-list", "--max-count=1").AddDynamicArguments(oldID, "^"+newID).
			WithEnv(ctx.env).WithRepo(repo).RunStdString(ctx)
		if err != nil {
			ctx.PrivateInternalErrorf("rev-list %s ^%s: %v", oldID, newID, err)
			return false
		}
		if behind != "" {
			ctx.PrivateUserErrorf(http.StatusForbidden, "an agent push token only fast-forwards %s", branch)
			return false
		}
		changes, fleetErr := agentPushChangesFleet(ctx, oldID, newID)
		if fleetErr != nil {
			ctx.PrivateInternalErrorf("agentPushChangesFleet: %v", fleetErr)
			return false
		}
		if changes {
			ctx.PrivateUserErrorf(http.StatusForbidden, "change runner templates and the fleet in your task's fleet draft with draft_runner_template")
			return false
		}
	}
	return true
}

// agentPushChangesFleet reports whether a push to the fleet repo changes runners/ in what its branch would merge: the
// tree against its merge base with the default branch, and any pushed commit outside that branch, which a rebase merge
// replays one by one. Merging the default branch in still goes through.
func agentPushChangesFleet(ctx *preReceiveContext, oldID, newID string) (bool, error) {
	repo := ctx.Repo.Repository
	if id, err := anorak_model.GetFleetRepoID(ctx, 0); err != nil || id != repo.ID {
		return false, err
	}
	run := func(cmd *gitcmd.Command) (string, error) {
		out, _, err := cmd.WithEnv(ctx.env).WithRepo(repo).RunStdString(ctx)
		return strings.TrimSpace(out), err
	}
	def := "refs/heads/" + repo.DefaultBranch
	touched, err := run(gitcmd.NewCommand("log", "--full-history", "--no-merges", "--format=%H", "--max-count=1").
		AddDynamicArguments(newID, "^"+oldID, "^"+def).AddDashesAndList(runnerfleet.Dir))
	if err != nil || touched != "" {
		return touched != "", err
	}
	base, err := run(gitcmd.NewCommand("merge-base").AddDynamicArguments(newID, def))
	if err != nil {
		return false, err
	}
	entry := func(rev string) (string, error) { // runners/'s own tree line, "" when there is none
		return run(gitcmd.NewCommand("ls-tree").AddDynamicArguments(rev).AddDashesAndList(runnerfleet.Dir))
	}
	now, err := entry(newID)
	if err != nil {
		return false, err
	}
	was, err := entry(base)
	return was != now, err
}
