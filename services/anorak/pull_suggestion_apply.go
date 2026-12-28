// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	pull_service "gitea.dev/services/pull"
	files_service "gitea.dev/services/repository/files"

	"xorm.io/builder"
)

// ApplyAnswer is what Apply answers: the commit that applied the suggested change, who applied it and when.
type ApplyAnswer struct {
	SHA       string    `json:"sha"`
	By        string    `json:"by"`
	AppliedAt time.Time `json:"applied_at"`
}

var (
	errApplyNotFound = agentErr(http.StatusNotFound, "not_found", "no such comment")
	errApplyStale    = agentErr(http.StatusConflict, "stale", "These lines changed since the review")
	errApplyMoved    = agentErr(http.StatusConflict, "moved", "New commits arrived. Look at them and click again.")
	errApplyBusy     = agentErr(http.StatusConflict, "applying", "Someone is applying this right now")
	errNoSuggestion  = agentErr(http.StatusUnprocessableEntity, "no_suggestion", "This comment has no suggested change")
)

// applyBeforeRecord runs between Apply's push and its record, for tests: an error stops there, as a crash would.
var applyBeforeRecord func(context.Context) error

// MockApplyBeforeRecord makes fn run between Apply's push and its record until the returned func restores none.
func MockApplyBeforeRecord(fn func(context.Context) error) func() {
	applyBeforeRecord = fn
	return func() { applyBeforeRecord = nil }
}

// ApplySuggestion commits the suggested change of the code comment commentID to its pull request's head branch as doer
// (docs/anorak/agents.md, "Apply"), under the suggestion's lock from the claim through the push to the record, so one
// click never makes two commits. A retry with the same key gets the same answer.
func ApplySuggestion(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, commentID int64, key string) (*ApplyAnswer, error) {
	if !setting.AnorakAgents.PullReviews || !AgentsEligible(ctx, repo) {
		return nil, errApplyNotFound
	}
	comment, err := issues_model.GetCommentWithRepoID(ctx, repo.ID, commentID)
	if issues_model.IsErrCommentNotExist(err) || err == nil && (!comment.Issue.IsPull || comment.Type != issues_model.CommentTypeCode) {
		return nil, errApplyNotFound
	} else if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypePullRequests) {
		return nil, errApplyNotFound
	}
	s, has, err := anorak_model.GetPullSuggestionByComment(ctx, commentID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errNoSuggestion
	}
	if key == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	}
	clientKey := serverDigest(strconv.FormatInt(doer.ID, 10), strconv.FormatInt(repo.ID, 10), "comment:"+strconv.FormatInt(commentID, 10), "apply", key)
	if receipt, has, err := db.Get[anorak_model.AgentReceipt](ctx, builder.Eq{"client_key": clientKey}); err != nil {
		return nil, err
	} else if has { // a done receipt never changes, so it needs no lock
		answer := &ApplyAnswer{}
		return answer, json.Unmarshal([]byte(receipt.Response), answer)
	}
	pr, err := issues_model.GetPullRequestByIssueID(ctx, comment.IssueID)
	if err != nil {
		return nil, err
	}
	pr.Issue, pr.BaseRepo = comment.Issue, repo
	if err := pr.LoadHeadRepo(ctx); err != nil {
		return nil, err
	}
	if pr.HeadRepo == nil {
		return nil, errApplyStale
	}
	if may, err := mayPushPullHead(ctx, pr, doer); err != nil {
		return nil, err
	} else if !may {
		return nil, agentErr(http.StatusForbidden, "forbidden", "Only someone who can push to %s can apply this", pr.HeadBranch)
	}
	if pr.Flow == issues_model.PullRequestFlowAGit { // its head is no branch anyone pushes to
		return nil, errApplyStale
	}
	if pr.Issue.IsClosed || pr.HasMerged {
		return nil, agentErr(http.StatusConflict, "closed", "This pull request is closed")
	}
	if err := fixRefusal(s); err != nil {
		return nil, err
	}
	ok, release, err := globallock.TryLock(ctx, anorak_model.PullSuggestionLockKey(s.ID))
	if err != nil {
		return nil, err
	} else if !ok {
		return nil, errApplyBusy
	}
	defer release()
	if err := catchUpRepoAgentTasks(ctx, repo.ID); err != nil { // a fix task whose create stopped before its projection counts
		return nil, err
	}
	return applySuggestionLocked(ctx, doer, pr, s.ID, clientKey)
}

