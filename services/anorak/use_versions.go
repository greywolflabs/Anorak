// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/glob"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/util"

	"golang.org/x/mod/semver"
)

// useBranchesFollowProductionKey marks the one-time move of triggers that followed a named branch to production
//.
const useBranchesFollowProductionKey = "anorak_use_branch_follow_production"

// FollowProductionForNamedBranches moves, once, every trigger that runs a named branch of its pipeline repo to production
// (an empty branch), as the Actions user, with a history row and an audit record each. A pipeline repo's branches are
// people's drafts now. The marker is saved after the last row, so a start that stops halfway does the rest next time.
func FollowProductionForNamedBranches(ctx context.Context) error {
	release, err := globallock.Lock(ctx, useBranchesFollowProductionKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, useBranchesFollowProductionKey); err != nil || done != "" {
		return err
	}
	var ids []*anorak_model.Trigger
	if err := db.GetEngine(ctx).Cols("id", "repo_id").Where("ci_ref_type = ? AND ci_ref <> ''", anorak_model.CIRefBranch).Find(&ids); err != nil {
		return err
	}
	by := TriggerChangeBy{Doer: user_model.NewActionsUser(), nobody: true}
	var ciRepos []int64
	for _, id := range ids {
		t, changes, err := followProduction(ctx, by, id.RepoID, id.ID)
		if err != nil {
			return err
		}
		if t == nil {
			continue
		}
		if repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID); err == nil {
			recordTriggerUpdate(ctx, by, repo, t, changes)
		}
		ciRepos = append(ciRepos, t.CIRepoID)
	}
	slices.Sort(ciRepos)
	forgetStartRules(ctx, slices.Compact(ciRepos)...) // a hand-made trigger on production holds back its file's start rule
	return system_model.SaveAppStateContent(ctx, useBranchesFollowProductionKey, "done")
}

