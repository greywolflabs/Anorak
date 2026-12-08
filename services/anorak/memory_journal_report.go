// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/services/cron"
)

// Journals written before issue 307 hold the owner's memory in full.

var registerReportJournalMemoryTask = func() error {
	return cron.RegisterTask("anorak_report_journal_memory", &cron.BaseConfig{Enabled: false, Schedule: "@every 720h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return ReportJournalMemory(ctx)
		})
}

// the bounds of what one notice names
const (
	maxMemoryReposListed = 50
	maxMemoryTasksListed = 20
)

// readers are who can fetch a repo's journals, widest first.
type readers int

const (
	readersAnyone readers = iota
	readersSignedIn
	readersMembers
)

func (r readers) String() string {
	return [...]string{"public", "signed-in users", "private"}[r]
}

type journalMemoryRepo struct {
	name    string
	readers readers
	tasks   []int64
	events  int
	failed  []string // tasks whose journals were read only in part, or not at all
}

// ReportJournalMemory names, in one admin notice, the repos whose task journals still hold the owner's memory, those
// the most people can read first, and what it could not read.
func ReportJournalMemory(ctx context.Context) error {
	var repoIDs []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Distinct("repo_id").OrderBy("repo_id").Find(&repoIDs); err != nil {
		return err
	}
	var found []journalMemoryRepo
	var failed []string
	for _, id := range repoIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := journalMemoryOf(ctx, id)
		if err != nil {
			log.Error("%s agents report the memory in the journals of repo %d: %v", logPrefix, id, err)
			name := r.name
			if name == "" {
				name = fmt.Sprintf("repo %d", id)
			}
			failed = append(failed, name+" ("+journalReadFailure(err)+")")
			continue
		}
		for _, f := range r.failed {
			failed = append(failed, r.name+" "+f)
		}
		if len(r.tasks) > 0 {
			found = append(found, r)
		}
	}
	slices.SortStableFunc(found, func(a, b journalMemoryRepo) int { return int(a.readers) - int(b.readers) })
	return system_model.CreateNotice(ctx, system_model.NoticeTask, "%s", journalMemoryNotice(found, failed))
}

// journalReadFailure names what kept a journal from being read, never what it holds.
func journalReadFailure(err error) string {
	switch {
	case errors.Is(err, agent.ErrDamaged):
		return "damaged"
	case errors.Is(err, errJournalMissing):
		return "journal missing"
	case errors.Is(err, errJournalCutShort):
		return "read only in part"
	}
	return "not readable"
}

func journalMemoryNotice(found []journalMemoryRepo, failed []string) string {
	var b strings.Builder
	switch {
	case len(found) == 0 && len(failed) == 0:
		b.WriteString("No Anorak task journal holds the instance owner's memory.")
	case len(found) == 0:
		b.WriteString("None of the Anorak task journals read holds the instance owner's memory.")
	default:
		b.WriteString("Anorak task journals that still hold the instance owner's memory, which whoever can read their repo can fetch:")
		for i, r := range found {
			if i == maxMemoryReposListed {
				fmt.Fprintf(&b, " and %d more repos;", len(found)-i)
				break
			}
			names := make([]string, 0, min(len(r.tasks), maxMemoryTasksListed)+1)
			for _, index := range r.tasks[:min(len(r.tasks), maxMemoryTasksListed)] {
				names = append(names, fmt.Sprintf("#%d", index))
			}
			if len(r.tasks) > maxMemoryTasksListed {
				names = append(names, fmt.Sprintf("and %d more", len(r.tasks)-maxMemoryTasksListed))
			}
			fmt.Fprintf(&b, " %s (%s): tasks %s, memory events %d;", r.name, r.readers, strings.Join(names, ", "), r.events)
		}
	}
	if len(failed) > 0 {
		listed := failed[:min(len(failed), maxMemoryReposListed)]
		fmt.Fprintf(&b, " Not read in full: %s", strings.Join(listed, "; "))
		if len(failed) > len(listed) {
			fmt.Fprintf(&b, " and %d more", len(failed)-len(listed))
		}
		b.WriteString(".")
	}
	return b.String()
}