// applySuggestionLocked is ApplySuggestion's work under the suggestion's lock: a claim left by a request that stopped
// is settled first, then the claim, the check at the claimed head, the commit and the record with its receipt.
func applySuggestionLocked(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, id int64, key string) (*ApplyAnswer, error) {
	s, has, err := db.GetByID[anorak_model.PullSuggestion](ctx, id)
	if err != nil {
		return nil, err
	} else if !has { // deleted with its comment meanwhile
		return nil, errApplyNotFound
	}
	if s.ClaimedBy != 0 {
		claimer := s.ClaimedBy
		answer, err := settleSuggestionClaim(ctx, pr, s)
		if err != nil {
			return nil, err
		}
		if answer != nil && claimer == doer.ID { // this person's earlier click, which stopped before its record
			return answer, db.WithTx(ctx, func(ctx context.Context) error { return writeApplyReceipt(ctx, pr, s, key, answer) })
		}
	}
	if err := fixRefusal(s); err != nil {
		return nil, err
	}
	head, err := revParseCommit(ctx, pr.HeadRepo, git.BranchPrefix+pr.HeadBranch)
	if err != nil {
		return nil, err
	} else if head == "" {
		return nil, errApplyStale
	}
	if ok, err := anorak_model.ClaimPullSuggestion(ctx, s.ID, doer.ID, head, key); err != nil {
		return nil, err
	} else if !ok {
		return nil, errApplyBusy
	}
	s.ClaimedBy, s.ClaimedHead = doer.ID, head
	sha, err := commitSuggestion(ctx, doer, pr, s)
	if _, kept := errors.AsType[claimKept](err); kept {
		return nil, err
	} else if err != nil {
		return nil, errors.Join(err, anorak_model.ReleasePullSuggestion(ctx, s.ID, doer.ID))
	}
	if applyBeforeRecord != nil {
		if err := applyBeforeRecord(ctx); err != nil {
			return nil, err
		}
	}
	return recordApplied(ctx, pr, s, sha, doer.ID, doer.Name, key)
}

// mayPushPullHead says whether doer can push to the pull request's head branch (docs/anorak/agents.md, "Apply": Code
// write on the head repository, or a base writer when the fork allows maintainer edits), the head repository loaded.
func mayPushPullHead(ctx context.Context, pr *issues_model.PullRequest, doer *user_model.User) (bool, error) {
	if pr.HeadRepo == nil {
		return false, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, pr.HeadRepo, doer)
	if err != nil {
		return false, err
	}
	return issues_model.CanMaintainerWriteToBranch(ctx, perm, pr.HeadBranch, doer), nil
}

// claimKept is a failure after which the claim stays: the push may have happened and its commit couldn't be looked for.
type claimKept struct{ error }

func (e claimKept) Unwrap() error { return e.error }