// followProduction empties one trigger's named branch under its row lock, and returns nil when an edit since already
// took it off one.
func followProduction(ctx context.Context, by TriggerChangeBy, repoID, id int64) (*anorak_model.Trigger, []anorak_model.TriggerFieldChange, error) {
	var t *anorak_model.Trigger
	var changes []anorak_model.TriggerFieldChange
	err := db.WithTx(ctx, func(ctx context.Context) error {
		version, err := anorak_model.LockTriggerVersion(ctx, repoID, id)
		if errors.Is(err, util.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if t, err = anorak_model.GetTrigger(ctx, repoID, id); err != nil {
			return err
		}
		if t.CIRefType != anorak_model.CIRefBranch || t.CIRef == "" {
			t = nil
			return nil
		}
		changes = []anorak_model.TriggerFieldChange{{Field: "ci_ref", Before: t.CIRef, After: ""}}
		t.CIRef = ""
		if ok, err := anorak_model.UpdateTriggerIfVersion(ctx, t, version, "ci_ref"); err != nil || !ok {
			return errors.Join(err, ErrTriggerChanged) // can't happen under the row lock
		}
		return anorak_model.InsertTriggerHistory(ctx, by.history(t, anorak_model.TriggerHistoryUpdate, changes))
	})
	return t, changes, err
}

// maxUseVersions bounds the versions and tags a run by hand lists.
const maxUseVersions = 30

// UseVersion is one choice of a run by hand of a trigger: a version of its pipeline repo or a tag.
type UseVersion struct {
	Ref    string // what ci_ref takes: a version's commit or a tag's name
	Type   anorak_model.CIRefType
	Number int    // a version's number, 0 for a tag
	Note   string // a version's note
	Own    bool   // what the trigger runs
	Head   bool   // production's newest version
}

// ListUseVersions lists what a run by hand of t may run, t's own first: for a trigger of its code repo's own store only
// that; otherwise production, then the newer and older versions that change the pipeline (versionAffects), newest
// first, and for a trigger on tags the tags it takes, newest first.
func ListUseVersions(ctx context.Context, ciRepo *repo_model.Repository, t *anorak_model.Trigger) ([]UseVersion, error) {
	commits, err := readVersions(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	versionAt := func(sha string, own bool) UseVersion {
		v := UseVersion{Ref: sha, Type: anorak_model.CIRefVersion, Own: own}
		if i := slices.IndexFunc(commits, func(c versionCommit) bool { return c.sha == sha }); i >= 0 {
			v.Number, v.Note, v.Head = len(commits)-i, commits[i].subject, i == 0
		}
		return v
	}

	var out []UseVersion
	switch t.CIRefType {
	case anorak_model.CIRefTag, anorak_model.CIRefNewestTag:
		name := t.CIRef
		if t.CIRefType == anorak_model.CIRefNewestTag {
			newest, ok, err := newestTag(ctx, gitRepo, t.CIRef)
			if err != nil {
				return nil, err
			}
			name = util.Iif(ok, newest, "")
		}
		if name != "" {
			out = append(out, UseVersion{Ref: name, Type: anorak_model.CIRefTag, Own: true})
		}
	default:
		if own, err := ResolveCIRef(ctx, ciRepo, t.CIRefType, t.CIRef); err == nil {
			out = append(out, versionAt(own, true))
		}
	}
	if store, err := anorak_model.OwnStoreOf(ctx, t.RepoID); err != nil {
		return nil, err
	} else if store != nil && store.ID == ciRepo.ID {
		return out, nil
	}
	listed := func(ref string) bool {
		return slices.ContainsFunc(out, func(v UseVersion) bool { return v.Ref == ref })
	}
	if len(commits) > 0 && !listed(commits[0].sha) {
		out = append(out, versionAt(commits[0].sha, false))
	}
	if len(commits) > 0 {
		reach := pipelineReach(ctx, gitRepo, commits[0].sha, t.PipelineFile())
		for _, c := range commits[1:] {
			if len(out) >= maxUseVersions {
				break
			}
			if versionAffects(c.files, reach) && !listed(c.sha) {
				out = append(out, versionAt(c.sha, false))
			}
		}
	}
	if t.CIRefType == anorak_model.CIRefTag || t.CIRefType == anorak_model.CIRefNewestTag {
		tags, err := takenTags(ctx, ciRepo, t)
		if err != nil {
			return nil, err
		}
		for _, tag := range tags[:min(len(tags), maxUseVersions)] {
			if !listed(tag) {
				out = append(out, UseVersion{Ref: tag, Type: anorak_model.CIRefTag})
			}
		}
	}
	return out, nil
}

// takenTags are the tags a trigger on tags may run, newest first: those matching its pattern, or every tag.
func takenTags(ctx context.Context, ciRepo *repo_model.Repository, t *anorak_model.Trigger) ([]string, error) {
	tags, err := TagsNewestFirst(ctx, ciRepo.ID)
	if err != nil {
		return nil, err
	}
	if t.CIRefType == anorak_model.CIRefNewestTag {
		pattern, err := glob.CompileWorkflow(t.CIRef)
		if err != nil {
			return nil, nil //nolint:nilerr // a bad pattern takes no tag, and the trigger form reports it
		}
		tags = slices.DeleteFunc(tags, func(tag string) bool {
			_, ok := pipeline.NewestTag([]string{tag}, pattern.Match)
			return !ok
		})
	}
	return tags, nil
}

// TagsNewestFirst are a pipeline repo's tags, the highest release first; tags that aren't releases keep their order
// after them.
func TagsNewestFirst(ctx context.Context, ciRepoID int64) ([]string, error) {
	tags, err := repo_model.GetTagNamesByRepoID(ctx, ciRepoID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(tags, func(a, b string) int {
		return semver.Compare("v"+strings.TrimPrefix(b, "v"), "v"+strings.TrimPrefix(a, "v"))
	})
	return tags, nil
}

// pipelineReach is file and every pipeline file it calls at commit, following their calls in turn.
func pipelineReach(ctx context.Context, gitRepo *git.Repository, commitSHA, file string) map[string]bool {
	reach := map[string]bool{}
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return map[string]bool{file: true}
	}
	todo := []string{file}
	for len(todo) > 0 && len(reach) < maxParsedPipelineFiles {
		p := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if reach[p] {
			continue
		}
		reach[p] = true
		content, err := commit.GetFileContent(ctx, gitRepo, p, 0)
		if err != nil {
			continue
		}
		g, _ := pipeline.ParseGraph(p, []byte(content))
		if g == nil {
			continue
		}
		for _, n := range g.Nodes {
			if n.Kind == pipeline.KindWorkflow && n.IsLocalCall() && !reach[n.Uses] {
				todo = append(todo, n.Uses)
			}
		}
	}
	return reach
}

// versionAffects reports whether a version's changed files reach a pipeline: a pipeline file in reach, or any node or
// server file, which its nodes may use. Other pipelines' files and the rest of the repo don't.
func versionAffects(files []string, reach map[string]bool) bool {
	return slices.ContainsFunc(files, func(f string) bool {
		switch fileKind(f) {
		case kindPipeline:
			return reach[f]
		case kindNode, kindMCP:
			return true
		}
		return false
	})
}

// manualCIRef is what ci_ref picks for a run by hand of t: t's own when empty; else for a trigger of the code repo's own
// store nothing but t's own, and for others a version of the pipeline repo or, for a trigger on tags, a tag it takes.
func manualCIRef(ctx context.Context, ciRepo *repo_model.Repository, t *anorak_model.Trigger, ciRef string) (anorak_model.CIRefType, string, *pipeline.FieldError, error) {
	refuse := func(msg string) (anorak_model.CIRefType, string, *pipeline.FieldError, error) {
		return "", "", &pipeline.FieldError{Field: "ci_ref", Message: msg}, nil
	}
	versions, err := ListUseVersions(ctx, ciRepo, t)
	if err != nil {
		return "", "", nil, err
	}
	if ciRef == "" {
		if len(versions) == 0 || !versions[0].Own {
			return manualCIRefType(t), t.CIRef, nil, nil // ResolveTriggerSource says why it doesn't resolve
		}
		ciRef = versions[0].Ref
	}
	if i := slices.IndexFunc(versions, func(v UseVersion) bool { return v.Ref == ciRef }); i >= 0 {
		return versions[i].Type, ciRef, nil, nil
	}
	if store, err := anorak_model.OwnStoreOf(ctx, t.RepoID); err != nil {
		return "", "", nil, err
	} else if store != nil && store.ID == ciRepo.ID {
		return refuse("this repository's own pipelines run production: try your draft to run your changes")
	}
	if _, err := git.NewIDFromString(ciRef); err == nil { // a version past the listing
		if _, err := VersionAt(ctx, ciRepo, ciRef); err == nil {
			return anorak_model.CIRefVersion, ciRef, nil, nil
		} else if !errors.Is(err, util.ErrNotExist) {
			return "", "", nil, err
		}
	}
	if t.CIRefType == anorak_model.CIRefTag || t.CIRefType == anorak_model.CIRefNewestTag {
		if tags, err := takenTags(ctx, ciRepo, t); err != nil {
			return "", "", nil, err
		} else if slices.Contains(tags, ciRef) {
			return anorak_model.CIRefTag, ciRef, nil, nil
		}
	}
	return refuse("pick a version or tag of this pipeline")
}
