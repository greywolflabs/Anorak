// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
)

// VersionsPageSize is how many versions History lists a page.
const VersionsPageSize = 30

// Version is one commit on a pipeline repository's production, following first parents: a promote, a merge, or a
// commit pushed by hand. Numbers count from the oldest, 1.
type Version struct {
	Number int
	Commit string
	Note   string
	Files  []string // what it changes against its first parent, ours and others
	When   time.Time
	By     *user_model.User // nil when nobody here matches a pushed commit's author
	ByName string           // By's name, or the author's
	Agent  string           // the agent whose change was merged, shown as "Claude for TJ"
	// AgentFor is the driver of Agent's task now, a ghost's name when they're gone
	AgentFor string
	// ReviewedBy are who approved its pull request, besides the person who merged it
	ReviewedBy []string
	Pull       int64 // its pull request's number, 0 for a push
	// Pushed is a hint that someone pushed it with git: no pull request, not the first commit, and no Anorak-Fleet trailer
	// that Anorak's own writes carry
	Pushed bool

	email  string // the author's
	root   bool
	anorak bool
}

// Pipelines are the files a version changes as History names them: pipelines by name, node and server files by path.
func (v *Version) Pipelines() []string {
	var out []string
	for _, f := range v.Files {
		switch fileKind(f) {
		case kindPipeline:
			out = append(out, fileStem(f))
		case kindNode, kindMCP:
			out = append(out, f)
		}
	}
	return out
}

// Changes reports whether the version changes p.
func (v *Version) Changes(p string) bool { return slices.Contains(v.Files, p) }

// versionCommit is one first-parent commit as git log reads it.
type versionCommit struct {
	sha, authorName, authorEmail, subject string
	when                                  time.Time
	files                                 []string
	root                                  bool // no parent
	anorak                                bool // Anorak wrote it, as its Anorak-Fleet trailer says
}

// FleetTrailer marks a commit Anorak writes itself (to the fleet repository, or a Save), so History doesn't call it
// pushed with git.
const FleetTrailer = "Anorak-Fleet"

// readVersions lists production's first-parent commits, newest first, each with the files it changes against its first
// parent (with --first-parent, -m diffs a merge against that parent only). One git call, once per request and head.
func readVersions(ctx context.Context, repo *repo_model.Repository) ([]versionCommit, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	head, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	closer.Close()
	if err != nil {
		return nil, err
	}
	return cache.GetWithContextCache(ctx, "anorak_versions", fmt.Sprintf("%d:%s", repo.ID, head), func(ctx context.Context, _ string) ([]versionCommit, error) {
		return logVersions(ctx, repo, head)
	})
}

func logVersions(ctx context.Context, repo *repo_model.Repository, head string) ([]versionCommit, error) {
	out, _, err := gitcmd.NewCommand("log", "--first-parent", "-m", "--name-only", "-z", "--format=%x1e%H%x1f%an%x1f%ae%x1f%ct%x1f%s%x1f%P%x1f%(trailers:key="+FleetTrailer+",valueonly,separator=%x2c)").
		AddDynamicArguments(head).AddArguments("--").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	var commits []versionCommit
	for chunk := range strings.SplitSeq(out, "\x1e") {
		if chunk == "" {
			continue
		}
		top, rest, _ := strings.Cut(chunk, "\x00")
		fields := strings.Split(top, "\x1f")
		if len(fields) != 7 {
			continue
		}
		at, _ := strconv.ParseInt(fields[3], 10, 64)
		c := versionCommit{
			sha: fields[0], authorName: fields[1], authorEmail: fields[2], when: time.Unix(at, 0), subject: fields[4],
			root: strings.TrimSpace(fields[5]) == "", anorak: strings.TrimSpace(fields[6]) != "",
		}
		for f := range strings.SplitSeq(strings.TrimPrefix(rest, "\n"), "\x00") {
			if f != "" {
				c.files = append(c.files, f)
			}
		}
		commits = append(commits, c)
	}
	return commits, nil
}

// ListVersions lists a page of production's versions, newest first, only those changing file when it isn't "", with how
// many there are in all.
func ListVersions(ctx context.Context, repo *repo_model.Repository, file string, page int) ([]*Version, int, error) {
	commits, err := readVersions(ctx, repo)
	if err != nil {
		return nil, 0, err
	}
	type numbered struct {
		versionCommit
		number int
	}
	var shown []numbered
	for i, c := range commits {
		if file == "" || slices.Contains(c.files, file) {
			shown = append(shown, numbered{c, len(commits) - i})
		}
	}
	page = max(page, 1)
	from := min((page-1)*VersionsPageSize, len(shown))
	to := min(from+VersionsPageSize, len(shown))
	versions := make([]*Version, 0, to-from)
	for _, c := range shown[from:to] {
		versions = append(versions, versionOf(c.versionCommit, c.number))
	}
	if err := fillVersionPeople(ctx, repo, versions); err != nil {
		return nil, 0, err
	}
	return versions, len(shown), nil
}