// commitSuggestion checks the suggestion at its claimed head and commits it there, answering the commit; an error but
// claimKept means nothing was pushed: a push whose outcome is unknown is looked for by its content before it answers.
func commitSuggestion(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, s *anorak_model.PullSuggestion) (string, error) {
	blob, fits, err := suggestionAt(ctx, pr.HeadRepo, s.ClaimedHead, s)
	if err != nil {
		return "", err
	} else if !fits {
		return "", errApplyStale
	}
	text := applySuggestionText(blob, s)
	if text == blob {
		return "", errNoSuggestion
	}
	resp, err := files_service.ChangeRepoFiles(ctx, pr.HeadRepo, doer, &files_service.ChangeRepoFilesOptions{
		OldBranch: pr.HeadBranch, LastCommitID: s.ClaimedHead, RequireLastCommit: true,
		Message: fmt.Sprintf("Apply the review's suggestion on %s line %d\n\nAnorak-Suggestion: %d", path.Base(s.Path), s.Line, s.CommentID),
		Files:   []*files_service.ChangeRepoFile{{Operation: "update", TreePath: s.Path, ContentReader: strings.NewReader(text)}},
	})
	rejected, isRejected := errors.AsType[*git.ErrPushRejected](err)
	switch {
	case err == nil:
		return resp.Commit.SHA, nil
	case git.IsErrPushOutOfDate(err), files_service.IsErrCommitIDDoesNotMatch(err):
		return "", errApplyMoved
	case git_model.IsErrBranchNotExist(err), git.IsErrBranchNotExist(err):
		return "", errApplyStale
	case files_service.IsErrUserCannotCommit(err): // also a branch requiring signed commits the server can't sign
		return "", agentErr(http.StatusConflict, "protected", "Cannot commit to protected branch %q.", pr.HeadBranch)
	case pull_service.IsErrFilePathProtected(err):
		return "", agentErr(http.StatusConflict, "protected", "%s", err.Error())
	case isRejected:
		return "", agentErr(http.StatusConflict, "protected", "%s", cmp.Or(strings.TrimSpace(rejected.Message), "The push was refused"))
	}
	sha, found, findErr := findSuggestionCommit(ctx, pr, s) // it may have pushed before failing
	if findErr != nil {
		return "", claimKept{errors.Join(err, findErr)}
	} else if found {
		return sha, nil
	}
	return "", err
}

// settleSuggestionClaim settles the claim of a request that stopped before its record, which held the lock until then:
// the commit it pushed, found by its content alone, is recorded as applied by the claimer, otherwise the claim is
// released. The caller holds the suggestion's lock.
//
// The claiming request's key gets the answer it would have given, so its retry answers the same; nil when released.
func settleSuggestionClaim(ctx context.Context, pr *issues_model.PullRequest, s *anorak_model.PullSuggestion) (*ApplyAnswer, error) {
	var answer *ApplyAnswer
	if sha, found, err := findSuggestionCommit(ctx, pr, s); err != nil {
		return nil, err // the claim stays until the commit can be looked for
	} else if found {
		_, claimer, err := user_model.GetPossibleUserByID(ctx, s.ClaimedBy) // a deleted account answers as the ghost
		if err != nil {
			return nil, err
		}
		if answer, err = recordApplied(ctx, pr, s, sha, s.ClaimedBy, claimer.Name, s.ClaimedKey); err != nil {
			return nil, err
		}
	} else if err := anorak_model.ReleasePullSuggestion(ctx, s.ID, s.ClaimedBy); err != nil {
		return nil, err
	}
	s.ClaimedBy, s.ClaimedUnix, s.ClaimedHead, s.ClaimedKey = 0, 0, "", ""
	return answer, nil
}

// findSuggestionCommit is the commit on the head branch whose only parent is the claimed head and whose only change is
// the suggestion's file, with exactly the content Apply writes there. Author, committer and message are never read:
// anyone who can push can write them. A git error is an error, never "not found", so a claim isn't released on it.
func findSuggestionCommit(ctx context.Context, pr *issues_model.PullRequest, s *anorak_model.PullSuggestion) (string, bool, error) {
	repo := pr.HeadRepo
	tip, err := revParseCommit(ctx, repo, git.BranchPrefix+pr.HeadBranch)
	if err != nil || tip == "" || tip == s.ClaimedHead {
		return "", false, err
	}
	if claimed, err := revParseCommit(ctx, repo, s.ClaimedHead); err != nil || claimed == "" {
		return "", false, err // gone from the repository after a force-push, so nothing on the branch builds on it
	}
	blob, fits, err := suggestionAt(ctx, repo, s.ClaimedHead, s)
	if err != nil || !fits { // a claim whose lines didn't fit never pushed
		return "", false, err
	}
	want := applySuggestionText(blob, s)
	out, _, err := gitcmd.NewCommand("rev-list", "--ancestry-path", "--parents").AddDynamicArguments(s.ClaimedHead + ".." + tip).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return "", false, err
	}
	for line := range strings.Lines(out) {
		ids := strings.Fields(line)
		if len(ids) != 2 || ids[1] != s.ClaimedHead {
			continue
		}
		if is, err := suggestionCommitIs(ctx, repo, s, ids[0], want); err != nil || is {
			return ids[0], is, err
		}
	}
	return "", false, nil
}

