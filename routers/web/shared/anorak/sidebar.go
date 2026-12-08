// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	"xorm.io/builder"
)

const (
	sidebarGroupCap  = 50 // waiting and running tasks all show: a person has far fewer
	sidebarRecent    = 10
	sidebarRepoTasks = 5
	sidebarMatches   = 20
	sidebarOpenKept  = 20 // repos whose opened or closed state the session remembers

	sessionSidebarOnly = "anorak_sidebar_only" // the repo ID the AI tab narrowed the list to
	sessionSidebarOpen = "anorak_sidebar_open" // "id:1,id:0", the repos opened or closed by hand, the latest first
)

var sidebarRunning = []agent.Status{agent.StatusQueued, agent.StatusRunning}

// SidebarRow is a task as the AI workspace's sidebar lists it.
type SidebarRow struct {
	Index    int64
	RepoID   int64
	Link     string // its repo's
	Where    string // its repo's name, on the rows atop every repo's list
	Title    string
	Dot      string // the status dot's colour
	Age      string
	Reason   string // what a waiting task waits for
	Waits    bool   // a pin that waits for the doer, which says why in words
	PR       int64  // its open pull request, on a Ready to review row
	Selected bool
	Rename   bool // the doer drives it and may run the repo's agents
	Pipeline bool // a pipeline run's node task
	Delete   bool // the doer may delete it now, from its menu
	Close    bool // the doer may complete it from its menu: an open task of theirs
	Archive  bool // the doer may archive it from its menu: a task of theirs not archived yet
	Pinned   bool
	Branch   string
}

// SidebarUpdate is a shared pipeline update in Needs you: an Ask me offer the doer is asked about.
type SidebarUpdate struct {
	Title, Where, Link string
}

// SidebarLink is one of a repo's parts its sidebar row opens.
type SidebarLink struct {
	Key    string // the page it opens, as Sidebar.At names it
	Text   string // locale key
	Icon   string
	Link   string
	Active bool
}

// SidebarRepo is a repo under the sidebar's Repositories, with what it shows opened.
type SidebarRepo struct {
	Repo     *repo_model.Repository
	NeedsYou int
	Open     bool
	Links    []SidebarLink
	Tasks    []SidebarRow
}

// Sidebar is the AI workspace's sidebar: the tasks the doer pinned, then their tasks waiting for them, those with a
// pull request to review and those running, of every repo with the repos under them or, narrowed, of the page's repo
// under its parts.
type Sidebar struct {
	Base                            string                 // where its own routes hang off: the page's repo, or /user on Home
	NewLink, NewAllLink             string                 // New task, narrowed or not
	Only                            *repo_model.Repository // the repo the list is narrowed to
	At                              string                 // the repo page the sidebar sits on: memory, saved or shell
	Pinned, NeedsYou, Review        []SidebarRow
	Updates                         []SidebarUpdate // above NeedsYou's tasks
	NeedsYouCount                   int             // NeedsYou with the pins that wait for the doer and the updates, as Home counts them
	Running, Recent                 []SidebarRow    // Recent only narrowed
	MoreRecent                      bool
	Links                           []SidebarLink  // the narrowed repo's parts, at the top
	Repos                           []*SidebarRepo // every repo's, under the tasks
	MoreRepos, Migrations, Narrowed bool
}

// SidebarNarrowed reports whether the page's list shows narrowed to its repo, which the session says on a full page;
// a refresh says it itself, so another tab can't change an open page.
func SidebarNarrowed(ctx *context.Context, refresh bool) bool {
	if refresh {
		return ctx.FormBool("only")
	}
	if on, set := ctx.Data["AgentSidebarNarrowed"].(bool); set { // the AI tab's own page, which just narrowed it
		return on
	}
	if ctx.Repo.Repository == nil { // Home lists every repo
		return false
	}
	id, _ := ctx.Session.Get(sessionSidebarOnly).(int64)
	return id != 0 && id == ctx.Repo.Repository.ID
}

