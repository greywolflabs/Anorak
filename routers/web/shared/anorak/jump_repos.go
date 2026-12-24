// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	"xorm.io/builder"
)

const jumpRepos = 5 // the one opened up and four more

// JumpRepo is a repository the jump box found: its name with the typed letters marked and, for the one opened up,
// where it leads.
type JumpRepo struct {
	Repo     *repo_model.Repository
	Mark     anorak_model.AgentRepoMark
	Owner    []JumpPart // "owner/"
	Name     []JumpPart
	NeedsYou int
	Rows     []JumpLink
}

// JumpLink is a row of the repo opened up: New task in it, one of its links, or All tasks in it.
type JumpLink struct {
	Text, Icon, Link string
	NewTask          bool // Home's prompt box with the repo picked
}

// jumpName is the repository name typed, split at its slash when it has one.
type jumpName struct {
	q, owner, name string
	slash          bool
}

func parseJumpName(word string) (jumpName, bool) {
	q := strings.ToLower(word) // owner and repo names are ASCII
	switch strings.Count(q, "/") {
	case 0:
		return jumpName{q: q}, true
	case 1:
		owner, name, _ := strings.Cut(q, "/")
		return jumpName{q: q, owner: owner, name: name, slash: true}, true
	}
	return jumpName{}, false // a name holds no slash
}

// tier ranks a repo for the name typed: 1 its name is it, 2 its name starts with it, 3 owner/name starts with it, 4
// owner/name holds it, 0 no match. conds says the same in SQL.
func (j jumpName) tier(owner, name string) int {
	owner, name = strings.ToLower(owner), strings.ToLower(name)
	if !j.slash {
		switch {
		case name == j.q:
			return 1
		case strings.HasPrefix(name, j.q):
			return 2
		case strings.HasPrefix(owner, j.q):
			return 3
		case strings.Contains(name, j.q) || strings.Contains(owner, j.q):
			return 4
		}
		return 0
	}
	switch {
	case owner == j.owner && name == j.name:
		return 1
	case owner == j.owner && strings.HasPrefix(name, j.name):
		return 3
	case strings.HasSuffix(owner, j.owner) && strings.HasPrefix(name, j.name):
		return 4
	}
	return 0
}

type jumpTierCond struct {
	tier int
	cond builder.Cond
}

// conds are tier's tiers as conditions on the repository table, best first.
func (j jumpName) conds() []jumpTierCond {
	const owner, name = "LOWER(`repository`.owner_name)", "`repository`.lower_name"
	esc := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "![").Replace // as titleHolds
	like := func(col, pattern string) builder.Cond { return builder.Expr(col+" LIKE ? ESCAPE '!'", pattern) }
	if !j.slash {
		return []jumpTierCond{
			{1, builder.Eq{name: j.q}},
			{2, like(name, esc(j.q)+"%")},
			{3, like(owner, esc(j.q)+"%")},
			{4, builder.Or(like(name, "%"+esc(j.q)+"%"), like(owner, "%"+esc(j.q)+"%"))},
		}
	}
	return []jumpTierCond{
		{1, builder.And(builder.Expr(owner+" = ?", j.owner), builder.Eq{name: j.name})},
		{3, builder.And(builder.Expr(owner+" = ?", j.owner), like(name, esc(j.name)+"%"))},
		{4, builder.And(like(owner, "%"+esc(j.owner)), like(name, esc(j.name)+"%"))},
	}
}

type jumpCandidate struct {
	repo   *repo_model.Repository
	tier   int
	latest timeutil.TimeStamp // the doer's latest task in it, 0 for none
}

