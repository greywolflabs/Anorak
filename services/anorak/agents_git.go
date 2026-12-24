// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	pull_service "gitea.dev/services/pull"

	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/sync/singleflight"
	"xorm.io/builder"
)

// The task's git of docs/anorak/agents.md ("The task's git"): its branch, the commits since its base and which turn
// made each, and how close it is to a pull request, for the task page's side column.

const (
	gitContextCommits   = 30
	gitContextChecks    = 20
	gitCheckpointChecks = 100 // the latest turns' checkpoints, besides the listed commits
	gitContextFiles     = 5
	gitContextTimeout   = 10 * time.Second
	gitContextErrorTTL  = 30 * time.Second
	gitContextSettle    = 5 * time.Minute // a head pushed this recently without statuses may still get some
	gitContextSummary   = 200             // runes of a commit's subject
)

// gitFacts are what git says of a base and a head, which never changes for the pair, so they are kept.
type gitFacts struct {
	ahead, behind int
	commits       []gitCommit // newest first, ancestors after their descendants
	merge         *api.AgentGitMerge
	err           error
	retry         bool // something in them may come out differently next time, such as a merge that timed out
	at            time.Time
}

type gitCommit struct {
	sha, summary string
	time         time.Time
}

var (
	gitFactsCache = func() *lru.Cache[string, *gitFacts] {
		c, _ := lru.New[string, *gitFacts](256)
		return c
	}()
	gitFactsGroup singleflight.Group
)

// loadGitFacts are the facts of base..head, computed once for every request that wants them meanwhile. A failure is
// kept briefly, so a broken repo isn't asked again on every poll.
func loadGitFacts(ctx context.Context, repo *repo_model.Repository, base, head string, withMerge bool) *gitFacts {
	key := fmt.Sprintf("%d:%s:%s:%t", repo.ID, base, head, withMerge)
	if f, ok := gitFactsCache.Get(key); ok && (f.err == nil && !f.retry || time.Since(f.at) < gitContextErrorTTL) {
		return f
	}
	v, _, _ := gitFactsGroup.Do(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitContextTimeout)
		defer cancel()
		f := computeGitFacts(ctx, repo, base, head, withMerge)
		gitFactsCache.Add(key, f)
		return f, nil
	})
	f, _ := v.(*gitFacts)
	return f
}

func computeGitFacts(ctx context.Context, repo *repo_model.Repository, base, head string, withMerge bool) *gitFacts {
	f := &gitFacts{at: time.Now()}
	diverging, err := git.GetDivergingCommits(ctx, repo, base, head)
	if err != nil {
		f.err = err
		return f
	}
	f.ahead, f.behind = diverging.Ahead, diverging.Behind
	if f.ahead > 0 {
		stdout, _, err := gitcmd.NewCommand("log", "--topo-order", "--format=%H%x1f%ct%x1f%s").
			AddOptionFormat("--max-count=%d", gitContextCommits+1).AddDynamicArguments(base + ".." + head).AddArguments("--").
			WithRepo(repo).RunStdString(ctx)
		if err != nil {
			f.err = err
			return f
		}
		for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
			sha, rest, _ := strings.Cut(line, "\x1f")
			unix, summary, _ := strings.Cut(rest, "\x1f")
			sec, _ := strconv.ParseInt(unix, 10, 64)
			if utf8.RuneCountInString(summary) > gitContextSummary {
				summary = string([]rune(summary)[:gitContextSummary]) + "…"
			}
			f.commits = append(f.commits, gitCommit{sha: sha, summary: summary, time: time.Unix(sec, 0)})
		}
	}
	if withMerge && f.ahead > 0 {
		f.merge, f.retry = mergeReadiness(ctx, repo, base, head)
	}
	return f
}

