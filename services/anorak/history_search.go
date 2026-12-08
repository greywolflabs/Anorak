// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// Past work in the Drive's search index (issue 487, docs/anorak/design.md
// "Docs and artifacts"): people's tasks' conversations and the repos' issues and pull requests. A task's text is read
// from its journal as every reader of the task sees it, never from anorak_agent_private_event, a little more after
// each change; an issue's is read again whole after a change. The text is kept in anorak_history_part and the item
// published from it, under the item's lock. Changes push the item; a pass at start and every 10 minutes catches up
// whatever a lost push, a crash or a new index left behind.

const (
	historyPartMax  = 16 * 1024 // bytes of text a part holds
	historyBatch    = 200
	historySince    = "anorak_history_since"    // when the pass last looked for changed issues and posts
	historyBackfill = "anorak_history_backfill" // the last issue the pass gave a row
	historyTextAt   = "anorak_history_text_version"
	historyText     = "2" // the way texts are read: 2, a task's parts keep their event's seq
)

var (
	historyQueue *queue.WorkerPoolQueue[string]

	errHistoryGone = errors.New("the item is gone") // a task deleted or a node's, an issue deleted: its row went too
)

// historyIssueComments are the comment types an issue's text holds: its posts. Pending reviews' line comments are
// left out where they are read.
var historyIssueComments = []issues_model.CommentType{issues_model.CommentTypeComment, issues_model.CommentTypeCode, issues_model.CommentTypeReview}

// historyPushKinds are the task events after which its worker runs.
var historyPushKinds = map[agent.Kind]bool{
	agent.KindTurnCompleted: true, agent.KindTurnFailed: true, agent.KindLeaseLost: true, agent.KindTaskStopped: true,
	agent.KindTaskRenamed: true, agent.KindTaskClosed: true, agent.KindTaskReopened: true, agent.KindPlanRevised: true,
}

func historyKey(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

// initHistorySearch makes the worker's queue and registers the pass; historyIndexOpen starts them once the index is.
func initHistorySearch(ctx context.Context) error {
	historyQueue = queue.CreateUniqueQueue(ctx, "anorak_history_search", func(keys ...string) []string {
		for _, key := range keys {
			kind, n, _ := strings.Cut(key, ":")
			id, err := strconv.ParseInt(n, 10, 64)
			if err != nil {
				continue
			}
			if err := catchUpHistory(ctx, kind, id); err != nil {
				log.Error("%s history search: index %s: %v", logPrefix, key, err) // the pass retries it
			}
		}
		return nil
	})
	if historyQueue == nil {
		return errors.New("unable to create the anorak_history_search queue")
	}
	return cron.RegisterTask("anorak_history_search", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return HistorySearchPass(ctx) })
}

// pushHistory asks the worker to read an item again. Only a hint: the pass catches a lost push.
func pushHistory(kind string, id int64) {
	if historyQueue == nil {
		return
	}
	if err := historyQueue.Push(historyKey(kind, id)); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Warn("%s history search: push %s: %v", logPrefix, historyKey(kind, id), err)
	}
}

// pushHistoryTaskEvents pushes a task whose newly published events end a turn or change what its entry holds.
func pushHistoryTaskEvents(task *anorak_model.AgentTask, events []agent.Envelope) {
	if task.NodeRunID != 0 {
		return
	}
	for i := range events {
		if historyPushKinds[events[i].Kind] {
			pushHistory(anorak_model.HistoryTask, task.ID)
			return
		}
	}
}

// bumpHistoryIssue records, after a change to an issue or its posts, that it needs reading again, and pushes it.
func bumpHistoryIssue(ctx context.Context, issue *issues_model.Issue) {
	if err := anorak_model.BumpHistorySearch(ctx, anorak_model.HistoryIssue, issue.RepoID, issue.IsPull, issue.ID); err != nil {
		log.Error("%s history search: bump issue %d: %v", logPrefix, issue.ID, err) // the pass finds it by its update time
		return
	}
	pushHistory(anorak_model.HistoryIssue, issue.ID)
}

