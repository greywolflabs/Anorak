// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// When the host has commits Anorak doesn't (rule 7, issue 1601): the paused
// card lists them, and Bring them in merges the host's branch into Anorak's as the person who pressed it, through
// Anorak's own push path, so pushing can carry on.

// Why Bring them in left a branch as it was.
const (
	notMergedConflict  = "conflict"
	notMergedProtected = "protected" // branch protection doesn't let the presser push to it
	notMergedRefused   = "refused"   // Anorak's own push checks refused the merge
	notMergedUnrelated = "unrelated"
)

// hostCopy is a throwaway repository that reads the repository's objects without copying them and holds what it
// fetched from the host apart: the host's commits never show in the repository until a person brings them in.
type hostCopy struct {
	path  string
	repo  git.RepositoryFacade
	close func()
}

// fetchHostCopy fetches the host's branches into a hostCopy, the token in a header (rule 12), and gives where each
// points there; a branch the host no longer has is left out.
func fetchHostCopy(ctx context.Context, repo *repo_model.Repository, h publishHost, owner, name string, branches []string) (*hostCopy, map[string]string, error) {
	path, tmp, closeCopy, err := borrowingRepoAt(ctx, repo, "anorak-publish-host")
	if err != nil {
		return nil, nil, err
	}
	c := &hostCopy{path: path, repo: tmp, close: closeCopy}
	refspecs := make([]string, 0, len(branches))
	for _, b := range branches {
		refspecs = append(refspecs, "+refs/heads/"+b+":refs/host/"+b)
	}
	_, stderr, err := gitcmd.NewCommand("fetch", "--no-tags", "--no-write-fetch-head", "--quiet").AddDynamicArguments(h.gitURL(owner, name)).AddDynamicArguments(refspecs...).
		WithRepo(tmp).WithEnv(h.gitEnv()).WithTimeout(10 * time.Minute).RunStdString(ctx)
	if err != nil {
		c.close()
		return nil, nil, agentErr(http.StatusBadGateway, "upstream_unreachable", "reading %s's commits failed: %s", h.name(), cutUTF8(h.gitText(stderr), 500))
	}
	heads := map[string]string{}
	for _, b := range branches {
		if sha, err := refCommit(ctx, tmp, "refs/host/"+b); err != nil {
			c.close()
			return nil, nil, err
		} else if sha != "" {
			heads[b] = sha
		}
	}
	return c, heads, nil
}

// refCommit is the commit rev names in repo, empty when there is none.
func refCommit(ctx context.Context, repo git.RepositoryFacade, rev string) (string, error) {
	out, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(rev + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(out), err
}

// describeHostCommits fills in each differing branch's host commits Anorak doesn't have, as Send upstream's preview
// lists a task's, and remembers where the two sides meet for the host's compare page. A branch whose commits couldn't
// be read says so.
func describeHostCommits(ctx context.Context, repo *repo_model.Repository, h publishHost, owner, name string, d *publishDetail) {
	names := make([]string, 0, len(d.Branches))
	for _, b := range d.Branches {
		names = append(names, b.Name)
	}
	c, heads, err := fetchHostCopy(ctx, repo, h, owner, name, names)
	if err != nil {
		log.Warn("%s read %s's commits for %s: %v", logPrefix, h.name(), repo.FullName(), err)
	} else {
		defer c.close()
	}
	for i := range d.Branches {
		b := &d.Branches[i]
		theirs := heads[b.Name]
		if theirs == "" {
			b.FetchFailed = true
			continue
		}
		b.Theirs = theirs // what the list shows is what Bring them in merges
		if err := listHostCommits(ctx, c.repo, b, d); err != nil {
			log.Warn("%s list %s's commits on %s of %s: %v", logPrefix, h.name(), b.Name, repo.FullName(), err)
			b.FetchFailed, b.Commits, b.CommitCount = true, nil, 0
		}
	}
}

func listHostCommits(ctx context.Context, copyRepo git.RepositoryFacade, b *api.PublishBranch, d *publishDetail) error {
	span := b.Theirs
	if b.Ours != "" {
		span = b.Ours + ".." + b.Theirs
	}
	out, _, logErr := gitcmd.NewCommand("log", "--no-merges", "--format=%H%x00%s%x00%an").AddOptionFormat("--max-count=%d", upstreamPreviewMax).
		AddDynamicArguments(span).WithRepo(copyRepo).RunStdString(ctx)
	if logErr != nil {
		return logErr
	}
	b.Commits = nil
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if parts := strings.SplitN(line, "\x00", 3); len(parts) == 3 {
			b.Commits = append(b.Commits, api.PublishCommit{SHA: parts[0], Summary: parts[1], Author: parts[2]})
		}
	}
	count, _, countErr := gitcmd.NewCommand("rev-list", "--no-merges", "--count").AddDynamicArguments(span).WithRepo(copyRepo).RunStdString(ctx)
	if countErr != nil {
		return countErr
	}
	var err error
	if b.CommitCount, err = strconv.Atoi(strings.TrimSpace(count)); err != nil {
		return err
	}
	if b.Ours == "" {
		return nil
	}
	base, err := mergeBase(ctx, copyRepo, b.Ours, b.Theirs)
	if err != nil {
		return err
	}
	if base != "" {
		if d.Bases == nil {
			d.Bases = map[string]string{}
		}
		d.Bases[b.Name] = base
	}
	return nil
}