// mergeReadiness is how head would merge into base, by a merge in git's object store only (git merge-tree), which
// leaves the merged trees unreachable until the repo's next gc, and whether a failure may pass if asked again.
func mergeReadiness(ctx context.Context, repo *repo_model.Repository, base, head string) (*api.AgentGitMerge, bool) {
	unknown := &api.AgentGitMerge{State: "unknown", Files: []string{}}
	if !git.DefaultFeatures().SupportGitMergeTree {
		return unknown, false
	}
	mergeBase, err := git.MergeBase(ctx, repo, base, head)
	if err != nil {
		return unknown, !errors.Is(err, util.ErrNotExist) // unrelated histories stay that way
	}
	_, conflict, files, err := git.MergeTree(ctx, repo, base, head, mergeBase)
	if err != nil {
		return unknown, true
	}
	if !conflict {
		return &api.AgentGitMerge{State: "clean", Files: []string{}}, false
	}
	shown := append([]string{}, files[:min(len(files), gitContextFiles)]...)
	return &api.AgentGitMerge{State: "conflict", Files: shown, MoreFiles: len(files) == 0 || len(files) > gitContextFiles}, false
}

// revParseCommit is the commit rev names, or empty when there is none.
func revParseCommit(ctx context.Context, repo *repo_model.Repository, rev string) (string, error) {
	stdout, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(rev + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(stdout), err
}

// openPullForbidden is why the doer may not record the task's pull request, as OpOpenPR refuses it, or empty.
func openPullForbidden(task *anorak_model.AgentTask, doer *user_model.User, perm access_model.Permission) string {
	switch {
	case doer == nil || task.DriverID != doer.ID:
		return "driver_only"
	case !perm.CanWrite(unit_model.TypeCode) || !perm.CanRead(unit_model.TypePullRequests):
		return "no_permission" // the contract asks the driver for Code write and Pull requests read
	}
	return ""
}

// openPullNotReady is why the task can't have a pull request yet, as OpOpenPR refuses it, or empty. A pull request it
// already has is the callers' to judge, by its state.
func openPullNotReady(task *anorak_model.AgentTask) string {
	switch {
	case task.Phase != agent.PhaseBuild || task.Branch == "":
		return "no_branch"
	case task.Status == agent.StatusDone:
		return "done"
	case task.LastCheckpoint == "":
		return "no_checkpoint"
	}
	return ""
}

// pullStands reports whether a pull request may be its task's: open or merged, not closed unmerged.
func pullStands(pr *issues_model.PullRequest) bool {
	return pr.HasMerged || !pr.Issue.IsClosed
}

// pullHolds reports whether the task's pull request, whose range r is, keeps it from opening another: an open one does,
// and a merged one until the branch holds work since (movedPast).
func pullHolds(pr *issues_model.PullRequest, r taskRange) bool {
	return !pr.Issue.IsClosed || pr.HasMerged && r.fromPull
}

// taskPull is the task's pull request, if it has one: the one it recorded, unless that was closed, or merged, while
// an open one from its branch to its base stands, which carries the work after the merge; else that open one; else
// the latest from its branch to its base, whatever its state, as for a task whose pull request opened before they
// were recorded as they open.
func taskPull(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (*issues_model.PullRequest, bool, error) {
	return branchPull(ctx, repo, task.Branch, task.BaseBranch, task.PRIndex)
}

// branchPull is a task's pull request in repo from branch to base, recordedIndex the one it recorded, by taskPull's rules.
func branchPull(ctx context.Context, repo *repo_model.Repository, branch, base string, recordedIndex int64) (*issues_model.PullRequest, bool, error) {
	found := func(pr *issues_model.PullRequest) (*issues_model.PullRequest, bool, error) {
		if pr.Issue == nil {
			if err := pr.LoadIssue(ctx); err != nil {
				return nil, false, err
			}
		}
		pr.Issue.Repo = repo // its links need it, and it is this repo's
		return pr, true, nil
	}
	var recorded *issues_model.PullRequest
	if recordedIndex != 0 {
		pr, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, recordedIndex)
		if err == nil {
			err = pr.LoadIssue(ctx)
		}
		if err != nil && !issues_model.IsErrPullRequestNotExist(err) {
			return nil, false, err
		}
		if err == nil && (!pr.Issue.IsClosed || branch == "") {
			return found(pr)
		}
		recorded = pr
	}
	if branch == "" {
		return nil, false, nil
	}
	open, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, repo.ID, branch, base, issues_model.PullRequestFlowGithub)
	if err == nil {
		return found(open)
	} else if !issues_model.IsErrPullRequestNotExist(err) {
		return nil, false, err
	}
	if recorded != nil {
		return found(recorded)
	}
	latest := new(issues_model.PullRequest)
	has, err := db.GetEngine(ctx).Where("head_repo_id = ? AND head_branch = ? AND base_repo_id = ? AND base_branch = ? AND flow = ?",
		repo.ID, branch, repo.ID, base, issues_model.PullRequestFlowGithub).OrderBy("id DESC").Get(latest)
	if err != nil || !has {
		return nil, false, err
	}
	return found(latest)
}