// journalMemoryOf is what of the repo's task journals holds memory; a task it can't read in full is a failure of its
// own, so the repo's other tasks still count.
func journalMemoryOf(ctx context.Context, repoID int64) (journalMemoryRepo, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return journalMemoryRepo{}, nil
	} else if err != nil {
		return journalMemoryRepo{}, err
	}
	r := journalMemoryRepo{name: repo.FullName()}
	if r.readers, err = journalReaders(ctx, repo); err != nil {
		return r, err
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return r, err
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where("repo_id = ?", repoID).OrderBy("`index`").Find(&tasks); err != nil {
		return r, err
	}
	for _, task := range tasks {
		n, err := taskJournalMemory(ctx, j, task)
		if err != nil {
			log.Error("%s agents report the memory in the journal of %s#%d: %v", logPrefix, repo.FullName(), task.Index, err)
			r.failed = append(r.failed, fmt.Sprintf("#%d (%s)", task.Index, journalReadFailure(err)))
		}
		if n > 0 {
			r.tasks = append(r.tasks, task.Index)
			r.events += n
		}
	}
	return r, nil
}

// journalReaders is who can fetch the repo's agents store, as the git route lets them.
func journalReaders(ctx context.Context, repo *repo_model.Repository) (readers, error) {
	if err := repo.LoadOwner(ctx); err != nil {
		return readersMembers, err
	}
	if repo.IsPrivate || repo.Owner.Visibility.IsPrivate() {
		return readersMembers, nil
	}
	if setting.Service.RequireSignInViewStrict {
		return readersSignedIn, nil
	}
	anonymous, err := access_model.GetDoerRepoPermission(ctx, repo, nil)
	if err != nil {
		return readersMembers, err
	}
	if repo.Owner.Visibility.IsPublic() || anonymous.CanRead(unit_model.TypeCode) {
		return readersAnyone, nil
	}
	return readersSignedIn, nil
}

var errJournalCutShort = errors.New("the journal ends before the task's head")

// taskJournalMemory counts the events of the task's journal that hold memory, as far as it can read it.
func taskJournalMemory(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask) (int, error) {
	calls := map[string]bool{} // by attempt and call ID
	held := 0
	last := int64(0)
	for {
		events, next, err := listAgentEventsUntil(ctx, j, task, last, task.HeadSeq, maxAgentEventPage)
		if err != nil {
			return held, err
		}
		for i := range events {
			if journalHoldsMemory(&events[i], calls) {
				held++
			}
			last = events[i].Seq
		}
		if next == 0 || len(events) == 0 {
			break
		}
	}
	if last < task.HeadSeq { // a damaged journal reads as far as it is valid
		return held, errJournalCutShort
	}
	return held, nil
}

// journalHoldsMemory reports whether the journal holds a memory event in more than its hidden form.
func journalHoldsMemory(e *agent.Envelope, calls map[string]bool) bool {
	switch e.Kind {
	case agent.KindToolCall:
		var c agent.ToolCall
		if json.Unmarshal(e.Data, &c) != nil || !isMemoryTool(c.Tool) {
			return false
		}
		calls[e.Attempt+"/"+c.CallID] = true
		hidden := *e
		hideMemory(&hidden)
		return !bytes.Equal(hidden.Data, e.Data)
	case agent.KindToolResult:
		var r agent.ToolResult
		if json.Unmarshal(e.Data, &r) != nil || !calls[e.Attempt+"/"+r.CallID] && !memoryAnswer(r.Output) {
			return false
		}
		return hiddenMemoryResult(r) != r
	case agent.KindMemoryReviewed:
		var d agent.MemoryReviewed
		return json.Unmarshal(e.Data, &d) == nil && (d.Entry != "" || d.Match != "")
	}
	return false
}
