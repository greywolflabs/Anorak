// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	issue_service "gitea.dev/services/issue"
)

// The task's pull request lines (docs/anorak/agents.md, "Linked issues", "Pull request lines").
const (
	pullBlockStart = "<!-- anorak:issues -->"
	pullBlockEnd   = "<!-- /anorak:issues -->"
)

// Why a link's line is missing or can't close, as the task page's card says.
const (
	PullNotePrivate       = "private"
	PullNoteCantClose     = "cant_close"
	PullNoteCantReference = "cant_reference"
)

var closeKeywordPattern = regexp.MustCompile(`^\pL+$`) // the words modules/references accepts

// closeWord is the keyword a Closes line starts with: the first close keyword Gitea's parser accepts, capitalized, as its
// merge message takes the first; empty when there is none, so every line is Refs.
func closeWord(keywords []string) string {
	for _, w := range keywords {
		if w = strings.ToLower(strings.TrimSpace(w)); closeKeywordPattern.MatchString(w) {
			r, n := utf8.DecodeRuneInString(w)
			return string(unicode.ToUpper(r)) + w[n:]
		}
	}
	return ""
}

// pullIssueRef names an issue as a pull request in prRepoID references it.
func pullIssueRef(prRepoID int64, issue *issues_model.Issue) string {
	if issue.RepoID == prRepoID {
		return fmt.Sprintf("#%d", issue.Index)
	}
	return fmt.Sprintf("%s#%d", issue.Repo.FullName(), issue.Index)
}

// pullLines decides the lines of a task's links in a pull request of prRepo that the driver edits, reading each repo's
// permissions once. Gitea records a reference in the body only as verifyReferencedIssue allows it.
type pullLines struct {
	driver   *user_model.User // nil when the driver is gone, who references nothing
	prRepo   *repo_model.Repository
	refsOnly bool
	word     string
	anon     map[int64]bool
	perms    map[int64]access_model.Permission
}

func newPullLines(driver *user_model.User, prRepo *repo_model.Repository, refsOnly bool) *pullLines {
	return &pullLines{
		driver: driver, prRepo: prRepo, refsOnly: refsOnly, word: closeWord(setting.Repository.PullRequest.CloseKeywords),
		anon: map[int64]bool{}, perms: map[int64]access_model.Permission{},
	}
}

// line is the issue's line, or none with the reason, and the reason a Closes became Refs. The issue's Repo is loaded.
func (p *pullLines) line(ctx context.Context, issue *issues_model.Issue, closes bool) (line, note string, err error) {
	ref := pullIssueRef(p.prRepo.ID, issue)
	other := issue.RepoID != p.prRepo.ID
	if other {
		anon, ok := p.anon[issue.RepoID]
		if !ok {
			perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, nil)
			if err != nil {
				return "", "", err
			}
			anon = perm.CanRead(unit_model.TypeIssues)
			p.anon[issue.RepoID] = anon
		}
		if !anon {
			return "", PullNotePrivate, nil
		}
	}
	closes = closes && !p.refsOnly && p.word != ""
	if !other && !closes {
		return "Refs " + ref, "", nil
	}
	if p.driver == nil {
		return "", PullNoteCantReference, nil
	}
	perm, ok := p.perms[issue.RepoID]
	if !ok {
		if perm, err = access_model.GetDoerRepoPermission(ctx, issue.Repo, p.driver); err != nil {
			return "", "", err
		}
		p.perms[issue.RepoID] = perm
	}
	if !perm.CanReadIssuesOrPulls(false) || user_model.IsUserBlockedBy(ctx, p.driver, issue.PosterID, issue.Repo.OwnerID) {
		return "", PullNoteCantReference, nil
	}
	if !closes {
		return "Refs " + ref, "", nil
	}
	if other && p.driver.ID != issue.PosterID && !perm.CanWriteIssuesOrPulls(false) {
		return "Refs " + ref, PullNoteCantClose, nil
	}
	return p.word + " " + ref, "", nil
}

// TaskPullBlock is the block of the task's links in a pull request of prRepo, as the server writes it, empty without
// a line; refsOnly for a CI repo's.
func TaskPullBlock(ctx context.Context, task *anorak_model.AgentTask, prRepo *repo_model.Repository, refsOnly bool) (string, error) {
	driver, err := taskDriver(ctx, task)
	if err != nil {
		return "", err
	}
	return taskPullBlock(ctx, task, driver, prRepo, refsOnly)
}