// recordedKeeps reports whether the task's recorded pull request, the repo's index recorded, keeps it from recording
// index next (keepsTask); one that is gone doesn't.
func recordedKeeps(ctx context.Context, repoID, recorded, next int64) (bool, error) {
	pr, err := issues_model.GetPullRequestByIndex(ctx, repoID, recorded)
	if issues_model.IsErrPullRequestNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return false, err
	}
	return keepsTask(pr, next), nil
}

// keepsTask reports whether the task's recorded pull request keeps it from recording pull request next: an open one
// does, and a merged one from an older one, while one opened after the merge carries the work that followed.
func keepsTask(recorded *issues_model.PullRequest, next int64) bool {
	return !recorded.Issue.IsClosed || recorded.HasMerged && next < recorded.Index
}

// movedPast reports whether the task's branch, at head, holds work since its merged pull request, whose head ref is
// prHead: it moved on from there and holds something its base doesn't, so a branch recreated from the base waits for
// new work. A ref that doesn't resolve, or git failing to tell, leaves it with the pull request.
func movedPast(ctx context.Context, repo *repo_model.Repository, head, prHead, base string) bool {
	if head == "" || prHead == "" || base == "" || head == prHead {
		return false
	}
	_, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(head, base).WithRepo(repo).RunStdString(ctx)
	if err != nil && !gitcmd.IsErrorExitCode(err, 1) {
		log.Warn("is %s in %s in repo %d: %v", head, base, repo.ID, err)
	}
	return gitcmd.IsErrorExitCode(err, 1)
}

// buildTurn is the commits a build turn owns: those after start, where its first attempt began, through end, its
// latest checkpoint.
type buildTurn struct {
	number     int
	start, end string
	derived    bool // end is where it must have stopped, not a checkpoint it recorded
}

// taskBuildTurns are the task's build turns, oldest first. A turn projected before turns kept their checkpoint ends
// where the next one started, or at the task's last checkpoint.
func taskBuildTurns(ctx context.Context, task *anorak_model.AgentTask) ([]buildTurn, error) {
	turns := make([]*anorak_model.AgentTurn, 0, 8)
	if err := db.GetEngine(ctx).Where("task_id = ? AND mode = ?", task.ID, agent.PhaseBuild).OrderBy("seq").Find(&turns); err != nil {
		return nil, err
	}
	attempts := make([]*anorak_model.AgentAttempt, 0, len(turns))
	if err := db.GetEngine(ctx).Where("task_id = ?", task.ID).OrderBy("seq").Find(&attempts); err != nil {
		return nil, err
	}
	starts := make(map[string]string, len(turns))
	for _, a := range attempts {
		if _, ok := starts[a.TurnID]; !ok {
			starts[a.TurnID] = a.BaseSHA
		}
	}
	out := make([]buildTurn, len(turns))
	for i, t := range turns {
		out[i] = buildTurn{number: i + 1, start: starts[t.TurnID], end: t.Checkpoint}
	}
	for i := range out {
		if out[i].end != "" {
			continue
		}
		if i+1 < len(out) {
			out[i].end, out[i].derived = out[i+1].start, true
		} else if task.TurnID != turns[i].TurnID || !task.Status.IsActive() {
			out[i].end, out[i].derived = task.LastCheckpoint, true
		}
	}
	return out, nil
}