func bumpHistoryIssueID(ctx context.Context, issueID int64) {
	issue, err := issues_model.GetIssueByID(ctx, issueID)
	if err != nil {
		if !issues_model.IsErrIssueNotExist(err) {
			log.Error("%s history search: issue %d: %v", logPrefix, issueID, err)
		}
		return
	}
	bumpHistoryIssue(ctx, issue)
}

// historyIndexOpen starts the worker and pushes what lags, once the index is open.
func historyIndexOpen(ctx context.Context) {
	if historyQueue == nil {
		return
	}
	if err := resetHistoryTextIfOld(ctx); err != nil {
		log.Error("%s history search: read every text again: %v", logPrefix, err)
	}
	go graceful.GetManager().RunWithCancel(historyQueue)
	if err := pushHistoryBehind(ctx); err != nil {
		log.Error("%s history search: list what lags behind: %v", logPrefix, err)
	}
}

// resetHistoryTextIfOld drops the texts read by an older way of reading them, once, so the worker reads them again.
func resetHistoryTextIfOld(ctx context.Context) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		at, err := system_model.GetAppStateContent(ctx, historyTextAt)
		if err != nil || at == historyText {
			return err
		}
		if err := anorak_model.ResetHistoryText(ctx); err != nil {
			return err
		}
		return system_model.SaveAppStateContent(ctx, historyTextAt, historyText)
	})
}

// HistorySearchPass gives issues from before search their rows, marks for reading again the issues changed or with
// posts changed since the last pass (a lost notification) and the ones read longest ago, then pushes every item that
// lags or whose item is gone. Every query but the rows' is bounded by an index, so a pass costs little on a large
// instance.
func HistorySearchPass(ctx context.Context) error {
	if docsIndex.Load() == nil {
		return nil
	}
	if err := historyBackfillIssues(ctx); err != nil {
		return err
	}
	since, err := system_model.GetAppStateContent(ctx, historySince)
	if err != nil {
		return err
	}
	start := timeutil.TimeStampNow() - 60 // a change saved as the pass starts is read by the next one too
	if n, err := strconv.ParseInt(since, 10, 64); err == nil && n > 0 {
		var changed, commented []int64
		if err := db.GetEngine(ctx).Table("issue").Where(builder.Gt{"updated_unix": n}).Cols("id").Find(&changed); err != nil {
			return err
		}
		if err := db.GetEngine(ctx).Table("comment").Where(builder.Gt{"updated_unix": n}.And(builder.In("type", historyIssueComments))).
			Select("DISTINCT issue_id").Find(&commented); err != nil {
			return err
		}
		for _, id := range append(changed, commented...) {
			bumpHistoryIssueID(ctx, id)
		}
	}
	least, err := anorak_model.ListHistoryLeastRead(ctx, historyBatch)
	if err != nil {
		return err
	}
	for _, s := range least {
		if err := anorak_model.BumpHistorySearch(ctx, s.Kind, s.RepoID, s.Pull, s.ItemID); err != nil {
			return err
		}
	}
	if err := system_model.SaveAppStateContent(ctx, historySince, strconv.FormatInt(int64(start), 10)); err != nil {
		return err
	}
	return pushHistoryBehind(ctx)
}

// historyBackfillIssues gives the issues after the last one it got to rows, and pushes them; a new issue gets its row
// from the notifier, or from the pass's look at changed issues when a notification was lost.
func historyBackfillIssues(ctx context.Context) error {
	last, err := system_model.GetAppStateContent(ctx, historyBackfill)
	if err != nil {
		return err
	}
	after, _ := strconv.ParseInt(last, 10, 64)
	for {
		issues, err := anorak_model.ListIssuesAfter(ctx, after, historyBatch)
		if err != nil || len(issues) == 0 {
			return err
		}
		ids := make([]int64, len(issues))
		for i, issue := range issues {
			ids[i] = issue.ID
		}
		rows, err := anorak_model.GetHistorySearches(ctx, anorak_model.HistoryIssue, ids)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if rows[issue.ID] == nil {
				if err := anorak_model.BumpHistorySearch(ctx, anorak_model.HistoryIssue, issue.RepoID, issue.IsPull, issue.ID); err != nil {
					return err
				}
				pushHistory(anorak_model.HistoryIssue, issue.ID)
			}
		}
		after = ids[len(ids)-1]
		if err := system_model.SaveAppStateContent(ctx, historyBackfill, strconv.FormatInt(after, 10)); err != nil {
			return err
		}
	}
}