// SetSidebarNarrowed narrows the doer's list to the page's repo, or shows every repo again.
func SetSidebarNarrowed(ctx *context.Context, on bool) error {
	if !on {
		if ctx.Session.Get(sessionSidebarOnly) == nil {
			return nil
		}
		return ctx.Session.Delete(sessionSidebarOnly)
	}
	return ctx.Session.Set(sessionSidebarOnly, ctx.Repo.Repository.ID)
}

// sidebarOpened is the repos opened (true) or closed by hand, by ID.
func sidebarOpened(ctx *context.Context) map[int64]bool {
	opened := map[int64]bool{}
	s, _ := ctx.Session.Get(sessionSidebarOpen).(string)
	for item := range strings.SplitSeq(s, ",") {
		id, open, ok := strings.Cut(item, ":")
		if n, err := strconv.ParseInt(id, 10, 64); ok && err == nil {
			opened[n] = open == "1"
		}
	}
	return opened
}

// SetSidebarOpen remembers the page's repo opened or closed in the doer's list.
func SetSidebarOpen(ctx *context.Context, open bool) error {
	s, _ := ctx.Session.Get(sessionSidebarOpen).(string)
	id := strconv.FormatInt(ctx.Repo.Repository.ID, 10)
	items := []string{id + ":" + util.Iif(open, "1", "0")}
	for item := range strings.SplitSeq(s, ",") {
		if item != "" && !strings.HasPrefix(item, id+":") && len(items) < sidebarOpenKept {
			items = append(items, item)
		}
	}
	return ctx.Session.Set(sessionSidebarOpen, strings.Join(items, ","))
}

// sidebarRepos are the repos the sidebar's rows come from, with the doer's permission in each, read once.
type sidebarRepos struct {
	byID  map[int64]*repo_model.Repository
	perms map[int64]access_model.Permission
	runs  map[int64]bool // the doer may run its agents, which their own rows need; a pin only needs to read its tasks
}

func newSidebarRepos() *sidebarRepos {
	return &sidebarRepos{byID: map[int64]*repo_model.Repository{}, perms: map[int64]access_model.Permission{}, runs: map[int64]bool{}}
}

func (r *sidebarRepos) add(repo *repo_model.Repository, perm access_model.Permission, runs bool) {
	r.byID[repo.ID], r.perms[repo.ID], r.runs[repo.ID] = repo, perm, runs
}