// annotateCommits says which build turn made each commit, by position in the newest-first list, and where the others
// came from. A turn whose end isn't listed is left out rather than guessed.
func annotateCommits(commits []gitCommit, turns []buildTurn, running bool) []*api.AgentGitCommit {
	pos := make(map[string]int, len(commits))
	for i, c := range commits {
		pos[c.sha] = i
	}
	owner := make([]int, len(commits))
	checkpoint := make([]bool, len(commits))
	newestCheckpoint := -1
	for _, t := range turns {
		end, ok := pos[t.end]
		if !ok {
			continue
		}
		start, ok := pos[t.start]
		if !ok {
			start = len(commits) // the base, or older than the list
		}
		for i := end; i < start; i++ {
			if owner[i] == 0 {
				owner[i] = t.number
			}
		}
		if !t.derived {
			checkpoint[end] = true
			if newestCheckpoint < 0 || end < newestCheckpoint {
				newestCheckpoint = end
			}
		}
	}
	out := make([]*api.AgentGitCommit, len(commits))
	for i, c := range commits {
		out[i] = &api.AgentGitCommit{SHA: c.sha, Summary: c.summary, Time: c.time, Build: owner[i], Checkpoint: checkpoint[i]}
		switch {
		case owner[i] != 0:
		case newestCheckpoint < 0 || i < newestCheckpoint:
			out[i].Note = util.Iif(running, "running", "unsaved")
		default:
			out[i].Note = "between_turns"
		}
	}
	return out
}

// safeStatusURL is a commit status's target URL when a link to it is safe: http(s), or a path on this site.
func safeStatusURL(target string) string {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return ""
	}
	switch {
	case (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
		return u.String()
	case u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//") && !strings.Contains(target, "\\"):
		return u.String()
	}
	return ""
}

// commitChecks are a commit's statuses: the combined state of all of them, and the first few.
func commitChecks(ctx context.Context, repo *repo_model.Repository, sha string) (*api.AgentGitChecks, error) {
	statuses, err := git_model.GetLatestCommitStatus(ctx, repo.ID, sha, db.ListOptionsAll)
	if err != nil {
		return nil, err
	}
	checks := &api.AgentGitChecks{SHA: sha, State: "none", Statuses: []*api.AgentGitCheck{}}
	if combined := git_model.CalcCommitStatus(statuses); combined != nil {
		checks.State = string(combined.State)
	}
	times, err := checkTimes(ctx, repo.ID, sha)
	if err != nil {
		return nil, err
	}
	for i, s := range statuses {
		if i == gitContextChecks {
			checks.More = len(statuses) - i
			break
		}
		c := &api.AgentGitCheck{Context: s.Context, State: string(s.State), Description: s.Description, URL: safeStatusURL(s.TargetURL)}
		if t, ok := times[s.Context]; ok {
			c.StartedAt = new(t.started.AsTime().UTC())
			if t.finished != 0 && s.State != commitstatus.CommitStatusPending { // a row may have come between the two reads
				c.FinishedAt = new(t.finished.AsTime().UTC())
			}
		}
		checks.Statuses = append(checks.Statuses, c)
	}
	return checks, nil
}

const maxCheckRows = 200 // the commit's latest status rows its checks' times come from

type checkTime struct{ started, finished timeutil.TimeStamp }

// checkTimes are when each context's latest run on the commit began, at its first pending row after its previous
// result, and ended. Where the rows are cut, a run whose earlier rows may be gone has no times rather than wrong ones.
func checkTimes(ctx context.Context, repoID int64, sha string) (map[string]checkTime, error) {
	var rows []*git_model.CommitStatus
	if err := db.GetEngine(ctx).Where("repo_id = ? AND sha = ?", repoID, sha).OrderBy("`index` DESC").Limit(maxCheckRows).
		Cols("context", "state", "created_unix").Find(&rows); err != nil {
		return nil, err
	}
	cut := len(rows) == maxCheckRows
	type run struct {
		start timeutil.TimeStamp
		known bool
	}
	times := map[string]checkTime{}
	running := map[string]run{}
	seenResult := map[string]bool{}
	for _, r := range slices.Backward(rows) {
		if r.State == commitstatus.CommitStatusPending {
			if _, ok := running[r.Context]; !ok {
				running[r.Context] = run{start: r.CreatedUnix, known: !cut || seenResult[r.Context]}
			}
			continue
		}
		seenResult[r.Context] = true
		if run, ok := running[r.Context]; ok && run.known {
			times[r.Context] = checkTime{started: run.start, finished: r.CreatedUnix}
		} else {
			delete(times, r.Context) // a result with no pending row before it says nothing of how long it took
		}
		delete(running, r.Context)
	}
	for c, run := range running {
		if run.known {
			times[c] = checkTime{started: run.start}
		} else {
			delete(times, c)
		}
	}
	return times, nil
}

