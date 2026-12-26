// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

// afterPullReviewCommit runs in tests between an approval's commit and the head's second read.
var afterPullReviewCommit func(ctx context.Context)

// postPullAnswers posts the answers and replies of the row's task that wait and whose turns ended, oldest first (docs/
// anorak/agents.md, "Posting a review"), under the pull request's lock. It answers the reason of the last answer it
// dropped.
func postPullAnswers(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview) (string, error) {
	if !setting.AnorakAgents.PullReviews {
		return "", nil
	}
	task, err := pullRowTask(ctx, repo, row)
	if err != nil || task == nil {
		return "", err
	}
	turns, err := anorak_model.WaitingPullAnswers(ctx, task.ID)
	if err != nil {
		return "", err
	}
	dropped := ""
	for _, turn := range turns {
		if turn.Review == nil || turn.Review.Pull == nil {
			continue
		}
		if turn.Review.Pull.Reply != nil { // a dropped reply changes no state
			if turn.ReplyText != "" {
				if err := postPullReply(ctx, repo, pr, row, task, turn); err != nil {
					return dropped, err
				}
			}
			continue
		}
		if turn.Answer == nil {
			continue
		}
		reason, err := postPullAnswer(ctx, repo, pr, row, task.Index, turn)
		if err != nil {
			return dropped, err
		}
		dropped = cmp.Or(reason, dropped)
	}
	return dropped, nil
}

// postPullAnswer posts one answer, checked again, or drops it with its reason. A posting that committed before a crash
// is found by its marker and only journaled.
func postPullAnswer(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, index int64, turn *anorak_model.AgentTurn) (string, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil || !has {
		return "", err
	}
	if made, err := anorak_model.AgentMadeCommentsOfTurn(ctx, task.ID, turn.TurnID); err != nil {
		return "", err
	} else if len(made) > 0 && made[0].Kind == anorak_model.MadeCommentReview {
		review, err := issues_model.GetReviewByID(ctx, made[0].ReviewID)
		if err != nil && !issues_model.IsErrReviewNotExist(err) {
			return "", err
		}
		d := postedOf(turn, made[0].ReviewID)
		d.Approved = review != nil && review.Type == issues_model.ReviewTypeApprove
		d.Dismissed = made[0].Dismissed
		if d.Approved && review.Dismissed { // the head moved while it was posted
			d.Dismissed = append(d.Dismissed, review.ID)
		}
		for _, m := range made[1:] {
			d.Comments = append(d.Comments, m.CommentID)
		}
		return "", writePullAnswer(ctx, repo, index, turn.TurnID, agent.KindPullReviewPosted, d)
	}
	person, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil && !user_model.IsErrUserNotExist(err) {
		return "", err
	}
	reason, err := pullPostRefusal(ctx, repo, pr, row, person)
	if err != nil {
		return "", err
	}
	if reason != "" {
		return reason, writePullAnswer(ctx, repo, index, turn.TurnID, agent.KindPullReviewDropped, agent.PullReviewDropped{Turn: turn.TurnID, Reason: reason})
	}
	d, err := postPullReview(ctx, repo, pr, row, task, turn, person)
	if err != nil {
		return "", err
	}
	return "", writePullAnswer(ctx, repo, index, turn.TurnID, agent.KindPullReviewPosted, d)
}

// postPullReply posts a reply turn's answer in its conversation, checked again as an answer is, or drops it with its
// reason. A reply that committed before a crash is found by its marker and only journaled.
func postPullReply(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) error {
	posted := func(commentID int64, reason string) error {
		return writePullAnswer(ctx, repo, task.Index, turn.TurnID, agent.KindPullReplyPosted, agent.PullReplyPosted{Turn: turn.TurnID, CommentID: commentID, Reason: reason})
	}
	made, err := anorak_model.AgentMadeCommentsOfTurn(ctx, task.ID, turn.TurnID)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(made, func(m *anorak_model.AgentMadeComment) bool { return m.Kind == anorak_model.MadeCommentReply }); i >= 0 {
		return posted(made[i].CommentID, "")
	}
	person, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil && !user_model.IsErrUserNotExist(err) {
		return err
	}
	reason, err := pullPostRefusal(ctx, repo, pr, row, person)
	if err != nil || reason != "" {
		return cmp.Or(err, posted(0, reason))
	}
	first, err := pullReplyFirst(ctx, pr, turn)
	if err != nil {
		return err
	}
	if first == nil { // the conversation is gone
		return posted(0, agent.PullDropCannotPost)
	}
	if err := pr.Issue.LoadRepo(ctx); err != nil {
		return err
	}
	pr.Issue.PullRequest = pr
	c, err := pull_service.PostAgentReply(ctx, &pull_service.AgentReply{Doer: person, Issue: pr.Issue, First: first, Content: turn.ReplyText, Marker: &anorak_model.AgentMadeComment{
		IssueID: pr.IssueID, RepoID: repo.ID, Source: anorak_model.MadeCommentReviewer, TaskID: task.ID, TaskIndex: task.Index,
		TurnID: turn.TurnID, Engine: reviewerOf(turn).Engine, Kind: anorak_model.MadeCommentReply,
	}})
	if err != nil {
		return err
	}
	return posted(c.ID, "")
}