// suggestionCommitIs is whether commit c changes only the suggestion's file, keeping its mode, to want.
func suggestionCommitIs(ctx context.Context, repo *repo_model.Repository, s *anorak_model.PullSuggestion, c, want string) (bool, error) {
	raw, _, err := gitcmd.NewCommand("diff-tree", "-r", "-z", "--no-renames", "--raw").AddDynamicArguments(s.ClaimedHead, c).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return false, err
	}
	parts := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00") // ":<old mode> <new mode> <old> <new> M", path
	if len(parts) != 2 || parts[1] != s.Path {
		return false, nil
	}
	f := strings.Fields(parts[0])
	if len(f) != 5 || f[0][1:] != f[1] || f[4] != "M" {
		return false, nil
	}
	got, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(f[3]).WithRepo(repo).RunStdString(ctx)
	return err == nil && got == want, err
}

// suggestionAt is the suggestion's file at sha, and whether the suggestion still fits it: a regular file no bigger
// than maxSuggestionFile whose lines line..end_line, and the context stored with them, are where the review saw them.
func suggestionAt(ctx context.Context, repo *repo_model.Repository, sha string, s *anorak_model.PullSuggestion) (string, bool, error) {
	entry, _, lsErr := gitcmd.NewCommand("ls-tree").AddDynamicArguments(sha).AddDashesAndList(s.Path).WithRepo(repo).RunStdString(ctx)
	if lsErr != nil {
		return "", false, lsErr
	}
	if !strings.HasPrefix(entry, "100644 blob ") && !strings.HasPrefix(entry, "100755 blob ") {
		return "", false, nil // gone, renamed, a link, a folder or a submodule
	}
	blob, ok, err := suggestionBlob(ctx, repo, sha, s.Path)
	if err != nil || !ok {
		return "", false, err
	}
	return blob, suggestionFits(suggestionLines(blob), s), nil
}

// suggestionFits is whether the lines and the context stored with the suggestion are at the same places in lines.
func suggestionFits(lines []string, s *anorak_model.PullSuggestion) bool {
	if s.Line < 1 || s.EndLine < s.Line || s.EndLine > len(lines) {
		return false
	}
	old, before, after := suggestionContext(lines, s.Line, s.EndLine)
	return slices.Equal(old, s.OldLines) && slices.Equal(before, s.BeforeLines) && slices.Equal(after, s.AfterLines)
}

// applySuggestionText is blob with the suggestion's lines replaced by its new lines, written with the line ending of
// the first line replaced, the file's last newline kept as it was.
func applySuggestionText(blob string, s *anorak_model.PullSuggestion) string {
	lines := suggestionLines(blob)
	cr := strings.HasSuffix(lines[s.Line-1], "\r")
	repl := make([]string, len(s.NewLines))
	for i, l := range s.NewLines {
		repl[i] = strings.TrimSuffix(l, "\r")
		if cr {
			repl[i] += "\r"
		}
	}
	lastNL := strings.HasSuffix(blob, "\n")
	out := append(append(append([]string{}, lines[:s.Line-1]...), repl...), lines[s.EndLine:]...)
	if len(out) == 0 {
		return ""
	}
	if !lastNL && s.EndLine == len(lines) {
		out[len(out)-1] = strings.TrimSuffix(out[len(out)-1], "\r")
	}
	text := strings.Join(out, "\n")
	if lastNL {
		text += "\n"
	}
	return text
}

// recordApplied records the suggestion as applied in sha by the person byID, with the receipt of the request's key, in
// one transaction, and answers it.
func recordApplied(ctx context.Context, pr *issues_model.PullRequest, s *anorak_model.PullSuggestion, sha string, byID int64, byName, key string) (*ApplyAnswer, error) {
	var answer *ApplyAnswer
	return answer, db.WithTx(ctx, func(ctx context.Context) error {
		applied, err := anorak_model.RecordPullSuggestion(ctx, s.ID, sha, byID)
		if err != nil {
			return err
		}
		s.AppliedSHA, s.AppliedBy, s.AppliedUnix = applied.AppliedSHA, applied.AppliedBy, applied.AppliedUnix
		answer = &ApplyAnswer{SHA: sha, By: byName, AppliedAt: applied.AppliedUnix.AsTime().UTC()}
		return writeApplyReceipt(ctx, pr, s, key, answer)
	})
}