// checksBySHA are the combined states of the commits' statuses, for the chat's checkpoint lines.
func checksBySHA(ctx context.Context, repo *repo_model.Repository, shas []string) (map[string]*api.AgentGitCommitChecks, error) {
	if len(shas) == 0 {
		return map[string]*api.AgentGitCommitChecks{}, nil
	}
	byID, err := git_model.GetLatestCommitStatusForRepoCommitIDs(ctx, repo.ID, shas)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*api.AgentGitCommitChecks, len(byID))
	for sha, statuses := range byID {
		if c := commitChecksOf(statuses); c != nil {
			out[sha] = c
		}
	}
	return out, nil
}

// commitChecksOf is the statuses' combined state, named by the only one, else by the first by name that makes it
// anything but passing, so the name always goes with the state shown.
func commitChecksOf(statuses []*git_model.CommitStatus) *api.AgentGitCommitChecks {
	combined := git_model.CalcCommitStatus(statuses)
	if combined == nil {
		return nil
	}
	c := &api.AgentGitCommitChecks{State: string(combined.State)}
	if len(statuses) == 1 {
		c.Context = statuses[0].Context
		return c
	}
	if combined.State.IsSuccess() || combined.State.IsSkipped() {
		return c
	}
	statuses = slices.SortedFunc(slices.Values(statuses), func(a, b *git_model.CommitStatus) int { return strings.Compare(a.Context, b.Context) })
	for _, s := range statuses {
		if s.State == combined.State || combined.State.IsFailure() && (s.State.IsError() || s.State.IsWarning()) {
			c.Context = s.Context
			break
		}
	}
	return c
}

// pullOf is what a reader of the repo's pull requests sees of the task's. Its checks are its required ones as a merge
// weighs them, none when it has no statuses and requires none, which a merge doesn't wait for.
func pullOf(ctx context.Context, pr *issues_model.PullRequest) (*api.AgentGitPull, error) {
	p := &api.AgentGitPull{Index: pr.Index, Title: pr.Issue.Title, State: "open", URL: pr.Issue.Link()}
	switch {
	case pr.HasMerged:
		p.State, p.MergedAt = "merged", new(pr.MergedUnix.AsTime())
	case pr.Issue.IsClosed:
		p.State = "closed"
	default:
		if state, err := pull_service.GetPullRequestCommitStatusState(ctx, pr); err == nil && (!state.IsPending() || hasChecks(ctx, pr)) {
			p.Checks = string(state)
		}
	}
	counts, err := pr.GetApprovalCounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range counts {
		switch c.Type {
		case issues_model.ReviewTypeApprove:
			p.Approvals = int(c.Count)
		case issues_model.ReviewTypeReject:
			p.ChangesRequested = int(c.Count)
		}
	}
	return p, nil
}

// hasChecks reports whether the open pull request has a status on its head or a required check, true when unsure.
func hasChecks(ctx context.Context, pr *issues_model.PullRequest) bool {
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, pr.BaseRepoID, pr.BaseBranch)
	if err != nil {
		return true
	}
	if required, err := pull_service.EffectiveRequiredContexts(ctx, pr.BaseRepo, rule); err != nil || len(required) > 0 {
		return true
	}
	head, err := headSHA(ctx, pr)
	if err != nil {
		return true
	}
	statuses, err := git_model.GetLatestCommitStatus(ctx, pr.BaseRepo.ID, head, db.ListOptionsAll)
	return err != nil || len(statuses) > 0
}

