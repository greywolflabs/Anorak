// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/services/audit"
	repo_service "gitea.dev/services/repository"
)

// fleetRepoPrefix starts the hidden fleet repo's name, fleet-<6 hex>, picked once, so a person's own fleet repo never
// clashes with one they can't see
const fleetRepoPrefix = "fleet-"

// FleetRepoSuffix picks the 6 hex digits after fleet-; tests swap it to make names clash
var FleetRepoSuffix = func() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// pickFleetRepoName is a fleet-<6 hex> name free at owner, from a few random picks
func pickFleetRepoName(ctx context.Context, owner *user_model.User) (string, error) {
	for range 5 {
		name := fleetRepoPrefix + FleetRepoSuffix()
		if has, err := repo_model.IsRepositoryModelExist(ctx, owner, name); err != nil {
			return "", err
		} else if has {
			continue
		}
		if exists, err := git.IsRepositoryExist(ctx, gitrepo.CodeRepoByName(owner.Name, name)); err != nil {
			return "", err
		} else if exists {
			continue
		}
		return name, nil
	}
	return "", fmt.Errorf("no free %s<hex> name at %s", fleetRepoPrefix, owner.Name)
}

// makeFleetRepo makes owner's hidden private fleet repo, empty, or adopts the one a cut-short making already created:
// its owner and name are saved before it is created. The caller saves it as the fleet's (or the one being copied
// into) and clears the making in one write. Called under the fleet lock.
func makeFleetRepo(ctx context.Context, owner *user_model.User, objectFormat string) (*repo_model.Repository, error) {
	row, err := anorak_model.GetFleet(ctx, 0)
	if err != nil {
		return nil, err
	}
	if row != nil && row.MakingName != "" && row.MakingOwnerID == owner.ID {
		repo, err := repo_model.GetRepositoryByName(ctx, owner.ID, row.MakingName)
		if err == nil {
			return repo, nil
		} else if !repo_model.IsErrRepoNotExist(err) {
			return nil, err
		}
	}
	for range 3 {
		name, err := pickFleetRepoName(ctx, owner)
		if err != nil {
			return nil, err
		}
		if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MakingOwnerID: owner.ID, MakingName: name}, "making_owner_id", "making_name"); err != nil {
			return nil, err
		}
		repo, err := repo_service.CreateRepository(ctx, owner, owner, repo_service.CreateRepoOptions{
			Name:             name,
			Description:      "The runner fleet Anorak keeps for this instance",
			IsPrivate:        true,
			TrustModel:       repo_model.DefaultTrustModel,
			ObjectFormatName: objectFormat,
			AnorakStore:      true, // hidden, so it never counts against the owner's limit
		})
		if repo_model.IsErrRepoAlreadyExist(err) || repo_model.IsErrRepoFilesAlreadyExist(err) {
			continue
		}
		return repo, err
	}
	return nil, fmt.Errorf("no free %s<hex> name at %s", fleetRepoPrefix, owner.Name)
}

// EnsureFleetRepo is the instance's fleet repo, made for doer as a hidden <doer>/fleet-<hex> with its README when there
// is none; a saved one with no commits gets the README first. Called under the fleet lock.
func EnsureFleetRepo(ctx context.Context, doer *user_model.User) (*repo_model.Repository, error) {
	id, err := anorak_model.GetFleetRepoID(ctx, 0)
	if err != nil {
		return nil, err
	}
	if id != 0 {
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if err == nil {
			return repo, explainFleetRepo(ctx, repo, doer)
		} else if !repo_model.IsErrRepoNotExist(err) {
			return nil, err
		}
	}
	repo, err := makeFleetRepo(ctx, doer, "")
	if err != nil {
		return nil, err
	}
	if err := explainFleetRepo(ctx, repo, doer); err != nil { // before it's the fleet repo, which nothing watches yet
		return nil, err
	}
	if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{RepoID: repo.ID}, "repo_id", "making_owner_id", "making_name"); err != nil {
		return nil, err
	}
	audit.RecordAs(ctx, doer, audit_model.SystemAnorakFleetRepoSet, nil, "fleet_repo", repo.FullName(), "fleet_repo_id", repo.ID)
	return repo_model.GetRepositoryByID(ctx, repo.ID)
}

// explainFleetRepo gives an empty fleet repo its README
func explainFleetRepo(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) error {
	if err := syncFleetRepo(ctx, repo, doer); err != nil || !repo.IsEmpty {
		return err
	}
	_, err := pushFleetCommits(ctx, repo, doer, nil, "", nil, fleetCommit{Message: "Explain the fleet repository"})
	return err
}

// syncFleetRepo brings the repo's row in line with its default branch after a push, also one whose bookkeeping a
// start cut short: is_empty, the branch rows and the size
func syncFleetRepo(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) error {
	if repo.IsEmpty {
		if !git.IsBranchExist(ctx, repo, repo.DefaultBranch) {
			return nil
		}
		if err := git.SetDefaultBranch(ctx, repo, repo.DefaultBranch); err != nil {
			return err
		}
		repo.IsEmpty = false
		if err := repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_empty"); err != nil {
			return err
		}
	}
	if _, err := repo_module.SyncRepoBranches(ctx, repo.ID, doer.ID); err != nil {
		return err
	}
	return repo_module.UpdateRepoSize(ctx, repo)
}