func pushHistoryBehind(ctx context.Context) error {
	for after := int64(0); ; {
		tasks, err := anorak_model.ListTasksBehindHistory(ctx, after, historyBatch)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			pushHistory(anorak_model.HistoryTask, t.ID)
			after = t.ID
		}
		if len(tasks) < historyBatch {
			break
		}
	}
	for after := int64(0); ; {
		ids, err := anorak_model.ListHistoryRowsBehind(ctx, anorak_model.HistoryIssue, after, historyBatch)
		if err != nil {
			return err
		}
		for _, id := range ids {
			pushHistory(anorak_model.HistoryIssue, id)
			after = id
		}
		if len(ids) < historyBatch {
			break
		}
	}
	for _, kind := range []string{anorak_model.HistoryTask, anorak_model.HistoryIssue} {
		for after := int64(0); ; {
			ids, err := anorak_model.ListHistoryOrphans(ctx, kind, after, historyBatch)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := dropHistoryRow(ctx, id); err != nil {
					return err
				}
				after = id
			}
			if len(ids) < historyBatch {
				break
			}
		}
	}
	return nil
}

// dropHistoryRow takes a gone item's entry out of the index, then its row, under the item's lock.
func dropHistoryRow(ctx context.Context, id int64) error {
	s, has, err := db.GetByID[anorak_model.HistorySearch](ctx, id)
	if err != nil || !has {
		return err
	}
	return globallock.LockAndDo(ctx, historyLockKey(s.Kind, s.ItemID), func(ctx context.Context) error {
		now, has, err := db.GetByID[anorak_model.HistorySearch](ctx, id)
		if err != nil || !has {
			return err
		}
		return dropHistory(ctx, now)
	})
}

// historyGone drops a gone item's row and entry, if it has them, and says it is gone.
func historyGone(ctx context.Context, s *anorak_model.HistorySearch) error {
	if s != nil {
		if err := dropHistory(ctx, s); err != nil {
			return err
		}
	}
	return errHistoryGone
}

func dropHistory(ctx context.Context, s *anorak_model.HistorySearch) error {
	idx := docsIndex.Load()
	if idx == nil {
		return ErrDocsSearchNotReady
	}
	if err := (*idx).Delete(ctx, historyScope(s), historySource(s), strconv.FormatInt(s.ItemID, 10)); err != nil {
		return err
	}
	return anorak_model.DropHistorySearch(ctx, s.ID)
}

func historyLockKey(kind string, id int64) string { return "anorak_history_" + historyKey(kind, id) }

func historyScope(s *anorak_model.HistorySearch) docs_indexer.Scope {
	return docs_indexer.Scope{Kind: docs_indexer.ScopeRepo, ID: s.RepoID}
}

// historySource is an item's index source: who may read it.
func historySource(s *anorak_model.HistorySearch) string {
	switch {
	case s.Kind == anorak_model.HistoryTask:
		return docs_indexer.SourceTask
	case s.Pull:
		return docs_indexer.SourcePull
	}
	return docs_indexer.SourceIssue
}

// catchUpHistory reads what an item's text lacks and publishes it when the index is open, under the item's lock; an
// item that is gone loses its row and entry.
func catchUpHistory(ctx context.Context, kind string, id int64) error {
	var s *anorak_model.HistorySearch
	err := globallock.LockAndDo(ctx, historyLockKey(kind, id), func(ctx context.Context) error {
		var err error
		switch kind {
		case anorak_model.HistoryTask:
			s, err = readHistoryTask(ctx, id)
		case anorak_model.HistoryIssue:
			s, err = readHistoryIssue(ctx, id)
		default:
			return fmt.Errorf("unknown history kind %q", kind)
		}
		if err != nil || s.DoneGen == s.Gen || docsIndex.Load() == nil {
			return err
		}
		return publishHistory(ctx, s)
	})
	if errors.Is(err, errHistoryGone) {
		return nil
	} else if err != nil {
		return err
	}
	// a change that came in while it was read goes round again
	if now, err := anorak_model.GetHistorySearch(ctx, kind, id); err == nil && now != nil && now.Want != now.WantDone {
		pushHistory(kind, id)
	}
	return nil
}