// AgentTaskGit is the task's git for the doer, nil for an anonymous reader, whose permission in the repo perm is.
// It reads only what a code reader may, and anything of a pull request only for a reader of the repo's pull requests.
// A part it can't read degrades rather than failing the whole answer.
func AgentTaskGit(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (*api.AgentTaskGit, error) {
	out := &api.AgentTaskGit{Commits: []*api.AgentGitCommit{}, Blocker: openPullNotReady(task), Settling: task.Status.IsActive()}
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		return sameFilesGit(ctx, repo, task, out)
	}
	_, _, upstreamRepo := upstreamOf(repo) // its pull requests open upstream, through Send upstream
	project, err := projectGit(ctx, doer, perm, repo, task)
	if err != nil {
		return nil, err
	}
	out.Project, out.Settling = project, out.Settling || project != nil && project.State == "unknown"
	if task.Branch == "" {
		var err error
		if out.Files, err = startFiles(ctx, repo, task); err != nil && !errors.Is(err, errNoFiles) {
			log.Error("AgentTaskGit: start of task %d in repo %d: %v", task.Index, repo.ID, err)
		}
		projectLinks(repo, task, out)
		switch {
		case upstreamRepo:
			out.Blocker = "upstream"
		case out.Blocker == "":
			out.Blocker = openPullForbidden(task, doer, perm)
		}
		return out, nil
	}
	var pr *issues_model.PullRequest
	hasPull := false
	if perm.CanRead(unit_model.TypePullRequests) {
		var err error
		if pr, hasPull, err = taskPull(ctx, repo, task); err != nil {
			log.Error("AgentTaskGit: pull request of task %d in repo %d: %v", task.Index, repo.ID, err)
		}
	}
	link := repo.Link()
	branch := &api.AgentGitBranch{
		Name: task.Branch, Base: task.BaseBranch, State: "ok",
		URL:        link + "/src/branch/" + util.PathEscapeSegments(task.Branch),
		BaseURL:    link + "/src/branch/" + util.PathEscapeSegments(task.BaseBranch),
		CompareURL: link + "/compare/" + util.PathEscapeSegments(task.BaseBranch) + "..." + util.PathEscapeSegments(task.Branch),
		CommitsURL: link + "/commits/branch/" + util.PathEscapeSegments(task.Branch),
	}
	out.Branch = branch
	r, err := resolveTaskRange(ctx, repo, task, pr, hasPull)
	if err != nil {
		return nil, err
	}
	base, head, withMerge, pushed := r.base, r.head, r.withMerge, r.pushed
	branch.State, branch.HeadSHA, branch.BaseUpstream = r.state, head, r.baseUpstream
	if out.Files = filesOf(task, r); out.Files != nil {
		out.Files.EditURL = taskEditBase(ctx, doer, perm, repo, task, r, pr, hasPull)
	}
	if r.fromPull {
		branch.CommitsURL = pr.Issue.Link() + "/commits"
	}
	projectLinks(repo, task, out)

	asked, known := head != "" && base != "", false
	if asked {
		facts := loadGitFacts(ctx, repo, base, head, withMerge)
		if facts.err == nil {
			known = true
			branch.Ahead, branch.Behind = facts.ahead, facts.behind
			out.Merge = facts.merge
			commits := facts.commits
			if len(commits) > gitContextCommits {
				commits = commits[:gitContextCommits]
			}
			out.More = facts.ahead - len(commits)
			turns, err := taskBuildTurns(ctx, task)
			if err != nil {
				return nil, err
			}
			out.Commits = annotateCommits(commits, turns, task.Status == agent.StatusRunning || task.Status == agent.StatusNeedsYou)
			for _, c := range out.Commits {
				c.URL = link + "/commit/" + c.SHA
			}
		} else if withMerge {
			out.Merge = &api.AgentGitMerge{State: "unknown", Files: []string{}}
		}
	}
	if head != "" {
		var err error
		if out.Checks, err = commitChecks(ctx, repo, head); err != nil {
			return nil, err
		}
		fresh := !pushed.IsZero() && time.Since(pushed) < gitContextSettle
		out.Settling = out.Settling || asked && !known || out.Checks.State == "pending" || out.Checks.State == "none" && fresh
	}
	shas := make([]string, 0, len(out.Commits)+gitCheckpointChecks)
	for _, c := range out.Commits {
		shas = append(shas, c.SHA)
	}
	var checkpoints []string
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where("task_id = ? AND checkpoint <> ''", task.ID).
		OrderBy("seq DESC").Limit(gitCheckpointChecks).Cols("checkpoint").Find(&checkpoints); err != nil {
		log.Error("AgentTaskGit: checkpoints of task %d in repo %d: %v", task.Index, repo.ID, err)
	}
	for _, sha := range checkpoints {
		if !slices.Contains(shas, sha) {
			shas = append(shas, sha)
		}
	}
	if checks, err := checksBySHA(ctx, repo, shas); err != nil {
		log.Error("AgentTaskGit: statuses of task %d in repo %d: %v", task.Index, repo.ID, err)
	} else {
		out.CommitChecks = checks
	}
	if hasPull {
		var err error
		if out.Pull, err = pullOf(ctx, pr); err != nil {
			log.Error("AgentTaskGit: pull request #%d in repo %d: %v", pr.Index, repo.ID, err)
		}
	}
	var ciSettling bool
	out.CIBranches, ciSettling = taskCIBranchesGit(ctx, doer, task)
	out.FleetDraft = taskFleetDraftGit(ctx, doer, task)
	var reposOpenable, reposSettling bool
	out.Repos, reposOpenable, reposSettling, out.ReposMerged = taskReposGit(ctx, doer, task)
	out.MergeAll = taskMergeAllGit(ctx, doer, repo, task)
	out.Settling = out.Settling || ciSettling || reposSettling

	switch {
	case upstreamRepo:
		out.Blocker = "upstream"
	case out.Blocker != "":
	case hasPull && pullHolds(pr, r):
		out.Blocker = "pull_exists"
	case branch.State != "ok":
		out.Blocker = "no_branch"
	case asked && !known:
		out.Blocker = "unknown" // git didn't answer in time; the page asks again
	case branch.Ahead == 0:
		out.Blocker = "nothing_ahead"
	default:
		out.Blocker = openPullForbidden(task, doer, perm)
	}
	if reposOpenable && (out.Blocker == "pull_exists" || out.Blocker == "nothing_ahead") {
		out.Blocker = "" // an added repo's pull request can still open
	}
	return out, nil
}

