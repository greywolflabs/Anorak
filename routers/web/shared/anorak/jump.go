// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	"xorm.io/builder"
)

const (
	jumpNeedsYou = 5
	jumpRecent   = 5
	jumpMatches  = 8
)

// JumpRow is a task, or a shared pipeline update, as the jump box lists it: the task list's row on one line.
type JumpRow struct {
	SidebarRow
	Parts  []JumpPart // the title, with the typed letters marked
	Word   string     // its state in a word
	Tone   string     // the word's colour: waits, running, failed, or "" for none
	Update bool       // a shared pipeline update, whose Link is its own page
}

// JumpPart is a piece of a title, Mark when it is the typed letters.
type JumpPart struct {
	Text string
	Mark bool
}

// Jump is the jump box's answer: with nothing typed, what waits for the doer and their latest tasks; with words, the
// repository they name opened up, a few more it may be, and their tasks whose title holds them.
type Jump struct {
	Query         string
	NeedsYou      []JumpRow
	NeedsYouCount int  // as the AI button and the task list count it
	MoreNeedYou   bool // more wait than are listed here, the open task aside
	Recent        []JumpRow
	Repo          *JumpRepo   // the best match, opened up
	MoreRepos     []*JumpRepo // the next best, one row each
	Tasks         []JumpRow
	HomeLink      string
}

// JumpOpen is the task whose page the box is opened on, whose own group stands in for its row under Needs you or Recent.
type JumpOpen struct{ RepoID, Index int64 }

// ParseJumpOpen reads "<repo id>/<index>", the zero JumpOpen for anything else.
func ParseJumpOpen(s string) JumpOpen {
	repo, index, _ := strings.Cut(s, "/")
	repoID, err1 := strconv.ParseInt(repo, 10, 64)
	taskIndex, err2 := strconv.ParseInt(index, 10, 64)
	if err1 != nil || err2 != nil {
		return JumpOpen{}
	}
	return JumpOpen{RepoID: repoID, Index: taskIndex}
}