// VersionAt is the version a commit is on production, ErrNotExist for a commit that isn't one (a draft's, another
// branch's, or one a merge brought in from aside).
func VersionAt(ctx context.Context, repo *repo_model.Repository, sha string) (*Version, error) {
	commits, err := readVersions(ctx, repo)
	if err != nil {
		return nil, err
	}
	for i, c := range commits {
		if c.sha == sha {
			v := versionOf(c, len(commits)-i)
			return v, fillVersionPeople(ctx, repo, []*Version{v})
		}
	}
	return nil, util.ErrNotExist
}

// ProductionVersion is production's newest version, nil for an empty repository.
func ProductionVersion(ctx context.Context, repo *repo_model.Repository) (*Version, error) {
	versions, _, err := ListVersions(ctx, repo, "", 1)
	if err != nil || len(versions) == 0 {
		return nil, err
	}
	return versions[0], nil
}

// FileVersion is the newest version changing file, nil when none does.
func FileVersion(ctx context.Context, repo *repo_model.Repository, file string) (*Version, error) {
	commits, err := readVersions(ctx, repo)
	if err != nil {
		return nil, err
	}
	for i, c := range commits {
		if slices.Contains(c.files, file) {
			return versionOf(c, len(commits)-i), nil
		}
	}
	return nil, nil //nolint:nilnil // no version changes it
}

func versionOf(c versionCommit, number int) *Version {
	return &Version{Number: number, Commit: c.sha, Note: c.subject, Files: c.files, When: c.when, ByName: c.authorName, email: c.authorEmail, root: c.root, anorak: c.anorak}
}

// fillVersionPeople fills who made each version: a merged pull request's merger, its title as the note and who approved
// it, and the agent whose task branch it came from; a pushed commit's author by email.
func fillVersionPeople(ctx context.Context, repo *repo_model.Repository, versions []*Version) error {
	if len(versions) == 0 {
		return nil
	}
	shas := make([]string, 0, len(versions))
	for _, v := range versions {
		shas = append(shas, v.Commit)
	}
	var pulls []*issues_model.PullRequest
	if err := db.GetEngine(ctx).Where("base_repo_id = ? AND has_merged = ?", repo.ID, true).In("merged_commit_id", shas).Find(&pulls); err != nil {
		return err
	}
	byCommit := make(map[string]*issues_model.PullRequest, len(pulls))
	for _, pr := range pulls {
		byCommit[pr.MergedCommitID] = pr
	}
	for _, v := range versions {
		pr := byCommit[v.Commit]
		if pr == nil {
			v.Pushed = !v.root && !v.anorak
			if u, err := user_model.GetUserByEmail(ctx, v.email); err == nil {
				v.By, v.ByName = u, u.GetDisplayName()
			}
			continue
		}
		if err := pr.LoadIssue(ctx); err != nil {
			return err
		}
		v.Pull, v.Note = pr.Index, pr.Issue.Title
		if u, err := user_model.GetUserByID(ctx, pr.MergerID); err == nil {
			v.By, v.ByName = u, u.GetDisplayName()
		} else if !user_model.IsErrUserNotExist(err) {
			return err
		}
		reviews, err := issues_model.FindReviews(ctx, issues_model.FindReviewOptions{
			IssueID: pr.IssueID, Types: []issues_model.ReviewType{issues_model.ReviewTypeApprove}, Dismissed: optional.Some(false),
		})
		if err != nil {
			return err
		}
		for _, r := range reviews {
			if r.ReviewerID == pr.MergerID {
				continue
			}
			if u, err := user_model.GetUserByID(ctx, r.ReviewerID); err == nil && !slices.Contains(v.ReviewedBy, u.GetDisplayName()) {
				v.ReviewedBy = append(v.ReviewedBy, u.GetDisplayName())
			}
		}
		if v.Agent, v.AgentFor, err = pullAgent(ctx, pr); err != nil {
			return err
		}
	}
	return nil
}

// pullAgent is the agent whose task branch a merged pull request came from, as its task names it, and the task's
// driver; "" for a person's.
func pullAgent(ctx context.Context, pr *issues_model.PullRequest) (string, string, error) {
	rows, err := anorak_model.ListAgentCIBranchesOfPull(ctx, pr.ID)
	if err != nil || len(rows) == 0 {
		return "", "", err
	}
	tasks, err := anorak_model.GetAgentTasksByIDs(ctx, rows[0].RepoID, []int64{rows[0].TaskID})
	task := tasks[rows[0].TaskID]
	if err != nil || task == nil {
		return "", "", err
	}
	_, driver, err := user_model.GetPossibleUserByID(ctx, task.DriverID) // a ghost once they're gone
	if err != nil {
		return "", "", err
	}
	return TaskAgentName(task), driver.GetDisplayName(), nil
}

// TaskAgentName is the agent a task runs as, as the pages name it.
func TaskAgentName(task *anorak_model.AgentTask) string {
	if task.Agent.Name != "" {
		return task.Agent.Name
	}
	return agent.EngineDisplay(task.Engine)
}