// load reads the repos of the tasks not read yet, in one query, with the doer's permission in each.
func (r *sidebarRepos) load(ctx *context.Context, extra []int64, tasks ...[]*anorak_model.AgentTask) error {
	var ids []int64
	add := func(id int64) {
		if _, ok := r.byID[id]; !ok && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range extra {
		add(id)
	}
	for _, group := range tasks {
		for _, t := range group {
			add(t.RepoID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		repo := repos[id]
		if repo == nil {
			r.byID[id] = nil // gone: its rows are left out
			continue
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, ctx.Doer)
		if err != nil {
			return err
		}
		runs := false
		if repo.UnitEnabled(ctx, unit_model.TypeAgents) {
			if runs, err = anorak_service.CanRunAgents(ctx, ctx.Doer, perm, repo); err != nil {
				return err
			}
		}
		r.add(repo, perm, runs)
	}
	return nil
}

// shows reports whether the doer sees the task in the sidebar: their own where they may run agents, a pin where they
// may read its tasks, never a node task they may not see.
func (r *sidebarRepos) shows(ctx *context.Context, t *anorak_model.AgentTask, pin bool) bool {
	if r.byID[t.RepoID] == nil {
		return false
	}
	perm := r.perms[t.RepoID]
	if anorak_service.NodeTaskHidden(perm, t) {
		return false
	}
	if pin {
		return anorak_service.CanReadAgents(ctx, perm)
	}
	return r.runs[t.RepoID]
}

func (r *sidebarRepos) keep(ctx *context.Context, tasks []*anorak_model.AgentTask, pin bool) []*anorak_model.AgentTask {
	return slices.DeleteFunc(tasks, func(t *anorak_model.AgentTask) bool { return !r.shows(ctx, t, pin) })
}

// readTasks reads the doer's tasks in the repo (0: every repo) matching cond, the latest changed first.
func readTasks(ctx *context.Context, repoID int64, cond builder.Cond, limit int) ([]*anorak_model.AgentTask, error) {
	cond = builder.Eq{"driver_id": ctx.Doer.ID, "unlisted": false}.And(cond)
	if repoID != 0 {
		cond = cond.And(builder.Eq{"repo_id": repoID})
	}
	tasks := make([]*anorak_model.AgentTask, 0, limit)
	return tasks, db.GetEngine(ctx).Where(cond).OrderBy("updated_unix DESC, id DESC").Limit(limit).Find(&tasks)
}

// countNeeding counts, by repo, the doer's tasks in the repo (0: every repo) matching needs, pins included and
// uncapped, as Home's inbox reads them whole.
func countNeeding(ctx *context.Context, repoID int64, needs builder.Cond) (map[int64]int, error) {
	cond := builder.Eq{"driver_id": ctx.Doer.ID, "unlisted": false}.And(needs)
	if repoID != 0 {
		cond = cond.And(builder.Eq{"repo_id": repoID})
	}
	var rows []struct {
		RepoID int64
		N      int
	}
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Select("repo_id, COUNT(*) AS n").Where(cond).GroupBy("repo_id").Find(&rows); err != nil {
		return nil, err
	}
	counts := make(map[int64]int, len(rows))
	for _, r := range rows {
		counts[r.RepoID] = r.N
	}
	return counts, nil
}

// pinsNeeding are the pinned tasks matching needs.
func pinsNeeding(ctx *context.Context, pinned []*anorak_model.AgentTask, needs builder.Cond) (map[taskKey]bool, error) {
	waits := map[taskKey]bool{}
	if len(pinned) == 0 {
		return waits, nil
	}
	ids := make([]int64, 0, len(pinned))
	for _, t := range pinned {
		ids = append(ids, t.ID)
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Cols("repo_id", "`index`").Where(builder.In("id", ids).And(builder.Eq{"unlisted": false}, needs)).Find(&tasks); err != nil {
		return nil, err
	}
	for _, t := range tasks {
		waits[keyOf(t)] = true
	}
	return waits, nil
}

type taskKey struct{ repo, index int64 }

func keyOf(t *anorak_model.AgentTask) taskKey { return taskKey{t.RepoID, t.Index} }

// LoadSidebar reads the doer's sidebar for the page's repo with sel, the task the page shows, highlighted; narrowed, it
// holds the page's repo alone. at is the repo page it sits on, whose link it marks. Home has no repo: every repo, no
// task open.
func LoadSidebar(ctx *context.Context, sel int64, narrowed bool, at string) (*Sidebar, error) {
	page := ctx.Repo.Repository
	s := &Sidebar{At: at, Narrowed: narrowed, Migrations: !setting.Repository.DisableMigrations}
	repos := newSidebarRepos()
	var pageID int64
	if page == nil {
		s.Base, s.NewLink, s.NewAllLink = setting.AppSubURL+"/user", setting.AppSubURL+"/", setting.AppSubURL+"/"
		sel, narrowed, s.Narrowed = 0, false, false
	} else {
		pageID = page.ID
		s.Base, s.NewAllLink = page.Link(), page.Link()+"/agents?all=1"
		s.NewLink = util.Iif(narrowed, page.Link()+"/agents", s.NewAllLink)
		repos.add(page, ctx.Repo.Permission, true) // the page shows the workspace only to whom may run its agents
	}
	var only int64
	var listed []*anorak_service.HomeRepo
	if narrowed {
		s.Only, only = page, page.ID
	} else {
		var err error
		if listed, s.MoreRepos, err = anorak_service.AgentRepos(ctx, ctx.Doer); err != nil {
			return nil, err
		}
		for _, r := range listed {
			if r.Repo.ID != pageID {
				repos.add(r.Repo, r.Perm, true)
			}
		}
	}

	pinned, err := loadPinned(ctx, only)
	if err != nil {
		return nil, err
	}
	pins := make(map[taskKey]bool, len(pinned))
	for _, t := range pinned {
		pins[keyOf(t)] = true
	}
	unpinned := func(tasks []*anorak_model.AgentTask, limit int) []*anorak_model.AgentTask {
		tasks = slices.DeleteFunc(tasks, func(t *anorak_model.AgentTask) bool { return pins[keyOf(t)] })
		return tasks[:min(len(tasks), limit)]
	}
	now := time.Now()
	needs := anorak_model.NeedsDriverCond(ctx.Doer.ID, now) // Home's inbox's Needs you
	waiting, err := readTasks(ctx, only, needs, sidebarGroupCap+len(pinned))
	if err != nil {
		return nil, err
	}
	pulls, err := readTasks(ctx, only, builder.Eq{"status": agent.StatusIdle, "node_run_id": 0}.And(builder.Neq{"pr_index": 0}, builder.Not{needs}), sidebarGroupCap+len(pinned))
	if err != nil {
		return nil, err
	}
	running, err := readTasks(ctx, only, builder.In("status", sidebarRunning), sidebarGroupCap+len(pinned))
	if err != nil {
		return nil, err
	}
	needCounts, err := countNeeding(ctx, only, needs)
	if err != nil {
		return nil, err
	}
	pinWaits, err := pinsNeeding(ctx, pinned, needs)
	if err != nil {
		return nil, err
	}
	if err := repos.load(ctx, slices.Collect(maps.Keys(needCounts)), pinned, waiting, pulls, running); err != nil {
		return nil, err
	}
	pinned = repos.keep(ctx, pinned, true)
	waiting = unpinned(repos.keep(ctx, waiting, false), sidebarGroupCap)
	running = unpinned(repos.keep(ctx, running, false), sidebarGroupCap)
	review := readyToReview(ctx, repos, unpinned(repos.keep(ctx, pulls, false), sidebarGroupCap), now)
	var recent []*anorak_model.AgentTask
	if narrowed {
		// what waits for nobody: ended tasks, open ones that ask nothing, node tasks, whose run reads their answer;
		// archived tasks are put away. One more says there are older ones.
		listed := make(map[taskKey]bool, len(waiting)+len(review))
		for _, t := range slices.Concat(waiting, review) {
			listed[keyOf(t)] = true
		}
		quiet := builder.NotIn("status", sidebarRunning).And(builder.Eq{"archived": false})
		if recent, err = readTasks(ctx, only, quiet, sidebarRecent+1+len(pinned)+len(listed)); err != nil {
			return nil, err
		}
		recent = slices.DeleteFunc(recent, func(t *anorak_model.AgentTask) bool { return listed[keyOf(t)] })
		recent = unpinned(repos.keep(ctx, recent, false), sidebarRecent+1)
	}

	b := sidebarBuilder{locale: ctx.Locale, now: now, doerID: ctx.Doer.ID, page: pageID, sel: sel, repos: repos, where: !narrowed}
	s.Pinned = b.rows(pinned)
	s.NeedsYou = b.rows(waiting)
	updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, only)
	if err != nil {
		return nil, err
	}
	updateCounts := map[int64]int{}
	for _, u := range updates {
		row := SidebarUpdate{Title: u.Trigger.Name, Link: u.Link}
		if !narrowed {
			row.Where = u.Repo.FullName() + " · " + ctx.Locale.TrString("agents.home.update_out", u.To.Number)
		}
		s.Updates = append(s.Updates, row)
		updateCounts[u.Repo.ID]++
	}
	s.NeedsYouCount += len(updates)
	for id, n := range needCounts {
		if repos.byID[id] != nil && repos.runs[id] { // the rows' own rule: the doer's tasks where they may run agents
			s.NeedsYouCount += n
		}
	}
	for i, t := range pinned {
		row := &s.Pinned[i]
		row.Pinned, row.Waits = true, pinWaits[keyOf(t)] && repos.runs[t.RepoID] && row.Reason != ""
	}
	for _, t := range review {
		row := b.row(t)
		row.PR, row.Dot = t.PRIndex, "grey" // nothing to answer: a pull request to look at
		s.Review = append(s.Review, row)
	}
	s.Running = b.rows(running)

	shown := slices.Concat(pinned, waiting, review, running)
	held := func(tasks ...[]*anorak_model.AgentTask) bool {
		return sel > 0 && slices.ContainsFunc(slices.Concat(tasks...), func(t *anorak_model.AgentTask) bool { return t.RepoID == pageID && t.Index == sel })
	}
	selected := func(held bool) *anorak_model.AgentTask {
		if sel <= 0 || held {
			return nil
		}
		t, err := anorak_service.GetAgentTask(ctx, page, sel)
		if err != nil || anorak_service.NodeTaskHidden(ctx.Repo.Permission, t) {
			return nil // gone meanwhile, or not the doer's to see: nothing to highlight
		}
		return t
	}

	if narrowed {
		if len(recent) > sidebarRecent {
			recent, s.MoreRecent = recent[:sidebarRecent], true
		}
		if t := selected(held(shown, recent)); t != nil {
			recent = append([]*anorak_model.AgentTask{t}, recent...)
		}
		s.Recent = b.rows(recent)
		shown = slices.Concat(shown, recent)
		if s.Links, err = sidebarLinks(ctx, page, ctx.Repo.Permission, at); err != nil {
			return nil, err
		}
	} else {
		var cut bool
		ids := make([]int64, 0, len(listed)+1)
		for _, r := range listed {
			ids = append(ids, r.Repo.ID)
		}
		if page != nil {
			ids = append(ids, page.ID)
		}
		counts, err := anorak_model.CountAgentTasksNeedingDriverByRepo(ctx, ctx.Doer.ID, ids) // the AI tab's, uncapped and with pins
		if err != nil {
			return nil, err
		}
		for id, n := range updateCounts {
			counts[id] += n
		}
		s.Repos, cut = sidebarRepoList(listed, page, ctx.Repo.Permission, counts, slices.Concat(waiting, review, running))
		s.MoreRepos = s.MoreRepos || cut
		opened := sidebarOpened(ctx)
		b.where = false
		for _, r := range s.Repos {
			open, set := opened[r.Repo.ID]
			r.Open = util.Iif(set, open, r.Repo.ID == pageID)
			if !r.Open {
				continue
			}
			if r.Links, err = sidebarLinks(ctx, r.Repo, repos.perms[r.Repo.ID], util.Iif(r.Repo.ID == pageID, at, "")); err != nil {
				return nil, err
			}
			tasks, err := readTasks(ctx, r.Repo.ID, builder.Eq{"archived": false}, sidebarRepoTasks)
			if err != nil {
				return nil, err
			}
			tasks = repos.keep(ctx, tasks, false)
			if r.Repo.ID == pageID {
				if t := selected(held(shown, tasks)); t != nil {
					tasks = append([]*anorak_model.AgentTask{t}, tasks...)
				}
			}
			r.Tasks = b.rows(tasks)
			shown = append(shown, tasks...)
		}
	}
	if err := markDeletable(ctx, repos, shown, s); err != nil {
		return nil, err
	}
	return s, nil
}

// loadPinned reads the tasks the doer pinned, in the repo (0: every repo), the latest pinned first, as many as a group
// shows; whether the doer may still see each is for the caller.
func loadPinned(ctx *context.Context, repoID int64) ([]*anorak_model.AgentTask, error) {
	var keys []taskKey
	if repoID != 0 {
		indexes, err := anorak_model.AgentTaskPins(ctx, ctx.Doer.ID, repoID)
		if err != nil {
			return nil, err
		}
		for _, index := range indexes[:min(len(indexes), sidebarGroupCap)] {
			keys = append(keys, taskKey{repoID, index})
		}
	} else {
		pins, err := anorak_model.AgentTaskPinsOf(ctx, ctx.Doer.ID, sidebarGroupCap)
		if err != nil {
			return nil, err
		}
		for _, p := range pins {
			keys = append(keys, taskKey{p.RepoID, p.TaskIndex})
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	byRepo := map[int64][]int64{}
	for _, k := range keys {
		byRepo[k.repo] = append(byRepo[k.repo], k.index)
	}
	cond := builder.NewCond()
	for repo, indexes := range byRepo {
		cond = cond.Or(builder.Eq{"repo_id": repo}.And(builder.In("`index`", indexes)))
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(cond).Find(&tasks); err != nil {
		return nil, err
	}
	byKey := make(map[taskKey]*anorak_model.AgentTask, len(tasks))
	for _, t := range tasks {
		byKey[keyOf(t)] = t
	}
	pinned := make([]*anorak_model.AgentTask, 0, len(keys))
	for _, k := range keys { // in pin order
		if t := byKey[k]; t != nil {
			pinned = append(pinned, t)
		}
	}
	return pinned, nil
}

// readyToReview are the idle tasks with a pull request that Home lists as Ready to review: its open pull request the
// doer may read.
func readyToReview(ctx *context.Context, repos *sidebarRepos, idle []*anorak_model.AgentTask, now time.Time) []*anorak_model.AgentTask {
	pullRepos := map[int64]bool{}
	for _, t := range idle {
		if perm := repos.perms[t.RepoID]; perm.CanRead(unit_model.TypePullRequests) {
			pullRepos[t.RepoID] = true
		}
	}
	if len(pullRepos) == 0 {
		return nil
	}
	pulls := anorak_service.TaskPulls(ctx, idle, ctx.Doer.ID, repos.byID, pullRepos)
	return slices.DeleteFunc(idle, func(t *anorak_model.AgentTask) bool {
		return pulls[t.ID] == nil || !anorak_service.ReadyToReview(t, ctx.Doer.ID, true, now)
	})
}

// sidebarRepoList is Home's repos sorted by the sidebar's counts and their open tasks' latest change, with the page's
// repo, if any, always among them.
func sidebarRepoList(listed []*anorak_service.HomeRepo, page *repo_model.Repository, perm access_model.Permission, needsYou map[int64]int, open []*anorak_model.AgentTask) ([]*SidebarRepo, bool) {
	if page != nil && !slices.ContainsFunc(listed, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == page.ID }) {
		listed = append(listed, &anorak_service.HomeRepo{Repo: page, Perm: perm})
	}
	byID := make(map[int64]*anorak_service.HomeRepo, len(listed))
	updated := map[int64]timeutil.TimeStamp{}
	for _, r := range listed {
		r.NeedsYou, r.Running = needsYou[r.Repo.ID], 0
		byID[r.Repo.ID], updated[r.Repo.ID] = r, r.Repo.UpdatedUnix
	}
	for _, t := range open {
		if r := byID[t.RepoID]; r != nil {
			if t.Status == agent.StatusQueued || t.Status == agent.StatusRunning {
				r.Running++
			}
			updated[t.RepoID] = max(updated[t.RepoID], t.UpdatedUnix)
		}
	}
	sorted, cut := anorak_service.SortHomeRepos(listed, updated)
	if page != nil && !slices.ContainsFunc(sorted, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == page.ID }) {
		sorted = append(sorted, byID[page.ID])
	}
	out := make([]*SidebarRepo, len(sorted))
	for i, r := range sorted {
		out[i] = &SidebarRepo{Repo: r.Repo, NeedsYou: r.NeedsYou}
	}
	return out, cut
}

// sidebarLinks are the parts of the repo the doer may open, as its header's tabs and the AI pages show them; at is the
// one the page is, if any.
func sidebarLinks(ctx *context.Context, repo *repo_model.Repository, perm access_model.Permission, at string) ([]SidebarLink, error) {
	var links []SidebarLink
	add := func(key, text, icon, path string) {
		links = append(links, SidebarLink{Key: key, Text: text, Icon: icon, Link: repo.Link() + path, Active: key == at})
	}
	code := perm.CanRead(unit_model.TypeCode)
	if code {
		add("code", "repo.code", "octicon-code", util.Iif(repo.IsEmpty, "", "/src/branch/"+util.PathEscapeSegments(repo.DefaultBranch)))
	}
	if perm.CanRead(unit_model.TypeIssues) {
		add("issues", "repo.issues", "octicon-issue-opened", "/issues")
	}
	if repo.CanEnablePulls() && perm.CanRead(unit_model.TypePullRequests) {
		add("pulls", "agents.sidebar.pulls", "octicon-git-pull-request", "/pulls")
	}
	if runs := perm.CanRead(unit_model.TypeActions); setting.Actions.Enabled && repo.UnitEnabled(ctx, unit_model.TypeActions) && (code || runs) {
		add("pipelines", "repo.pipelines", "octicon-workflow", util.Iif(code, "/pipelines", "/pipelines/runs"))
	}
	if code {
		add("drive", "repo.docs", "octicon-file-directory", "/drive")
	}
	if anorak_service.CanReadAgents(ctx, perm) {
		owner, err := anorak_service.HasMemory(ctx, ctx.Doer)
		if err != nil {
			return nil, err
		}
		if owner {
			add("memory", "agents.memory.title", "octicon-book", "/agents/memory")
		}
	}
	saves, err := anorak_model.HasVisibleAgentSave(ctx, repo.ID, ctx.Doer.ID, perm.IsAdmin(), code)
	if err != nil {
		return nil, err
	}
	if saves {
		add("saved", "agents.saved.title", "octicon-archive", "/agents/saved")
	}
	add("shell", "agents.terminal.title", "octicon-terminal", "/agents/shell")
	return links, nil
}

// markDeletable marks the rows the doer may delete now, by each repo's permission.
func markDeletable(ctx *context.Context, repos *sidebarRepos, shown []*anorak_model.AgentTask, s *Sidebar) error {
	byRepo := map[int64][]*anorak_model.AgentTask{}
	for _, t := range shown {
		byRepo[t.RepoID] = append(byRepo[t.RepoID], t)
	}
	deletable := map[taskKey]bool{}
	for repoID, tasks := range byRepo {
		ok, err := anorak_service.AgentTasksDeletable(ctx, ctx.Doer, repos.perms[repoID], repos.byID[repoID], tasks)
		if err != nil {
			return err
		}
		for index, on := range ok {
			deletable[taskKey{repoID, index}] = on
		}
	}
	groups := [][]SidebarRow{s.Pinned, s.NeedsYou, s.Review, s.Running, s.Recent}
	for _, r := range s.Repos {
		groups = append(groups, r.Tasks)
	}
	for _, rows := range groups {
		for i := range rows {
			rows[i].Delete = deletable[taskKey{rows[i].RepoID, rows[i].Index}]
		}
	}
	return nil
}

// LoadSidebarMatches reads the doer's tasks whose title holds q, of every repo or the page's when narrowed, the latest
// changed first, those listed already too: the page leaves those out.
func LoadSidebarMatches(ctx *context.Context, q string, narrowed bool) ([]SidebarRow, error) {
	var only int64
	if narrowed {
		only = ctx.Repo.Repository.ID
	}
	repos := newSidebarRepos()
	if ctx.Repo.Repository != nil {
		repos.add(ctx.Repo.Repository, ctx.Repo.Permission, true)
	}
	tasks, err := readTasks(ctx, only, anorak_service.TitleHolds(q), sidebarMatches)
	if err != nil {
		return nil, err
	}
	if err := repos.load(ctx, nil, tasks); err != nil {
		return nil, err
	}
	tasks = repos.keep(ctx, tasks, false)
	b := sidebarBuilder{locale: ctx.Locale, now: time.Now(), doerID: ctx.Doer.ID, repos: repos, where: !narrowed}
	rows := b.rows(tasks)
	s := &Sidebar{Recent: rows}
	if err := markDeletable(ctx, repos, tasks, s); err != nil {
		return nil, err
	}
	return rows, nil
}

// sidebarBuilder makes the sidebar's rows.
type sidebarBuilder struct {
	locale translation.Locale
	now    time.Time
	doerID int64
	page   int64 // the page's repo, whose task sel is
	sel    int64
	repos  *sidebarRepos
	where  bool // the rows name their repo
}

func (b *sidebarBuilder) rows(tasks []*anorak_model.AgentTask) []SidebarRow {
	out := make([]SidebarRow, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, b.row(t))
	}
	return out
}

func (b *sidebarBuilder) row(t *anorak_model.AgentTask) SidebarRow {
	repo := b.repos.byID[t.RepoID]
	row := SidebarRow{
		Index: t.Index, RepoID: t.RepoID, Link: repo.Link(), Title: t.Title, Selected: t.RepoID == b.page && t.Index == b.sel,
		Rename: t.DriverID == b.doerID && t.NodeRunID == 0 && b.repos.runs[t.RepoID], Pipeline: t.NodeRunID != 0, Branch: t.Branch,
		Age: shortAge(b.locale, b.now.Sub(t.UpdatedUnix.AsTime())),
	}
	if b.where {
		row.Where = repo.FullName()
		if repo.OwnerID == b.doerID {
			row.Where = repo.Name
		}
	}
	row.Close, row.Archive = row.Rename && t.Status != agent.StatusDone, row.Rename && !t.Archived
	status := DisplayStatus(t)
	switch status {
	case agent.StatusNeedsYou, agent.StatusPlanReady, agent.StatusIdle:
		row.Dot = "yellow"
	case agent.StatusFailed:
		row.Dot = "red"
	case agent.StatusQueued, agent.StatusRunning:
		row.Dot = "blue"
	case agent.StatusDone:
		row.Dot = "green"
		if t.Archived {
			row.Dot = "grey"
		}
	default:
		row.Dot = "grey"
	}
	switch status {
	case agent.StatusPlanReady:
		row.Reason = b.locale.TrString("agents.sidebar.tag_plan")
	case agent.StatusNeedsYou:
		row.Reason = b.locale.TrString("agents.sidebar.tag_approval")
	case agent.StatusIdle:
		row.Reason = b.locale.TrString("agents.sidebar.tag_your_turn")
	case agent.StatusFailed:
		row.Reason = b.locale.TrString("agents.sidebar.tag_failed")
	}
	return row
}

// shortAge is an age as the sidebar's narrow column fits it: 2m, 5h, 3d, 1y.
func shortAge(locale translation.Locale, d time.Duration) string {
	switch {
	case d < time.Minute:
		return locale.TrString("agents.sidebar.age_now")
	case d < time.Hour:
		return locale.TrString("agents.sidebar.age_minutes", int(d/time.Minute))
	case d < 24*time.Hour:
		return locale.TrString("agents.sidebar.age_hours", int(d/time.Hour))
	case d < 365*24*time.Hour:
		return locale.TrString("agents.sidebar.age_days", int(d/(24*time.Hour)))
	}
	return locale.TrString("agents.sidebar.age_years", int(d/(365*24*time.Hour)))
}