// pullReplyFirst is the first comment of the conversation a reply turn answers in, nil when it is gone.
func pullReplyFirst(ctx context.Context, pr *issues_model.PullRequest, turn *anorak_model.AgentTurn) (*issues_model.Comment, error) {
	conv, has, err := db.Get[anorak_model.PullConversation](ctx, builder.Eq{"pull_id": pr.ID, "turn_id": turn.TurnID})
	if err != nil || !has {
		return nil, err
	}
	first, err := issues_model.GetCommentByID(ctx, conv.FirstCommentID)
	if issues_model.IsErrCommentNotExist(err) {
		return nil, nil //nolint:nilnil // the conversation is gone
	}
	return first, err
}

func postedOf(turn *anorak_model.AgentTurn, reviewID int64) *agent.PullReviewPosted {
	return &agent.PullReviewPosted{Turn: turn.TurnID, Reviewer: reviewerOf(turn).ID, Head: turn.Review.HeadSHA, BaseSeq: turn.Review.Pull.BaseSeq, ReviewID: reviewID}
}

// pullPostRefusal is why an answer can't be posted now, empty when it can: the pull request closed or merged, reviews
// no longer run here as the person, the person can't comment on it, or its yes gone.
func pullPostRefusal(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, person *user_model.User) (string, error) {
	if err := pr.LoadIssue(ctx); err != nil {
		return "", err
	}
	switch {
	case pr.HasMerged:
		return agent.PullDropMerged, nil
	case pr.Issue.IsClosed:
		return agent.PullDropClosed, nil
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return "", err
	}
	if !s.PullReviews || !AgentsEligible(ctx, repo) || person == nil || s.ReviewRunAs != person.ID {
		return agent.PullDropNotEligible, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, person)
	if err != nil {
		return "", err
	}
	blocked := user_model.IsUserBlockedBy(ctx, person, pr.Issue.PosterID, repo.OwnerID) && !access_model.IsUserRepoAdmin(ctx, repo, person)
	if blocked || issue_service.IsLockedForDoer(pr.Issue, perm) {
		return agent.PullDropCannotPost, nil
	}
	if can, err := CanRunAgents(ctx, person, perm, repo); err != nil || !can {
		return agent.PullDropCannotPost, err
	}
	if trusted, err := pullFromWriter(ctx, repo, pr); err != nil || trusted {
		return "", err
	}
	if cleared, err := pullReviewCleared(ctx, row, pr); err != nil || cleared {
		return "", err
	}
	return agent.PullDropNotCleared, nil
}

// writePullAnswer journals what became of a turn's answer, once.
func writePullAnswer(ctx context.Context, repo *repo_model.Repository, index int64, turnID string, kind agent.Kind, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		turn, has, err := anorak_model.GetAgentTurn(ctx, turnID)
		if err != nil {
			return nil, err
		}
		if !has || turn.TaskID != task.ID || turn.PullPost != "" {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}}}, nil
	})
	return err
}