// findJumpRepos is the repos whose name matches, best first, at most jumpRepos, ranked across every repo the doer may
// read: per tier, those the doer has the latest tasks in and the latest updated, a few each, so a cut never drops one
// that would have ranked higher.
func findJumpRepos(ctx *context.Context, repos *sidebarRepos, j jumpName) ([]*repo_model.Repository, error) {
	readable := repo_model.SearchRepositoryCondition(repo_model.SearchRepoOptions{Actor: ctx.Doer, Private: true, HideHiddenRepos: true}) // Gitea's own repository search
	found := map[int64]*jumpCandidate{}
	var withTasks []int64
	better := builder.NewCond()
	for _, c := range j.conds() {
		cond := readable.And(c.cond)
		if better.IsValid() {
			cond = cond.And(builder.Not{better})
		}
		better = better.Or(c.cond)
		var latest []struct {
			RepoID int64
			Latest timeutil.TimeStamp
		}
		if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Select("repo_id, MAX(updated_unix) AS latest").
			Where(builder.Eq{"driver_id": ctx.Doer.ID, "unlisted": false}.And(builder.In("repo_id", builder.Select("`repository`.id").From("`repository`").Where(cond)))).
			GroupBy("repo_id").OrderBy("latest DESC, repo_id DESC").Limit(jumpRepos).Find(&latest); err != nil {
			return nil, err
		}
		for _, r := range latest {
			found[r.RepoID] = &jumpCandidate{latest: r.Latest}
			withTasks = append(withTasks, r.RepoID)
		}
		var page []*repo_model.Repository
		if err := db.GetEngine(ctx).Where(cond).OrderBy("`repository`.updated_unix DESC, `repository`.id DESC").Limit(jumpRepos).Find(&page); err != nil {
			return nil, err
		}
		for _, repo := range page {
			if found[repo.ID] == nil {
				found[repo.ID] = &jumpCandidate{}
			}
			found[repo.ID].repo = repo
		}
	}
	if len(withTasks) > 0 {
		byID, err := repo_model.GetRepositoriesMapByIDs(ctx, withTasks)
		if err != nil {
			return nil, err
		}
		for id, repo := range byID {
			found[id].repo = repo
		}
	}

	ranked := make([]*jumpCandidate, 0, len(found))
	for _, c := range found {
		if c.repo == nil {
			continue // gone meanwhile
		}
		if c.tier = j.tier(c.repo.OwnerName, c.repo.Name); c.tier > 0 {
			ranked = append(ranked, c)
		}
	}
	slices.SortFunc(ranked, func(a, b *jumpCandidate) int {
		return cmp.Or(
			cmp.Compare(a.tier, b.tier),
			cmpTrue(a.latest > 0, b.latest > 0),
			cmp.Compare(b.latest, a.latest),
			cmp.Compare(util.Iif(a.latest > 0, 0, b.repo.UpdatedUnix), util.Iif(b.latest > 0, 0, a.repo.UpdatedUnix)), // repos with tasks tie by ID, as their read cuts
			cmp.Compare(b.repo.ID, a.repo.ID),
		)
	})
	out := make([]*repo_model.Repository, 0, jumpRepos)
	for _, c := range ranked {
		if len(out) == jumpRepos {
			break
		}
		if repos.byID[c.repo.ID] == nil {
			if err := repos.addRead(ctx, c.repo); err != nil {
				return nil, err
			}
		}
		if perm := repos.perms[c.repo.ID]; !perm.HasAnyUnitAccessOrPublicAccess() {
			continue // a second guard: the search's rule already leaves these out
		}
		out = append(out, c.repo)
	}
	return out, nil
}

func cmpTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// loadJumpRepos is the repos for the jump box's words: the first is the name, any others narrow the one opened up to
// its rows holding them, and leave the repos out when none of its rows does.
func loadJumpRepos(ctx *context.Context, repos *sidebarRepos, q string) (opened *JumpRepo, more []*JumpRepo, err error) {
	words := strings.Fields(q)
	if len(words) == 0 {
		return nil, nil, nil
	}
	j, ok := parseJumpName(words[0])
	if !ok {
		return nil, nil, nil
	}
	found, err := findJumpRepos(ctx, repos, j)
	if err != nil || len(found) == 0 {
		return nil, nil, err
	}
	narrow := words[1:]
	ids := make([]int64, len(found))
	for i, repo := range found {
		ids[i] = repo.ID
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, ids)
	if err != nil {
		return nil, nil, err
	}
	counts, err := anorak_model.CountAgentTasksNeedingDriverByRepo(ctx, ctx.Doer.ID, ids)
	if err != nil {
		return nil, nil, err
	}
	offers, err := anorak_model.VisiblePipelineUpdates(ctx, ctx.Doer, 0)
	if err != nil {
		return nil, nil, err
	}
	offered := map[int64][]int64{} // the triggers the task list's updates hold, by repo
	for _, o := range offers {
		if slices.Contains(ids, o.RepoID) {
			offered[o.RepoID] = append(offered[o.RepoID], o.TriggerID)
		}
	}
	for id, triggers := range offered { // the task list's repo number counts those of them it shows, read for these repos alone
		updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, id)
		if err != nil {
			return nil, nil, err
		}
		for _, u := range updates {
			if slices.Contains(triggers, u.Trigger.ID) {
				counts[id]++
			}
		}
	}
	list := make([]*JumpRepo, len(found))
	for i, repo := range found {
		full := repo.FullName()
		parts := markParts(full, words[0])
		owner, name := splitParts(parts, len(repo.OwnerName)+1)
		list[i] = &JumpRepo{Repo: repo, Mark: setups[repo.ID].Mark(), Owner: owner, Name: name, NeedsYou: counts[repo.ID]}
	}
	opened = list[0]
	if opened.Rows, err = jumpRepoRows(ctx, repos, opened.Repo, setups); err != nil {
		return nil, nil, err
	}
	if len(narrow) > 0 {
		opened.Rows = slices.DeleteFunc(opened.Rows, func(l JumpLink) bool {
			text := strings.ToLower(l.Text)
			return slices.ContainsFunc(narrow, func(w string) bool { return !strings.Contains(text, strings.ToLower(w)) })
		})
		if len(opened.Rows) == 0 {
			return nil, nil, nil
		}
	}
	return opened, list[1:], nil
}

// jumpRepoRows is where the repo opened up leads: New task in it where Home offers it, its links as the doer's task
// list shows them, All tasks in it where its AI pages are open to them, else its code page.
func jumpRepoRows(ctx *context.Context, repos *sidebarRepos, repo *repo_model.Repository, setups map[int64]*anorak_model.AgentRepoSetup) ([]JumpLink, error) {
	var rows []JumpLink
	home, err := anorak_service.HomeRepoNamed(ctx, ctx.Doer, repo.FullName())
	if err != nil {
		return nil, err
	}
	if home != nil {
		rows = append(rows, JumpLink{Text: ctx.Locale.TrString("agents.jump.new_task_in", repo.Name), Icon: "octicon-plus", Link: anorak_service.HomeRepoLink(repo), NewTask: true})
	}
	perm := repos.perms[repo.ID]
	parts, err := sidebarParts(ctx, repo, setups[repo.ID].ProjectName() != "", perm, "", repos.runs[repo.ID])
	if err != nil {
		return nil, err
	}
	link := func(l SidebarLink) JumpLink {
		return JumpLink{Text: ctx.Locale.TrString(l.Text), Icon: l.Icon, Link: l.Link}
	}
	for _, l := range chosenLinks(slices.Clone(parts), linkChoice(setups, repo.ID)) {
		rows = append(rows, link(l))
	}
	if anorak_service.CanReadAgents(ctx, perm) {
		rows = append(rows, JumpLink{Text: ctx.Locale.TrString("agents.jump.all_tasks_in", repo.Name), Icon: "octicon-arrow-right", Link: repo.Link() + "/agents/all?driver=me"})
	}
	switch {
	case len(rows) > 0:
	case len(parts) > 0: // none picked: the first page they may open
		rows = append(rows, link(parts[0]))
	default: // its home sends them on to a page they may read
		rows = append(rows, JumpLink{Text: ctx.Locale.TrString("repo.code"), Icon: "octicon-code", Link: repo.Link()})
	}
	return rows, nil
}

// splitParts cuts parts at byte offset at, a mark across it showing on both sides.
func splitParts(parts []JumpPart, at int) (before, after []JumpPart) {
	pos := 0
	for _, p := range parts {
		end := pos + len(p.Text)
		switch {
		case end <= at:
			before = append(before, p)
		case pos >= at:
			after = append(after, p)
		default:
			before = append(before, JumpPart{Text: p.Text[:at-pos], Mark: p.Mark})
			after = append(after, JumpPart{Text: p.Text[at-pos:], Mark: p.Mark})
		}
		pos = end
	}
	return before, after
}
