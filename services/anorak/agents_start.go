// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// The codes for why a repo's agent host can't start a task for the person, as the create refuses one.
const (
	StartNoHost       = "no_host"
	StartNoOwnHost    = "no_own_host" // the repo runs agents in each person's own host, and the person has none yet
	StartNotMapped    = "not_mapped"
	StartNoEngines    = "no_engines"
	StartNotConnected = "not_connected"
)

// repoStartCode is why the agent host of the person's tasks in the repo can't run one whatever the engine, "" when it
// may: there is none, or its latest report doesn't list them.
func repoStartCode(ctx context.Context, repo *repo_model.Repository, userID int64) (string, error) {
	host, err := hostFor(ctx, repo, userID)
	if err != nil {
		return "", err
	}
	if host == nil {
		personal, err := RepoRunsPersonal(ctx, repo)
		return util.Iif(personal, StartNoOwnHost, StartNoHost), err
	}
	listed, err := hostLists(ctx, host, userID)
	if err != nil || !listed {
		return StartNotMapped, err
	}
	return "", nil
}

// RepoStart is what Home's prompt box offers for a repo: its host's engines with the doer's sign-in to each, and the
// code for why no task can start there, "" when one can. A host that doesn't list the doer shows them no engines.
type RepoStart struct {
	Engines []RepoEngine
	Code    string
}

// RepoStartState reads the repo's RepoStart for the doer, who may run its agents.
func RepoStartState(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (*RepoStart, error) {
	code, err := repoStartCode(ctx, repo, doer.ID)
	if err != nil {
		return nil, err
	}
	if code != "" {
		return &RepoStart{Code: code}, nil
	}
	engines, err := RepoAgentEngines(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	start := &RepoStart{Engines: engines}
	switch {
	case len(engines) == 0:
		start.Code = StartNoEngines
	case !slices.ContainsFunc(engines, func(e RepoEngine) bool { return e.Connected }):
		start.Code = StartNotConnected
	}
	return start, nil
}

// LatestDrivenTaskRepo is the repo, of those given, of the latest task the person drives, 0 with none.
func LatestDrivenTaskRepo(ctx context.Context, userID int64, repoIDs []int64) (int64, error) {
	if len(repoIDs) == 0 {
		return 0, nil
	}
	var task anorak_model.AgentTask
	has, err := db.GetEngine(ctx).Where(builder.Eq{"driver_id": userID}.And(builder.In("repo_id", repoIDs))).Desc("id").Cols("repo_id").Get(&task)
	if err != nil || !has {
		return 0, err
	}
	return task.RepoID, nil
}