// mergeBase is where a and b meet, empty when they have no history in common.
func mergeBase(ctx context.Context, repo git.RepositoryFacade, a, b string) (string, error) {
	out, _, err := gitcmd.NewCommand("merge-base").AddDynamicArguments(a, b).WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(out), err
}

// publishCompareURL is the host's page of the commits on a branch that Anorak doesn't have.
func publishCompareURL(owner, name, base, theirs string) string {
	if base == "" {
		return "https://github.com/" + owner + "/" + name + "/commits/" + theirs
	}
	return "https://github.com/" + owner + "/" + name + "/compare/" + base + "..." + theirs
}

// BringInPublished brings the host's commits on a branch that differs into Anorak (rule 7): it fetches the host's
// branch with the presser's sign-in and merges theirs, the commit the card showed, into Anorak's branch as doer through
// Anorak's push path, a fast-forward when it can. Once it is in, pushing carries on and checks every branch again. When
// it can't merge cleanly, or Anorak doesn't let doer push to the branch, the branch stays as it was and the card says
// why. It holds the publish's claim meanwhile, as a push does, so no push runs at the same time.
func BringInPublished(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, theirs string) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errNotPublished
	}
	host := hostWord(row.Host)
	switch {
	case row.State == publishStopping:
		return nil, errPublishStopping
	case row.State == publishPushing:
		return nil, agentErr(http.StatusConflict, "busy", "a push is running: press again once it has ended")
	case row.State != publishPaused || row.Reason != publishDiverged:
		return nil, agentErr(http.StatusConflict, "not_diverged", "%s has no commits Anorak doesn't, as far as the last push saw", host)
	}
	d := readPublishDetail(row)
	i := slices.IndexFunc(d.Branches, func(b api.PublishBranch) bool { return b.Name == branch })
	if i < 0 {
		return nil, agentErr(http.StatusConflict, "not_diverged", "%s's %s has no commits Anorak doesn't, as far as the last push saw", host, branch)
	}
	if theirs == "" {
		theirs = d.Branches[i].Theirs
	} else if theirs != d.Branches[i].Theirs {
		return nil, agentErr(http.StatusConflict, "stale", "%s's %s moved since the card was drawn: it shows the new commits now", host, branch)
	}

	now := timeutil.TimeStampNow()
	claimed, err := db.GetEngine(ctx).ID(row.ID).Where("state = ? AND reason = ?", publishPaused, publishDiverged).
		Cols("state", "claimed_unix").Update(&anorak_model.Publish{State: publishPushing, ClaimedUnix: now})
	if err != nil {
		return nil, err
	} else if claimed == 0 {
		return nil, agentErr(http.StatusConflict, "busy", "publishing changed meanwhile: look again")
	}
	workCtx, cancel := context.WithTimeout(ctx, publishPushLimit())
	defer cancel()
	unregister := registerPublishRun(row.ID, cancel) // Stop publishing ends it

	var why *api.PublishBranch
	fresh, has, bringErr := anorak_model.GetPublish(ctx, repo.ID)
	switch {
	case bringErr != nil:
	case !has || fresh.State != publishPushing || fresh.ClaimedUnix != now:
		bringErr = errPublishStopping
	case fresh.Detail != row.Detail: // a push that ended just before the claim saw something newer
		bringErr = agentErr(http.StatusConflict, "stale", "what %s has changed since the card was drawn: it shows it now", host)
	default:
		why, bringErr = bringIn(workCtx, doer, repo, fresh, branch, theirs)
	}
	next := &anorak_model.Publish{State: publishPaused}
	cols := []string{"state", "claimed_unix"}
	switch {
	case bringErr != nil:
	case why != nil:
		d.Branches[i].NotMerged, d.Branches[i].NotMergedMessage, d.Branches[i].Conflicts = why.NotMerged, why.NotMergedMessage, why.Conflicts
		next.Detail = d.String()
		cols = append(cols, "detail")
	default: // in: the next push checks every branch again, also when only Push now pushes, since a push paused
		next = &anorak_model.Publish{State: publishQueued, PushWanted: true}
		cols = append(cols, "reason", "detail", "push_wanted", "attempts", "next_try_unix")
	}
	unregister()                          // before the claim goes, so the next claimant's registration stays
	saveCtx := context.WithoutCancel(ctx) // whatever happened to the request, the claim is given back
	if _, err := db.GetEngine(saveCtx).ID(row.ID).Where("state = ? AND claimed_unix = ?", publishPushing, now).Cols(cols...).Update(next); err != nil {
		return nil, err
	}
	if err := endStoppedPublish(saveCtx, row); err != nil { // Stop publishing came meanwhile
		return nil, err
	}
	if bringErr != nil {
		return nil, bringErr
	}
	if next.PushWanted {
		enqueuePublish(repo.ID)
	}
	return GetPublishState(ctx, doer, repo)
}