// postPullReview posts the answer as the person's review: an approval only when it completes its round at the head
// now, a plain review otherwise, its code comments outdated when the head moved since.
func postPullReview(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, person *user_model.User) (*agent.PullReviewPosted, error) {
	answer, change := turn.Answer, turn.Review
	if err := pr.Issue.LoadRepo(ctx); err != nil {
		return nil, err
	}
	if err := pr.Issue.Repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	pr.Issue.PullRequest = pr
	head, err := revParseCommit(ctx, repo, pr.GetGitHeadRefName())
	if err != nil {
		return nil, err
	}
	current := head == change.HeadSHA && change.Pull.BaseSeq == row.Base.Seq
	approve := false
	if current && answer.Verdict == agent.VerdictSignOff {
		if approve, err = pullApproves(ctx, repo, pr, task, turn, person); err != nil {
			return nil, err
		}
	}
	placed, err := pullHunks(ctx, repo, change.BaseSHA, change.HeadSHA, answer.Findings)
	if err != nil {
		return nil, err
	}
	still, err := (&taskAnswers{task: task, byTurn: map[string]*agent.ReviewCompleted{}}).refs(ctx, answer.StillOpen)
	if err != nil {
		return nil, err
	}
	commits, err := countCommits(ctx, repo, change.BaseSHA, change.HeadSHA)
	if err != nil {
		return nil, err
	}
	copied := reviewerOf(turn)
	marker := func(kind string) *anorak_model.AgentMadeComment {
		return &anorak_model.AgentMadeComment{
			IssueID: pr.IssueID, RepoID: repo.ID, Source: anorak_model.MadeCommentReviewer, TaskID: task.ID, TaskIndex: task.Index,
			TurnID: turn.TurnID, Engine: copied.Engine, Kind: kind,
		}
	}
	r := &pull_service.AgentReview{Doer: person, Issue: pr.Issue, Type: issues_model.ReviewTypeComment, BaseSHA: change.BaseSHA, HeadSHA: change.HeadSHA, Marker: marker(anorak_model.MadeCommentReview)}
	if approve {
		r.Type = issues_model.ReviewTypeApprove
	}
	r.Marker.Verdict, r.Marker.BaseSHA, r.Marker.HeadSHA, r.Marker.Commits, r.Marker.Full = string(answer.Verdict), change.BaseSHA, change.HeadSHA, commits, change.Pull.Full
	unplaced, err := placeFindings(ctx, repo, pr, change.HeadSHA, answer.Findings, placed, r, marker)
	if err != nil {
		return nil, err
	}
	r.Content = pullReviewText(answer.Summary, unplaced, still)
	d := postedOf(turn, 0)
	if answer.Verdict == agent.VerdictChangesNeeded {
		if d.Dismissed, err = withdrawPullApprovals(ctx, repo, pr, person, "The reviewer found changes needed at "+shortSHA(change.HeadSHA), ""); err != nil {
			return nil, err
		}
		r.Marker.Dismissed = d.Dismissed
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	review, comments, err := pull_service.PostAgentReview(ctx, gitRepo, r)
	if err != nil {
		return nil, err
	}
	d.ReviewID, d.Approved = review.ID, approve
	for _, c := range comments {
		d.Comments = append(d.Comments, c.ID)
	}
	if !approve {
		return d, nil
	}
	if afterPullReviewCommit != nil {
		afterPullReviewCommit(ctx)
	}
	// the lock doesn't hold a push back: an approval of a head that moved meanwhile is withdrawn at once
	if now, err := revParseCommit(ctx, repo, pr.GetGitHeadRefName()); err != nil {
		return nil, err
	} else if now != change.HeadSHA {
		if _, err := pull_service.DismissReview(ctx, review.ID, repo.ID, "New commits arrived while this approval was posted", person, true, false); err != nil && !pull_service.IsErrDismissRequestOnClosedPR(err) {
			return nil, err
		}
		d.Dismissed = append(d.Dismissed, review.ID)
	}
	return d, nil
}

// placeFindings counts the findings' severities on the review's marker and makes the placed ones its code comments,
// with their suggested changes at headSHA; it answers the findings without a place.
func placeFindings(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, headSHA string, findings []agent.ReviewFinding, placed []bool, r *pull_service.AgentReview, marker func(kind string) *anorak_model.AgentMadeComment) ([]agent.ReviewFinding, error) {
	var unplaced []agent.ReviewFinding
	for i := range findings {
		f := findings[i]
		switch f.Severity {
		case "high":
			r.Marker.High++
		case "medium":
			r.Marker.Medium++
		default:
			r.Marker.Low++
		}
		if !placed[i] {
			unplaced = append(unplaced, f)
			continue
		}
		c := pull_service.AgentCodeComment{TreePath: f.File, Line: int64(f.LastLine()), Content: f.Text, Marker: marker(anorak_model.MadeCommentCode)}
		c.Marker.Severity = f.Severity
		if f.Suggestion != nil {
			var err error
			if c.Suggestion, err = pullSuggestion(ctx, repo, pr, headSHA, &f); err != nil {
				return nil, err
			}
		}
		r.Comments = append(r.Comments, c)
	}
	return unplaced, nil
}

// pullApproves is whether a Looks good at the head now is posted as an approval (docs/anorak/agents.md, "Approvals by
// the reviewer"): the option is on, the pull request is neither the person's own nor from a fork or an author who can't
// write code here, and this posting completes the task's latest round, every reviewer of which said Looks good at this
// head and got posted.
func pullApproves(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, person *user_model.User) (bool, error) {
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil || !s.ReviewApproves || pr.Issue.IsPoster(person.ID) {
		return false, err
	}
	if trusted, err := pullFromWriter(ctx, repo, pr); err != nil || !trusted {
		return false, err
	}
	r := task.PullRound
	if r == nil || turn.Seq <= r.Seq {
		return false, nil
	}
	if state, _ := pullRoundEnd(task); state != anorak_model.PullReviewIdle {
		return false, nil
	}
	turns, err := pullRoundTurns(ctx, task)
	return pullRoundLooksGood(turns, turn.Review.HeadSHA, turn.TurnID), err
}

// pullRoundTurns are the review turns of the task's latest round, its replies left out, oldest first.
func pullRoundTurns(ctx context.Context, task *anorak_model.AgentTask) ([]*anorak_model.AgentTurn, error) {
	if task.PullRound == nil {
		return nil, nil
	}
	turns, err := anorak_model.PullRoundTurns(ctx, task.ID, task.PullRound.Seq)
	return slices.DeleteFunc(turns, func(t *anorak_model.AgentTurn) bool {
		return t.Review == nil || t.Review.Pull == nil || t.Review.Pull.Reply != nil
	}), err
}

// pullRoundLooksGood is the rule an approval and the anorak-review check share: every review turn of the round
// answered Looks good at the head and is posted, posting being the one posted now.
func pullRoundLooksGood(turns []*anorak_model.AgentTurn, head, posting string) bool {
	for _, t := range turns {
		if t.Answer == nil || t.Answer.Verdict != agent.VerdictSignOff || t.Review.HeadSHA != head ||
			t.TurnID != posting && t.PullPost != anorak_model.PullPosted {
			return false
		}
	}
	return len(turns) > 0
}

// withdrawPullApprovals dismisses, as the person, every standing approval on the pull request that a reviewer agent
// posted, whichever task made it, but for those on the commit keep, when given; a person's own approval stays. It
// answers the reviews it dismissed.
func withdrawPullApprovals(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, person *user_model.User, message, keep string) ([]int64, error) {
	ids, err := anorak_model.ReviewerApprovals(ctx, pr.IssueID, keep)
	if err != nil {
		return nil, err
	}
	var dismissed []int64
	for _, id := range ids {
		if _, err := pull_service.DismissReview(ctx, id, repo.ID, message, person, true, false); pull_service.IsErrDismissRequestOnClosedPR(err) {
			return dismissed, nil
		} else if err != nil {
			return dismissed, err
		}
		dismissed = append(dismissed, id)
	}
	return dismissed, nil
}

// pullHunks says which findings get a code comment: their lines on the new side of one hunk of the reviewed range, as
// the Files tab shows it.
func pullHunks(ctx context.Context, repo *repo_model.Repository, baseSHA, headSHA string, findings []agent.ReviewFinding) ([]bool, error) {
	placed := make([]bool, len(findings))
	var files []string
	for _, f := range findings {
		if f.File != "" && f.Line > 0 {
			files = append(files, f.File)
		}
	}
	if len(files) == 0 {
		return placed, nil
	}
	out, _, err := gitcmd.NewCommand("diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color").AddConfig("core.quotePath", "false").
		AddDynamicArguments(baseSHA, headSHA).AddDashesAndList(files...).WithEnv(append(os.Environ(), "GIT_LITERAL_PATHSPECS=1")).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, fmt.Errorf("diff of %s..%s: %w", baseSHA, headSHA, err)
	}
	hunks := map[string][][2]int{}
	path := ""
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path = ""
		case strings.HasPrefix(line, "+++ b/"):
			path = strings.TrimPrefix(line, "+++ b/")
		case strings.HasPrefix(line, "@@ ") && path != "":
			_, _, start, n := git.ParseDiffHunkString(line)
			if f := strings.Fields(line); len(f) > 2 && !strings.Contains(f[2], ",") {
				n = 1 // git leaves out a count of one
			}
			hunks[path] = append(hunks[path], [2]int{start, start + n - 1})
		}
	}
	for i, f := range findings {
		for _, h := range hunks[f.File] {
			if f.Line > 0 && f.Line >= h[0] && f.LastLine() <= h[1] {
				placed[i] = true
				break
			}
		}
	}
	return placed, nil
}