// taskRange is where the task's work stands for a reader: its head, the base it counts from and the branch's state.
type taskRange struct {
	base, head   string
	state        string // ok, merged, closed (by its pull request), deleted or missing
	withMerge    bool   // whether merging into the base applies
	baseUpstream bool
	fromPull     bool // base and head are the pull request's: its merge base and head ref
	pushed       time.Time
}

// resolveTaskRange resolves it, with the task's pull request when the reader may see one (hasPull). A ref it can't
// resolve is left empty.
func resolveTaskRange(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, pr *issues_model.PullRequest, hasPull bool) (taskRange, error) {
	resolve := func(rev string) string {
		sha, err := revParseCommit(ctx, repo, rev)
		if err != nil {
			log.Error("AgentTaskGit: resolve %q in repo %d: %v", rev, repo.ID, err)
		}
		return sha
	}
	r := taskRange{state: "ok", withMerge: true}
	r.head = resolve(git.BranchPrefix + task.Branch)
	if hasPull && pr.Issue.IsClosed {
		prHead := resolve(pr.GetGitHeadRefName())
		if pr.HasMerged && !movedPast(ctx, repo, r.head, prHead, resolve(git.BranchPrefix+task.BaseBranch)) || !pr.HasMerged && r.head == "" {
			// merged with no work since, or closed with its branch gone: what it held, as its head ref and merge base keep it
			r.state, r.withMerge, r.fromPull = util.Iif(pr.HasMerged, "merged", "closed"), false, true
			r.base, r.head = pr.MergeBase, prHead
			if r.head == "" && task.LastCheckpoint != "" {
				r.head = resolve(task.LastCheckpoint)
			}
			return r, nil
		}
	}
	branches, err := git_model.GetBranches(ctx, repo.ID, []string{task.Branch}, true)
	if err != nil {
		return r, err
	}
	if len(branches) > 0 && !branches[0].IsDeleted {
		r.pushed = branches[0].UpdatedUnix.AsTime()
	}
	if r.head == "" {
		r.state = util.Iif(len(branches) > 0 && branches[0].IsDeleted, "deleted", "missing")
		r.withMerge = false
		if task.LastCheckpoint != "" { // its objects outlive the branch until a gc
			r.head = resolve(task.LastCheckpoint)
		}
	}
	if r.base = resolve(git.BranchPrefix + task.BaseBranch); r.base == "" { // the base is gone: count from where the task began
		r.base, r.withMerge = task.BranchSHA, false
	}
	if _, _, ok := upstreamOf(repo); ok { // a branch started from the upstream's base counts from it, as Send upstream sends it
		if up := resolve(agent.UpstreamRefPrefix + "heads/" + task.BaseBranch); up != "" && isAncestor(ctx, repo, task.BranchSHA, up) {
			r.base, r.withMerge, r.baseUpstream = up, false, true
		}
	}
	return r, nil
}