// historyRow is an item's row, made when it has none.
func historyRow(ctx context.Context, kind string, id, repoID int64, pull bool) (*anorak_model.HistorySearch, error) {
	s, err := anorak_model.GetHistorySearch(ctx, kind, id)
	if err != nil || s != nil {
		return s, err
	}
	if err := anorak_model.BumpHistorySearch(ctx, kind, repoID, pull, id); err != nil {
		return nil, err
	}
	return anorak_model.GetHistorySearch(ctx, kind, id)
}

// readHistoryTask reads a task's journal events since its row's, as its journal holds them for every reader.
func readHistoryTask(ctx context.Context, taskID int64) (*anorak_model.HistorySearch, error) {
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, taskID)
	if err != nil {
		return nil, err
	}
	s, err := anorak_model.GetHistorySearch(ctx, anorak_model.HistoryTask, taskID)
	if err != nil {
		return nil, err
	}
	if !has || task.NodeRunID != 0 {
		return nil, historyGone(ctx, s)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return nil, err
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	if task, _, err = catchUpTask(ctx, repo, j, task.Index); err != nil {
		return nil, err
	} else if task == nil || task.ID != taskID {
		return nil, historyGone(ctx, s)
	}
	if s == nil {
		if s, err = historyRow(ctx, anorak_model.HistoryTask, taskID, task.RepoID, false); err != nil {
			return nil, err
		}
	}
	want := s.Want
	text := taskHistoryText{turns: s.Turns, size: s.Size, cut: s.Cut, max: setting.AnorakDocs.MaxTextSize, names: map[int64]string{}}
	for s.ReadSeq < task.HeadSeq {
		events, _, err := listAgentEventsUntil(ctx, j, task, s.ReadSeq, task.HeadSeq, maxAgentEventPage)
		if err != nil {
			return nil, err
		} else if len(events) == 0 {
			break
		}
		if err := (MemoryHider{legacy: true}).Events(ctx, events); err != nil { // journals written before memory was kept out of them
			return nil, err
		}
		if err := text.add(ctx, events); err != nil {
			return nil, err
		}
		s.ReadSeq = events[len(events)-1].Seq
	}
	if len(text.parts) > 0 || s.Title != task.Title || s.Gen == 0 {
		s.Gen++
	}
	s.Title, s.Turns, s.Size, s.Cut, s.WantDone, s.RepoID, s.ReadUnix, s.Updated = task.Title, text.turns, text.size, text.cut, want, task.RepoID, timeutil.TimeStampNow(), task.UpdatedUnix
	return s, anorak_model.SaveHistoryText(ctx, s, false, text.parts, "title", "turns", "size", "cut", "want_done", "repo_id", "read_seq", "gen", "read_unix", "updated")
}

// taskHistoryText turns a task's events into parts: the person's instruction and messages, the agent's replies, plan revisions and
// review summaries, each on the page of its turn; never tool calls, their results, thinking or comments.
type taskHistoryText struct {
	turns int
	size  int64
	cut   bool
	max   int64
	names map[int64]string
	parts []*anorak_model.HistoryPart
}