// maxSuggestionFile is the largest file a suggested change's lines are read from.
const maxSuggestionFile = 4 * 1024 * 1024

// pullSuggestion is a finding's suggested change, with the lines it replaces and three lines of context on each side at
// the reviewed head.
func pullSuggestion(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, headSHA string, f *agent.ReviewFinding) (*anorak_model.PullSuggestion, error) {
	blob, ok, err := suggestionBlob(ctx, repo, headSHA, f.File)
	if err != nil || !ok {
		return nil, err // a file this big gets the comment without the change's row
	}
	lines := suggestionLines(blob)
	newLines := []string{}
	if *f.Suggestion != "" {
		newLines = strings.Split(strings.TrimSuffix(*f.Suggestion, "\n"), "\n")
	}
	s := &anorak_model.PullSuggestion{
		RepoID: repo.ID, PullID: pr.ID, Path: f.File, Line: f.Line, EndLine: f.LastLine(), CommitSHA: headSHA, NewLines: newLines,
	}
	s.OldLines, s.BeforeLines, s.AfterLines = suggestionContext(lines, s.Line, s.EndLine)
	return s, nil
}

// suggestionBlob is the file at sha:path, false when it is bigger than maxSuggestionFile.
func suggestionBlob(ctx context.Context, repo *repo_model.Repository, sha, path string) (string, bool, error) {
	object := sha + ":" + path
	size, _, err := gitcmd.NewCommand("cat-file", "-s").AddDynamicArguments(object).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return "", false, err
	}
	if n, err := strconv.Atoi(strings.TrimSpace(size)); err != nil {
		return "", false, err
	} else if n > maxSuggestionFile {
		return "", false, nil
	}
	blob, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(object).WithRepo(repo).RunStdString(ctx)
	return blob, err == nil, err
}