func fleetRepoReadme(name string) string {
	return "# " + name + "\n\n" +
		"Anorak keeps this instance's runner fleet here: `runners/templates/` holds a template per kind of runner and " +
		"`runners/fleet.yaml` how many of each. It is hidden from repository lists; Site Administration › Actions › " +
		"Fleet shows it, edits it and has its clone addresses. **Add runners** writes it too. Every change is a " +
		"commit, and a push to the default branch becomes the next version.\n"
}

// fleetCommit is one commit pushFleetCommits writes: the README and, when Runners is a tree ID, runners/ as that tree
type fleetCommit struct {
	Message string
	Runners string
}

// pushFleetCommits writes the commits by doer as a new line on repo's default branch, each on the one before, and
// pushes them in place of the branch's head expect ("" for no branch yet), refused when it moved meanwhile. before, when
// given, is told the new tip first, so a start cut short after the push knows it as its own. It's an internal push, which runs no hooks: it works while the server is
// still starting, and nothing watches a repo that isn't the fleet's yet. A runners tree is read from objectsFrom when
// given, so its object IDs, which the image recipe hashes cover, stay as they were. It answers the new commits, oldest
// first.
func pushFleetCommits(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, objectsFrom *repo_model.Repository, expect string, before func(tip string) error, commits ...fleetCommit) ([]string, error) {
	tmp, _, cancel, err := repo_module.CreateTemporaryGitRepo("fleet")
	if err != nil {
		return nil, err
	}
	defer cancel()
	sig := doer.NewGitSig()
	now := time.Now().Format(time.RFC3339)
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME="+sig.Name, "GIT_AUTHOR_EMAIL="+sig.Email, "GIT_AUTHOR_DATE="+now,
		"GIT_COMMITTER_NAME="+sig.Name, "GIT_COMMITTER_EMAIL="+sig.Email, "GIT_COMMITTER_DATE="+now,
	)
	alternates := []string{filepath.Join(gitrepo.RepoLocalPath(repo), "objects")}
	if objectsFrom != nil {
		alternates = append(alternates, filepath.Join(gitrepo.RepoLocalPath(objectsFrom), "objects"))
	}
	run := func(cmd *gitcmd.Command) (string, error) {
		out, _, err := cmd.WithDir(tmp).WithEnv(env).RunStdString(ctx)
		return strings.TrimSpace(out), err
	}
	if _, err := run(gitcmd.NewCommand("init", "--bare", "--quiet").AddOptionFormat("--object-format=%s", repo.ObjectFormatName)); err != nil {
		return nil, fmt.Errorf("init: %w", err)
	}
	// in the scratch repo's own file, not the environment, which the push's receiving side would inherit
	if err := os.WriteFile(filepath.Join(tmp, "objects", "info", "alternates"), []byte(strings.Join(alternates, "\n")+"\n"), 0o644); err != nil {
		return nil, err
	}
	readme, err := run(gitcmd.NewCommand("hash-object", "-w", "--stdin").WithStdinBytes([]byte(fleetRepoReadme(repo.Name))))
	if err != nil {
		return nil, fmt.Errorf("hash-object: %w", err)
	}
	tip, shas := "", make([]string, 0, len(commits))
	for _, c := range commits {
		entries := "100644 blob " + readme + "\tREADME.md\n"
		if c.Runners != "" {
			entries += "040000 tree " + c.Runners + "\t" + runnerfleet.Dir + "\n"
		}
		tree, err := run(gitcmd.NewCommand("mktree").WithStdinBytes([]byte(entries)))
		if err != nil {
			return nil, fmt.Errorf("mktree: %w", err)
		}
		cmd := gitcmd.NewCommand("commit-tree", "--no-gpg-sign").AddOptionValues("-m", c.Message).AddOptionValues("-m", FleetTrailer+": setup")
		if tip != "" {
			cmd.AddOptionValues("-p", tip)
		}
		if tip, err = run(cmd.AddDynamicArguments(tree)); err != nil {
			return nil, fmt.Errorf("commit-tree: %w", err)
		}
		shas = append(shas, tip)
	}
	if before != nil {
		if err := before(tip); err != nil {
			return nil, err
		}
	}
	branch := "refs/heads/" + repo.DefaultBranch
	if err := git.PushFromLocal(ctx, tmp, repo, git.PushOptions{
		LocalRefName:   tip,
		Branch:         branch,
		ForceWithLease: branch + ":" + expect,
		Env:            repo_module.InternalPushingEnvironment(doer, repo),
	}); err != nil {
		return nil, fmt.Errorf("push to %s: %w", repo.FullName(), err)
	}
	if err := syncFleetRepo(ctx, repo, doer); err != nil {
		return nil, err
	}
	return shas, nil
}