// bringIn does Bring them in for a claimed publish: nil when theirs is in Anorak's branch now, else why it isn't.
func bringIn(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, row *anorak_model.Publish, branch, theirs string) (*api.PublishBranch, error) {
	notMerged := func(code, format string, args ...any) (*api.PublishBranch, error) {
		return &api.PublishBranch{NotMerged: code, NotMergedMessage: fmt.Sprintf(format, args...)}, nil
	}
	h, _, err := signedInHost(ctx, repo, doer, row.Host, row.BaseURL) // the presser's sign-in, never another person's (rule 2)
	if err != nil {
		return nil, err
	}
	if err := h.allowed(); err != nil {
		return nil, err
	}
	c, _, err := fetchHostCopy(ctx, repo, h, row.Owner, row.Name, []string{branch})
	if err != nil {
		return nil, err
	}
	defer c.close()
	if sha, err := refCommit(ctx, c.repo, theirs); err != nil {
		return nil, err
	} else if sha != theirs {
		return nil, agentErr(http.StatusConflict, "stale", "%s's %s no longer has the commits the card showed: press Push now to see what it has", h.name(), branch)
	}

	ours, err := refCommit(ctx, repo, git.BranchPrefix+branch)
	if err != nil {
		return nil, err
	} else if ours == "" {
		return nil, agentErr(http.StatusConflict, "no_branch", "%s isn't a branch in Anorak any more", branch)
	}
	if in, err := isAncestorCommit(ctx, c.repo, theirs, ours); err != nil || in { // in already, maybe by hand
		return nil, err
	}
	next := theirs
	if ff, err := isAncestorCommit(ctx, c.repo, ours, theirs); err != nil {
		return nil, err
	} else if !ff {
		base, err := mergeBase(ctx, c.repo, ours, theirs)
		if err != nil {
			return nil, err
		} else if base == "" {
			return notMerged(notMergedUnrelated, "%s's %s and Anorak's have no history in common", h.name(), branch)
		}
		tree, conflict, files, err := git.MergeTree(ctx, c.repo, ours, theirs, base)
		if err != nil {
			return nil, err
		} else if conflict {
			why, _ := notMerged(notMergedConflict, "%s's %s and Anorak's change the same lines", h.name(), branch)
			why.Conflicts = files
			return why, nil
		}
		if next, err = mergeCommit(ctx, doer, c.repo, h, row, branch, ours, theirs, tree); err != nil {
			return nil, err
		}
	}

	if msg, err := protectedFor(ctx, doer, repo, branch); err != nil {
		return nil, err
	} else if msg != "" {
		return notMerged(notMergedProtected, "%s", msg)
	}
	err = git.PushFromLocal(ctx, c.path, repo, git.PushOptions{
		Branch:         next + ":" + git.BranchPrefix + branch,
		ForceWithLease: git.BranchPrefix + branch + ":" + ours, // only from where it was
		Env:            repo_module.PushingEnvironment(doer, repo),
	})
	if pushErr, ok := errors.AsType[*git.ErrPushRejected](err); ok && !strings.Contains(pushErr.StdErr, "stale info") {
		return notMerged(notMergedRefused, "Anorak didn't take the merge into %s: %s", branch, cutUTF8(util.SanitizeCredentialURLs(h.redact(pushErr.Message)), 500))
	} else if err != nil && (git.IsErrPushRejected(err) || git.IsErrPushOutOfDate(err)) {
		return nil, agentErr(http.StatusConflict, "moved", "%s moved in Anorak meanwhile: press again", branch)
	}
	return nil, err
}