// isAncestor reports whether commit a is an ancestor of commit b, or b itself; false when git can't tell.
func isAncestor(ctx context.Context, repo *repo_model.Repository, a, b string) bool {
	if a == "" {
		return false
	}
	_, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(a, b).WithRepo(repo).RunStdString(ctx)
	if err != nil && !gitcmd.IsErrorExitCode(err, 1) {
		log.Warn("is %s an ancestor of %s in repo %d: %v", a, b, repo.ID, err)
	}
	return err == nil
}

// recordTaskPull records a pull request opened from a task's branch to its base as the task's, as an agent's own tea or a
// person by hand opens it, so the task keeps it once it is merged or closed. A task whose pull request stands keeps it.
func recordTaskPull(ctx context.Context, pr *issues_model.PullRequest) error {
	if pr.HeadRepoID != pr.BaseRepoID || pr.Flow != issues_model.PullRequestFlowGithub {
		return nil
	}
	task, has, err := db.Get[anorak_model.AgentTask](ctx, builder.Eq{"repo_id": pr.BaseRepoID, "branch": pr.HeadBranch})
	if err != nil || !has || task.BaseBranch != pr.BaseBranch || task.PRIndex == pr.Index {
		return err
	}
	repo := *pr.Issue.Repo // the write reloads its repo in place, and later notifiers share this one
	written, err := appendAgentTask(ctx, &repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.Branch != pr.HeadBranch || task.BaseBranch != pr.BaseBranch || task.PRIndex == pr.Index {
			return &writePlan{done: true}, nil
		}
		if task.PRIndex != 0 {
			if keeps, err := recordedKeeps(ctx, pr.BaseRepoID, task.PRIndex, pr.Index); err != nil || keeps {
				return &writePlan{done: true}, err
			}
		}
		data, err := json.Marshal(agent.PROpened{Index: pr.Index})
		if err != nil {
			return nil, err
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindPROpened, Actor: agent.Actor{Type: agent.ActorUser, UserID: pr.Issue.PosterID}, Data: data}}}, nil
	})
	if err != nil || written.task == nil || !needsPullLines(written.task) {
		return err
	}
	return syncTaskPullLines(ctx, &repo, written.task.Index)
}

// projectLinks points a project chat's links at the project's own pages, none of which is a code page.
func projectLinks(repo *repo_model.Repository, task *anorak_model.AgentTask, out *api.AgentTaskGit) {
	if out.Project == nil {
		return
	}
	if b := out.Branch; b != nil {
		b.URL = ProjectStateLink(repo, "files", &ProjectState{Chat: task})
		b.CompareURL, b.CommitsURL = ProjectCompareLink(repo, task.Index), ProjectCompareLink(repo, task.Index)
		b.BaseURL = repo.Link()
	}
	if f := out.Files; f != nil {
		s := &ProjectState{}
		if f.Of == "branch" {
			s.Chat = task
			if out.Branch == nil || f.SHA != out.Branch.HeadSHA {
				s.At = f.SHA
			}
		}
		f.URL = ProjectStateLink(repo, "files", s)
	}
}