func (t *taskHistoryText) add(ctx context.Context, events []agent.Envelope) error {
	for i := range events {
		e := &events[i]
		var text string
		switch e.Kind {
		case agent.KindTurnStarted:
			t.turns++
			continue
		case agent.KindTaskCreated, agent.KindMessageUser: // the first instruction is the task's creation
			var m agent.MessageUser
			if json.Unmarshal(e.Data, &m) != nil || m.Text == "" {
				continue
			}
			name, err := t.name(ctx, e.Actor)
			if err != nil {
				return err
			}
			text = "Person (" + name + "): " + m.Text
		case agent.KindMessageAgent:
			var m agent.MessageAgent
			if json.Unmarshal(e.Data, &m) != nil {
				continue
			}
			text = "Agent: " + m.Text
		case agent.KindPlanRevised:
			var p agent.PlanRevised
			if json.Unmarshal(e.Data, &p) != nil {
				continue
			}
			text = fmt.Sprintf("Plan revision %d:\n%s", p.Number, p.Text)
		case agent.KindReviewCompleted:
			var r agent.ReviewCompleted
			if json.Unmarshal(e.Data, &r) != nil {
				continue
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Review (%s): %s", r.Verdict, r.Summary)
			for _, f := range r.Findings {
				fmt.Fprintf(&b, "\n- %s", f.Severity)
				if f.File != "" {
					fmt.Fprintf(&b, " %s:%d", f.File, f.Line)
				}
				b.WriteString(" " + f.Text)
			}
			text = b.String()
		default:
			continue
		}
		n := len(t.parts)
		t.parts, t.size, t.cut = addHistoryText(t.parts, max(t.turns, 1), text, t.size, t.max, t.cut)
		for _, p := range t.parts[n:] {
			p.Seq = e.Seq
		}
	}
	return nil
}

// name is who sent a person's message, by their name now.
func (t *taskHistoryText) name(ctx context.Context, a agent.Actor) (string, error) {
	if a.Type != agent.ActorUser || a.UserID == 0 {
		return "Anorak", nil
	}
	if n, ok := t.names[a.UserID]; ok {
		return n, nil
	}
	u, err := user_model.GetUserByID(ctx, a.UserID)
	if user_model.IsErrUserNotExist(err) {
		u = user_model.NewGhostUser()
	} else if err != nil {
		return "", err
	}
	t.names[a.UserID] = u.Name
	return u.Name, nil
}

// addHistoryText adds text on page as parts of at most historyPartMax bytes, cut on a character, while the item's text
// stays within maxSize; once cut, nothing more is added.
func addHistoryText(parts []*anorak_model.HistoryPart, page int, text string, size, maxSize int64, cut bool) ([]*anorak_model.HistoryPart, int64, bool) {
	text = strings.ToValidUTF8(text, "\uFFFD")
	for !cut && text != "" {
		room := min(int64(historyPartMax), maxSize-size)
		if room <= 0 {
			return parts, size, true
		}
		n := min(int64(len(text)), room)
		for n > 0 && n < int64(len(text)) && !utf8.RuneStart(text[n]) {
			n--
		}
		if n == 0 {
			return parts, size, true
		}
		parts = append(parts, &anorak_model.HistoryPart{Page: page, Text: text[:n]})
		size += n
		if n < int64(len(text)) && room < int64(historyPartMax) {
			cut = true
		}
		text = text[n:]
	}
	return parts, size, cut
}

// readHistoryIssue reads an issue's text again, whole, when a change may have touched it.
func readHistoryIssue(ctx context.Context, issueID int64) (*anorak_model.HistorySearch, error) {
	s, err := anorak_model.GetHistorySearch(ctx, anorak_model.HistoryIssue, issueID)
	if err != nil {
		return nil, err
	}
	issue, err := issues_model.GetIssueByID(ctx, issueID)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, historyGone(ctx, s)
	} else if err != nil {
		return nil, err
	}
	if s == nil {
		if s, err = historyRow(ctx, anorak_model.HistoryIssue, issueID, issue.RepoID, issue.IsPull); err != nil {
			return nil, err
		}
	}
	if s.Gen != 0 && s.Want == s.WantDone && s.IssueUpdated == issue.UpdatedUnix && s.NumComments == issue.NumComments {
		return s, nil
	}
	want := s.Want
	parts, size, cut, err := issueHistoryParts(ctx, issue)
	if err != nil {
		return nil, err
	}
	title := fmt.Sprintf("#%d %s", issue.Index, issue.Title)
	h := sha256.New()
	h.Write([]byte(title))
	for _, p := range parts {
		fmt.Fprintf(h, "\x00%d\x00%s", p.Page, p.Text)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	moved := s.Pull != issue.IsPull || s.RepoID != issue.RepoID
	replace := s.Gen == 0 || sum != s.SHA256 || moved
	cols := []string{"want_done", "issue_updated", "num_comments", "read_unix", "repo_id", "updated"}
	if replace {
		if s.DoneGen != 0 && moved { // its entry under the old source or repo goes first
			if idx := docsIndex.Load(); idx != nil {
				if err := (*idx).Delete(ctx, historyScope(s), historySource(s), strconv.FormatInt(s.ItemID, 10)); err != nil {
					return nil, err
				}
			}
		}
		s.Gen++
		s.Title, s.SHA256, s.Size, s.Cut, s.Pull = title, sum, size, cut, issue.IsPull
		cols = append(cols, "gen", "title", "sha256", "size", "cut", "pull")
	} else {
		parts = nil
	}
	s.WantDone, s.IssueUpdated, s.NumComments, s.ReadUnix, s.RepoID, s.Updated = want, issue.UpdatedUnix, issue.NumComments, timeutil.TimeStampNow(), issue.RepoID, issue.UpdatedUnix
	return s, anorak_model.SaveHistoryText(ctx, s, replace, parts, cols...)
}

// issueHistoryParts are an issue's posts as parts, each on its page: the description, then its comments, reviews and
// review line comments in the order they were made, each headed by its author and date. A review not submitted yet,
// which only its author sees, and its line comments are left out.
func issueHistoryParts(ctx context.Context, issue *issues_model.Issue) ([]*anorak_model.HistoryPart, int64, bool, error) {
	if err := issue.LoadPoster(ctx); err != nil {
		return nil, 0, false, err
	}
	var comments issues_model.CommentList
	if err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": issue.ID}.And(builder.In("type", historyIssueComments))).
		OrderBy("created_unix, id").Find(&comments); err != nil {
		return nil, 0, false, err
	}
	if err := comments.LoadPosters(ctx); err != nil {
		return nil, 0, false, err
	}
	reviewIDs := make([]int64, 0, len(comments))
	for _, c := range comments {
		if c.ReviewID != 0 {
			reviewIDs = append(reviewIDs, c.ReviewID)
		}
	}
	reviews := map[int64]*issues_model.Review{}
	if len(reviewIDs) > 0 {
		if err := db.GetEngine(ctx).In("id", reviewIDs).Find(&reviews); err != nil {
			return nil, 0, false, err
		}
	}
	day := func(t timeutil.TimeStamp) string { return t.AsTime().UTC().Format(time.DateOnly) }
	maxSize := setting.AnorakDocs.MaxTextSize
	var parts []*anorak_model.HistoryPart
	var size int64
	cut := false
	parts, size, cut = addHistoryText(parts, 1, fmt.Sprintf("%s, %s:\n%s", issue.Poster.Name, day(issue.CreatedUnix), issue.Content), size, maxSize, cut)
	page := 1
	for _, c := range comments {
		r := reviews[c.ReviewID]
		if c.ReviewID != 0 && (r == nil || r.Type == issues_model.ReviewTypePending) {
			continue
		}
		var head string
		switch c.Type {
		case issues_model.CommentTypeCode:
			line := c.Line
			if line < 0 {
				line = -line
			}
			head = fmt.Sprintf("%s on %s:%d, %s:\n", c.Poster.Name, c.TreePath, line, day(c.CreatedUnix))
		case issues_model.CommentTypeReview:
			verdict := "comment"
			if r != nil {
				switch r.Type {
				case issues_model.ReviewTypeApprove:
					verdict = "approved"
				case issues_model.ReviewTypeReject:
					verdict = "changes requested"
				}
			}
			head = fmt.Sprintf("%s reviewed (%s), %s:\n", c.Poster.Name, verdict, day(c.CreatedUnix))
		default:
			head = fmt.Sprintf("%s, %s:\n", c.Poster.Name, day(c.CreatedUnix))
		}
		page++
		parts, size, cut = addHistoryText(parts, page, head+c.Content, size, maxSize, cut)
	}
	return parts, size, cut, nil
}

// publishHistory replaces an item's entry with its stored text and records the generation it published.
func publishHistory(ctx context.Context, s *anorak_model.HistorySearch) error {
	idx := docsIndex.Load()
	if idx == nil {
		return ErrDocsSearchNotReady
	}
	parts, err := anorak_model.GetHistoryParts(ctx, s.ID)
	if err != nil {
		return err
	}
	entry := &docs_indexer.Entry{Scope: historyScope(s), Source: historySource(s), Key: strconv.FormatInt(s.ItemID, 10), Gen: s.Gen, Updated: int64(s.Updated), Title: s.Title}
	for _, p := range parts {
		entry.Parts = append(entry.Parts, docs_indexer.Part{Page: p.Page, Text: p.Text})
	}
	if err := (*idx).Replace(ctx, entry); err != nil {
		return err
	}
	done, err := anorak_model.FinishHistorySearch(ctx, s.ID, s.Gen)
	if err == nil && done {
		s.DoneGen = s.Gen
	}
	return err
}

// pastWork is a search page's past tasks and issues with their rows, as they are now. Items before rows: a change
// committed in between moves the row past the hit, which hides it.
type pastWork struct {
	repoIDs   []int64 // the repos searched
	tasks     map[int64]*anorak_model.AgentTask
	issues    map[int64]*issues_model.Issue
	taskRows  map[int64]*anorak_model.HistorySearch
	issueRows map[int64]*anorak_model.HistorySearch
}

func loadPastWork(ctx context.Context, repoIDs, taskIDs, issueIDs []int64) (*pastWork, error) {
	p := &pastWork{repoIDs: repoIDs, issues: map[int64]*issues_model.Issue{}}
	var err error
	if p.tasks, err = anorak_model.GetAgentTasksInRepos(ctx, repoIDs, taskIDs); err != nil {
		return nil, err
	}
	if len(issueIDs) > 0 {
		list, err := issues_model.GetIssuesByIDs(ctx, issueIDs)
		if err != nil {
			return nil, err
		}
		for _, i := range list {
			p.issues[i.ID] = i
		}
	}
	if p.taskRows, err = anorak_model.GetHistorySearches(ctx, anorak_model.HistoryTask, taskIDs); err != nil {
		return nil, err
	}
	if p.issueRows, err = anorak_model.GetHistorySearches(ctx, anorak_model.HistoryIssue, issueIDs); err != nil {
		return nil, err
	}
	return p, nil
}

// hit is a past work hit as it shows, nil when it lags its item, the item is gone, or the reader may not see it.
func (p *pastWork) hit(h *docs_indexer.Hit, id int64, allowed []string) *DriveSearchFile {
	repoID := h.Scope.ID
	if !slices.Contains(allowed, h.Source) || h.Scope.Kind != docs_indexer.ScopeRepo || !slices.Contains(p.repoIDs, repoID) {
		return nil
	}
	var s *anorak_model.HistorySearch
	file := &DriveSearchFile{NameMatch: h.TitleMatch}
	if h.Source == docs_indexer.SourceTask {
		t := p.tasks[id]
		if t == nil || t.RepoID != repoID || t.NodeRunID != 0 {
			return nil
		}
		s, file.Task = p.taskRows[id], t
	} else {
		i := p.issues[id]
		if i == nil || i.RepoID != repoID || i.IsPull != (h.Source == docs_indexer.SourcePull) {
			return nil
		}
		s, file.Issue = p.issueRows[id], i
	}
	if s == nil || s.Deleted || s.RepoID != repoID || historySource(s) != h.Source || h.Gen != s.Gen || s.DoneGen != s.Gen {
		return nil
	}
	file.History = s
	return file
}

func historySnippets(ctx context.Context, s *anorak_model.HistorySearch, matches []docs_indexer.Match) ([]DriveSnippet, int, error) {
	return searchSnippets(matches, func(picked []int) ([]snippetText, error) {
		parts, err := anorak_model.GetHistoryParts(ctx, s.ID, picked...)
		texts := make([]snippetText, len(parts))
		for i, p := range parts {
			texts[i] = snippetText{Part: p.Part, Page: p.Page, Seq: p.Seq, Text: p.Text}
		}
		return texts, err
	})
}