// writeApplyReceipt keeps answer as the done receipt of the request's key, if it has none yet.
func writeApplyReceipt(ctx context.Context, pr *issues_model.PullRequest, s *anorak_model.PullSuggestion, key string, answer *ApplyAnswer) error {
	if key == "" {
		return nil
	}
	if has, err := db.Exist[anorak_model.AgentReceipt](ctx, builder.Eq{"client_key": key}); err != nil || has {
		return err
	}
	b, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return db.Insert(ctx, &anorak_model.AgentReceipt{
		OwnerID: pr.BaseRepo.OwnerID, RepoID: pr.BaseRepo.ID, ClientKey: key, Request: serverDigest("apply", strconv.FormatInt(s.CommentID, 10)),
		State: anorak_model.ReceiptDone, Response: string(b), DoneUnix: timeutil.TimeStampNow(),
	})
}

// appliedErr is the refusal of a suggestion applied already, with its commit.
func appliedErr(s *anorak_model.PullSuggestion) error {
	e := agentErr(http.StatusConflict, "applied", "Already applied in commit %s", s.AppliedSHA)
	e.Current = map[string]any{"sha": s.AppliedSHA}
	return e
}

// pullClaimCursor is the last claimed suggestion the pass looked at, so claims that keep failing take turns with the rest.
var pullClaimCursor atomic.Int64

// settleClaimedSuggestions settles up to n claims left by requests that stopped before their record (case 7 of
// "Healing lost reviews"), going on after the last one looked at, answering how many it looked at. A claim whose lock
// is held is its request's, still running.
func settleClaimedSuggestions(ctx context.Context, n int) int {
	claimed, err := anorak_model.ClaimedPullSuggestions(ctx, pullClaimCursor.Load(), n)
	if err == nil && len(claimed) < n && pullClaimCursor.Load() > 0 { // round to the first at the end
		var first []*anorak_model.PullSuggestion
		first, err = anorak_model.ClaimedPullSuggestions(ctx, 0, n-len(claimed))
		for _, s := range first {
			if s.ID <= pullClaimCursor.Load() {
				claimed = append(claimed, s)
			}
		}
	}
	if err != nil {
		log.Error("%s claimed suggestions: %v", logPrefix, err)
	}
	if len(claimed) > 0 {
		pullClaimCursor.Store(claimed[len(claimed)-1].ID)
	}
	for _, s := range claimed {
		if err := settleClaimedSuggestion(ctx, s.ID); err != nil {
			log.Error("%s settle the claim on suggestion %d: %v", logPrefix, s.ID, err)
		}
	}
	return len(claimed)
}

func settleClaimedSuggestion(ctx context.Context, id int64) error {
	ok, release, err := globallock.TryLock(ctx, anorak_model.PullSuggestionLockKey(id))
	if err != nil || !ok {
		return err
	}
	defer release()
	s, has, err := db.GetByID[anorak_model.PullSuggestion](ctx, id)
	if err != nil || !has || s.ClaimedBy == 0 || s.AppliedSHA != "" {
		return err
	}
	pr, err := issues_model.GetPullRequestByID(ctx, s.PullID)
	if issues_model.IsErrPullRequestNotExist(err) { // its row goes with it soon
		return anorak_model.ReleasePullSuggestion(ctx, s.ID, s.ClaimedBy)
	} else if err != nil {
		return err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	if err := pr.LoadHeadRepo(ctx); err != nil {
		return err
	}
	if pr.HeadRepo == nil { // nothing to find a commit in
		return anorak_model.ReleasePullSuggestion(ctx, s.ID, s.ClaimedBy)
	}
	_, err = settleSuggestionClaim(ctx, pr, s)
	return err
}