// LoadJump reads the jump box's rows for the doer, by the task list's rules: only their listed tasks in repos where they
// may run agents, never a node task they may not see, and the shared pipeline updates they're asked about.
func LoadJump(ctx *context.Context, q string, open JumpOpen) (*Jump, error) {
	j := &Jump{Query: q, HomeLink: setting.AppSubURL + "/"}
	repos := newSidebarRepos()
	now := time.Now()
	needs := anorak_model.NeedsDriverCond(ctx.Doer.ID, now)
	// visible is the task list's rule as a condition, so a limit counts only rows the doer may see: their repos where
	// they may run agents, node tasks only where they may read Actions
	var mine []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"driver_id": ctx.Doer.ID, "unlisted": false}).Distinct("repo_id").Find(&mine); err != nil {
		return nil, err
	}
	if err := repos.load(ctx, mine); err != nil {
		return nil, err
	}
	var all, noNodes []int64
	for _, id := range mine {
		perm := repos.perms[id]
		switch {
		case repos.byID[id] == nil || !repos.runs[id]:
		case perm.CanRead(unit_model.TypeActions):
			all = append(all, id)
		default:
			noNodes = append(noNodes, id)
		}
	}
	visible := builder.NewCond()
	if len(all) > 0 {
		visible = visible.Or(builder.In("repo_id", all))
	}
	if len(noNodes) > 0 {
		visible = visible.Or(builder.In("repo_id", noNodes).And(builder.Eq{"node_run_id": 0}))
	}
	// read is the doer's listed tasks they may see matching cond, the latest changed first
	read := func(cond builder.Cond, want int) ([]*anorak_model.AgentTask, error) {
		if want <= 0 || !visible.IsValid() {
			return nil, nil
		}
		tasks := make([]*anorak_model.AgentTask, 0, want)
		err := db.GetEngine(ctx).Where(builder.Eq{"driver_id": ctx.Doer.ID, "unlisted": false}.And(visible, cond)).OrderBy("updated_unix DESC, id DESC").Limit(want).Find(&tasks)
		return repos.keep(ctx, tasks, false), err
	}

	var waiting, rest []*anorak_model.AgentTask
	var updates []*anorak_service.HomeUpdate
	var err error
	if q != "" {
		if j.Repo, j.MoreRepos, err = loadJumpRepos(ctx, repos, q); err != nil {
			return nil, err
		}
		holds := anorak_service.TitleHolds(q)
		if waiting, err = read(holds.And(needs), jumpMatches); err != nil {
			return nil, err
		}
		if rest, err = read(holds.And(builder.Not{needs}), jumpMatches-len(waiting)); err != nil {
			return nil, err
		}
	} else {
		keepCount := anorak_service.NeedsYouRead(ctx.Doer.ID) // before the reads
		if updates, err = anorak_service.HomeUpdates(ctx, ctx.Doer, 0); err != nil {
			return nil, err
		}
		counts, err := anorak_service.TasksNeedingByRepo(ctx, ctx.Doer.ID, 0, now) // uncapped, pins included
		if err != nil {
			return nil, err
		}
		if err := repos.load(ctx, slices.Collect(maps.Keys(counts))); err != nil {
			return nil, err
		}
		j.NeedsYouCount = len(updates)
		for id, n := range counts {
			if repos.byID[id] != nil && repos.runs[id] { // the task list's rule
				j.NeedsYouCount += n
			}
		}
		keepCount(j.NeedsYouCount)
		updates = updates[:min(len(updates), jumpNeedsYou)]
		isOpen := builder.Eq{"repo_id": open.RepoID, "`index`": open.Index}
		if waiting, err = read(needs.And(builder.Not{isOpen}), jumpNeedsYou-len(updates)); err != nil {
			return nil, err
		}
		openWaits, err := read(needs.And(isOpen), 1)
		if err != nil {
			return nil, err
		}
		j.MoreNeedYou = j.NeedsYouCount > len(updates)+len(waiting)+len(openWaits)
		if rest, err = read(builder.Eq{"archived": false}.And(builder.Not{needs}, builder.Not{isOpen}), jumpRecent); err != nil {
			return nil, err
		}
	}

	idle := slices.DeleteFunc(slices.Clone(rest), func(t *anorak_model.AgentTask) bool {
		return t.Status != agent.StatusIdle || t.NodeRunID != 0 || t.PRIndex == 0
	})
	review := map[taskKey]bool{}
	ready, _ := readyToReview(ctx, repos, idle, now)
	for _, t := range ready {
		review[keyOf(t)] = true
	}
	_, pins, err := loadPinned(ctx, nil, nil)
	if err != nil {
		return nil, err
	}
	ids := repos.ids()
	for _, u := range updates {
		ids = append(ids, u.Repo.ID)
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, ids)
	if err != nil {
		return nil, err
	}

	b := sidebarBuilder{locale: ctx.Locale, now: now, doerID: ctx.Doer.ID, repos: repos, where: true}
	rows := func(tasks []*anorak_model.AgentTask, waits bool) []JumpRow {
		out := make([]JumpRow, 0, len(tasks))
		for _, t := range tasks {
			row := JumpRow{SidebarRow: b.row(t), Parts: markParts(t.Title, q)}
			setup := setups[t.RepoID]
			row.Pinned, row.Mark, row.Where = pins[keyOf(t)] != 0, setup.Mark(), cmp.Or(setup.ProjectName(), row.Where)
			switch {
			case waits && row.Reason != "":
				row.Word, row.Tone = row.Reason, "waits"
			case review[keyOf(t)]:
				row.PR, row.Dot = t.PRIndex, "grey" // as the task list's Ready to review
			default:
				label, _ := taskStatus(ctx.Locale, t)
				row.Word = label
				switch DisplayStatus(t) {
				case agent.StatusQueued, agent.StatusRunning:
					row.Tone = "running"
				case agent.StatusFailed:
					row.Tone = "failed"
				}
			}
			out = append(out, row)
		}
		return out
	}

	if q != "" {
		j.Tasks = slices.Concat(rows(waiting, true), rows(rest, false))
		return j, nil
	}
	for _, u := range updates {
		where := u.Repo.FullName()
		if u.Repo.OwnerID == ctx.Doer.ID {
			where = u.Repo.Name
		}
		row := JumpRow{SidebarRow: SidebarRow{Title: u.Trigger.Name, Link: u.Link, Where: where, RepoID: u.Repo.ID, Dot: "yellow", Age: shortAge(ctx.Locale, now.Sub(u.When.AsTime()))}, Update: true}
		row.Parts = []JumpPart{{Text: row.Title}}
		row.Word, row.Tone, row.Mark = ctx.Locale.TrString("agents.home.update_tag"), "waits", setups[u.Repo.ID].Mark()
		j.NeedsYou = append(j.NeedsYou, row)
	}
	j.NeedsYou = append(j.NeedsYou, rows(waiting, true)...)
	j.Recent = rows(rest, false)
	return j, nil
}

// markParts splits title around every place it holds q, in any case as the search matched it.
func markParts(title, q string) []JumpPart {
	if q == "" {
		return []JumpPart{{Text: title}}
	}
	var parts []JumpPart
	n, start := utf8.RuneCountInString(q), 0
	for i := 0; i < len(title); {
		end, runes := i, 0
		for end < len(title) && runes < n {
			_, size := utf8.DecodeRuneInString(title[end:])
			end += size
			runes++
		}
		if runes == n && strings.EqualFold(title[i:end], q) {
			if start < i {
				parts = append(parts, JumpPart{Text: title[start:i]})
			}
			parts = append(parts, JumpPart{Text: title[i:end], Mark: true})
			i, start = end, end
			continue
		}
		_, size := utf8.DecodeRuneInString(title[i:])
		i += size
	}
	if start < len(title) {
		parts = append(parts, JumpPart{Text: title[start:]})
	}
	return parts
}