func taskPullBlock(ctx context.Context, task *anorak_model.AgentTask, driver *user_model.User, prRepo *repo_model.Repository, refsOnly bool) (string, error) {
	links, err := taskIssueLinks(ctx, task)
	if err != nil {
		return "", err
	}
	p := newPullLines(driver, prRepo, refsOnly)
	var lines []string
	for _, l := range links {
		line, _, err := p.line(ctx, l.Issue, l.Closes)
		if err != nil {
			return "", err
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	return pullBlock(lines), nil
}

// taskDriver is the task's driver, nil when the account is gone.
func taskDriver(ctx context.Context, task *anorak_model.AgentTask) (*user_model.User, error) {
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if user_model.IsErrUserNotExist(err) {
		err = nil // driver is nil
	}
	return driver, err
}

// PullNotes are, by issue ID, why each of the links' lines in the task's pull request is missing or can't close, for
// the task page's card; none in a repo whose pull requests open upstream.
func PullNotes(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, links []TaskIssueLink) (map[int64]string, error) {
	notes := map[int64]string{}
	if _, _, ok := upstreamOf(repo); ok {
		return notes, nil
	}
	driver, err := taskDriver(ctx, task)
	if err != nil {
		return nil, err
	}
	p := newPullLines(driver, repo, false)
	for _, l := range links {
		_, note, err := p.line(ctx, l.Issue, l.Closes)
		if err != nil {
			return nil, err
		}
		if note != "" {
			notes[l.Issue.ID] = note
		}
	}
	return notes, nil
}

// needsPullLines reports whether the task's pull requests' lines wait for a write.
func needsPullLines(task *anorak_model.AgentTask) bool {
	return task.PullLinesSeq > task.PullLinesDone || task.PullLinesFailed
}

// syncTaskPullLines writes the task's lines into its open pull requests, its own and those in CI repos, and records
// whether that worked. It runs after the write that changed the links or the driver, outside the repo's agent lock since
// an edit's notifications run triggers, which write tasks, and on each reconciliation pass while the lines are due. A
// change during a write leaves them due, and the next pass of the loop writes them again.
func syncTaskPullLines(ctx context.Context, repo *repo_model.Repository, index int64) error {
	return globallock.LockAndDo(ctx, fmt.Sprintf("anorak_task_pull_lines_%d_%d", repo.ID, index), func(ctx context.Context) error {
		for range 3 {
			task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
			if err != nil || !has || !needsPullLines(task) {
				return err
			}
			writeErr := writeTaskPullLines(ctx, repo, task)
			if writeErr != nil {
				log.Info("%s the issue lines of task %d in %s are out of date: %v", logPrefix, index, repo.FullName(), writeErr)
				if _, err := db.GetEngine(ctx).ID(task.ID).Cols("pull_lines_failed").NoAutoTime().Update(&anorak_model.AgentTask{PullLinesFailed: true}); err != nil {
					return err
				}
				if !task.PullLinesFailed {
					publishStateHint(repo.ID, index)
				}
				return nil
			}
			// as written for the seq read, unless the lines were marked due since
			n, err := db.GetEngine(ctx).ID(task.ID).Where("pull_lines_done = ?", task.PullLinesDone).Cols("pull_lines_done", "pull_lines_failed").NoAutoTime().
				Update(&anorak_model.AgentTask{PullLinesDone: task.PullLinesSeq, PullLinesFailed: false})
			if err != nil {
				return err
			}
			if n == 1 && task.PullLinesFailed {
				publishStateHint(repo.ID, index)
			}
		}
		return nil
	})
}

// writeTaskPullLines writes the task's lines into each of its open pull requests, as its driver.
func writeTaskPullLines(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if _, _, ok := upstreamOf(repo); ok {
		return nil // its pull requests open upstream
	}
	driver, err := taskDriver(ctx, task)
	if err != nil {
		return err
	}
	var errs []error
	if task.PRIndex != 0 {
		pr, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, task.PRIndex)
		if err == nil {
			err = writePullLines(ctx, task, driver, pr, false)
		}
		errs = append(errs, err)
	}
	branches, err := anorak_model.ListAgentCIBranches(ctx, task.ID)
	if err != nil {
		return err
	}
	for _, b := range branches {
		if b.PullID == 0 {
			continue
		}
		pr, err := issues_model.GetPullRequestByID(ctx, b.PullID)
		if err == nil {
			err = writePullLines(ctx, task, driver, pr, true)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// writePullLines rewrites the block in an open pull request's body as the driver, who must be able to edit it, re-reading
// the body before each try so a person's text outside the markers is kept. A merged one keeps its lines.
func writePullLines(ctx context.Context, task *anorak_model.AgentTask, driver *user_model.User, pr *issues_model.PullRequest, refsOnly bool) error {
	if pr.HasMerged {
		return nil
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	switch {
	case pr.Issue.IsClosed:
		return fmt.Errorf("pull request %s#%d is closed", pr.BaseRepo.FullName(), pr.Index)
	case driver == nil:
		return errors.New("the driver's account is gone")
	case pr.BaseRepo.IsArchived:
		return fmt.Errorf("%s is archived", pr.BaseRepo.FullName())
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, pr.BaseRepo, driver)
	if err != nil {
		return err
	}
	if pr.Issue.PosterID != driver.ID && !perm.CanWriteIssuesOrPulls(true) {
		return fmt.Errorf("%s can't edit pull request %s#%d", driver.Name, pr.BaseRepo.FullName(), pr.Index)
	}
	block, err := taskPullBlock(ctx, task, driver, pr.BaseRepo, refsOnly)
	if err != nil {
		return err
	}
	for range 3 {
		issue, err := issues_model.GetIssueByID(ctx, pr.IssueID)
		if err != nil {
			return err
		}
		body, changed := rewritePullBlock(issue.Content, block)
		if !changed {
			return nil
		}
		if err := issue_service.ChangeContent(ctx, issue, driver, body, issue.ContentVersion); !errors.Is(err, issues_model.ErrIssueAlreadyChanged) {
			return err
		}
	}
	return issues_model.ErrIssueAlreadyChanged
}

// bodyBlock is a block of the server's in an issue's or pull request's body, between a start and an end marker on lines
// of their own: the pull request lines, an epic's checklist.
type bodyBlock struct{ start, end string }

var pullMarkers = bodyBlock{pullBlockStart, pullBlockEnd}

// pullBlock is the marked block holding lines, empty without any.
func pullBlock(lines []string) string { return pullMarkers.block(lines) }

// rewritePullBlock puts block into a pull request's body, see bodyBlock.rewrite.
func rewritePullBlock(body, block string) (string, bool) { return pullMarkers.rewrite(body, block) }

// block is the marked block holding lines, empty without any.
func (m bodyBlock) block(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return m.start + "\n" + strings.Join(lines, "\n") + "\n" + m.end
}

// rewrite puts block into body: between the body's markers when it has both, the start first, else after a blank line
// at its end, the rest of the body as it was. It reports whether the body changed.
func (m bodyBlock) rewrite(body, block string) (string, bool) {
	inner := ""
	if block != "" {
		inner = strings.TrimSuffix(strings.TrimPrefix(block, m.start+"\n"), m.end)
	}
	if start, end, ok := m.span(body); ok {
		if body[start:end] == inner {
			return body, false
		}
		return body[:start] + inner + body[end:], true
	}
	if block == "" {
		return body, false
	}
	switch {
	case body == "" || strings.HasSuffix(body, "\n\n"):
		return body + block, true
	case strings.HasSuffix(body, "\n"):
		return body + "\n" + block, true
	}
	return body + "\n\n" + block, true
}

// remove takes the block, its markers and the blank line before it out of body, and reports whether the body changed.
func (m bodyBlock) remove(body string) (string, bool) {
	start, end, ok := m.span(body)
	if !ok {
		return body, false
	}
	from := strings.LastIndex(body[:start-1], "\n") + 1 // the start marker's line
	to := min(end+len(m.end), len(body))
	if to < len(body) && body[to] == '\r' {
		to++
	}
	if to < len(body) && body[to] == '\n' {
		to++
	}
	head := strings.TrimRight(body[:from], "\r\n")
	tail := body[to:]
	if head != "" && tail != "" {
		head += "\n\n"
	}
	return head + tail, true
}

// span is where the text between the body's markers lies: after the start marker's line, up to the end marker's. The
// markers stand on lines of their own; the end is the first with a start before it, and the start the nearest one
// before it. ok is false without such a pair.
func (m bodyBlock) span(body string) (start, end int, ok bool) {
	start = -1
	for i := 0; i < len(body); {
		next := strings.IndexByte(body[i:], '\n')
		lineEnd := len(body)
		if next >= 0 {
			lineEnd = i + next
		}
		switch strings.TrimSuffix(body[i:lineEnd], "\r") {
		case m.start:
			if next >= 0 {
				start = lineEnd + 1
			}
		case m.end:
			if start >= 0 {
				return start, i, true
			}
		}
		if next < 0 {
			break
		}
		i = lineEnd + 1
	}
	return 0, 0, false
}