// mergeCommit makes, in the host copy, the merge of theirs into ours with tree, as doer.
func mergeCommit(ctx context.Context, doer *user_model.User, copyRepo git.RepositoryFacade, h publishHost, row *anorak_model.Publish, branch, ours, theirs, tree string) (string, error) {
	sig := doer.NewGitSig()
	when := sig.When.Format(time.RFC3339)
	env := []string{
		"GIT_AUTHOR_NAME=" + sig.Name, "GIT_AUTHOR_EMAIL=" + sig.Email, "GIT_AUTHOR_DATE=" + when,
		"GIT_COMMITTER_NAME=" + sig.Name, "GIT_COMMITTER_EMAIL=" + sig.Email, "GIT_COMMITTER_DATE=" + when,
	}
	msg := fmt.Sprintf("Merge %s's %s into %s\n\nFrom %s, brought in by %s.\n", h.name(), branch, branch, h.webURL(row.Owner, row.Name), doer.Name)
	out, _, err := gitcmd.NewCommand("commit-tree", "--no-gpg-sign").AddOptionValues("-p", ours).AddOptionValues("-p", theirs).AddArguments("-F", "-").
		AddDynamicArguments(tree).WithEnv(env).WithStdinBytes([]byte(msg)).WithRepo(copyRepo).RunStdString(ctx)
	if err != nil {
		return "", fmt.Errorf("commit-tree: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// protectedFor says why branch protection won't let doer push to branch, or nothing when it will; the hook checks the
// rest (protected files, signed commits) as the push goes.
func protectedFor(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) (string, error) {
	if blocked, err := pushBlocked(ctx, doer, repo, branch); err != nil || !blocked {
		return "", err
	}
	return fmt.Sprintf("branch protection doesn't let you push to %s: bring them in by hand, for example through a pull request", branch), nil
}

// pushBlocked reports whether branch protection won't let doer push to branch.
func pushBlocked(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) (bool, error) {
	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repo.ID, branch)
	if err != nil || pb == nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	return !pb.CanUserPush(ctx, doer, perm), nil
}

// MockGitLabGit points GitLab's git addresses at folders under dir, for tests in other packages; it gives back the undo.
func MockGitLabGit(dir string) func() {
	was := gitlabGitURL
	gitlabGitURL = func(_, owner, name string) string { return "file://" + dir + "/" + owner + "/" + name + ".git" }
	return func() { gitlabGitURL = was }
}

// MockGitHub points GitHub's API and git addresses at fakes, for tests in other packages; it gives back the undo.
func MockGitHub(apiURL, gitURL string) func() {
	wasAPI, wasGit := githubAPI, upstreamGit
	githubAPI, upstreamGit = apiURL, gitURL
	return func() { githubAPI, upstreamGit = wasAPI, wasGit }
}