// suggestionLines are the file's lines as a suggested change counts them: split at LF, so a CRLF file's keep their CR.
func suggestionLines(blob string) []string {
	return strings.Split(strings.TrimSuffix(blob, "\n"), "\n")
}

// suggestionContext are the lines line..end and the three on each side of them, those the file has.
func suggestionContext(lines []string, line, end int) (old, before, after []string) {
	at := func(from, to int) []string {
		from, to = max(from, 1), min(to, len(lines))
		if from > to {
			return []string{}
		}
		return lines[from-1 : to]
	}
	return at(line, end), at(line-3, line-1), at(end+1, end+3)
}

// countCommits counts the commits of base..head.
func countCommits(ctx context.Context, repo *repo_model.Repository, baseSHA, headSHA string) (int, error) {
	out, _, err := gitcmd.NewCommand("rev-list", "--count").AddDynamicArguments(baseSHA + ".." + headSHA).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// pullReviewText is the review's timeline comment: the summary, then the findings without a place on the reviewed diff
// and those still open from earlier answers.
func pullReviewText(summary string, unplaced []agent.ReviewFinding, still []agent.OpenFinding) string {
	var b strings.Builder
	b.WriteString(summary)
	item := func(severity, file string, line int, text string) {
		b.WriteString("\n- **" + strings.ToUpper(severity[:1]) + severity[1:] + "**")
		if file != "" {
			b.WriteString(" `" + file)
			if line > 0 {
				b.WriteString(":" + strconv.Itoa(line))
			}
			b.WriteString("`")
		}
		b.WriteString(": " + text)
	}
	if len(unplaced) > 0 {
		b.WriteString("\n\nAlso:")
		for _, f := range unplaced {
			item(f.Severity, f.File, f.Line, f.Text)
		}
	}
	if len(still) > 0 {
		b.WriteString("\n\nStill open:")
		for _, f := range still {
			item(f.Severity, f.File, f.Line, f.Text)
		}
	}
	return b.String()
}
