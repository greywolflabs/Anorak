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
	sidebarGroupCap   = 50 // waiting and running tasks all show: a person has far fewer
	sidebarRepoTasks  = 5
	sidebarMatches    = 20
	sidebarOpenKept   = 20 // repos whose opened or closed state the session remembers
	sidebarOthers     = 10 // repos listed for their saved work or memory alone
	sidebarOthersRead = 50

	sessionSidebarOpen   = "anorak_sidebar_open"   // "id:1,id:0", the repos opened or closed by hand, the latest first
	sessionSidebarFolded = "anorak_sidebar_folded" // "needs,repos", the sections folded by hand
)

var sidebarRunning = []agent.Status{agent.StatusQueued, agent.StatusRunning}

// SidebarRow is a task as the AI workspace's sidebar lists it.
type SidebarRow struct {
	Index    int64
	RepoID   int64
	Link     string // its repo's
	Where    string // its repo's name, on the rows atop every repo's list
	Bare     bool   // atop the list of the one repo focused: its name left out
	Title    string
	Dot      string // the status dot's colour, or done for the tick
	Age      string
	Reason   string // what a waiting task waits for
	Line     string // the agent's last line, which the row's hover text gives after Reason
	Waits    bool   // a pin that waits for the doer, which says why in words
	PR       int64  // its open pull request, on a Ready to review row
	Selected bool
	Rename   bool  // the doer drives it and may run the repo's agents
	Pipeline bool  // a pipeline run's node task
	Delete   bool  // the doer may delete it now, from its menu
	Close    bool  // the doer may complete it from its menu: an open task of theirs
	Archive  bool  // the doer may archive it from its menu: a task of theirs not archived yet
	Stop     bool  // the doer may stop it from its menu: it runs, and they drive it or administer the repo
	Fix      int64 // its pull request whose checks failed, which its menu asks the agent to fix: the doer drives it
	Head     int64 // its latest event, which a message from the menu answers
	Pinned   bool
	Pin      int64 // its pin's ID, in Pinned: what the doer drags there
	Unread   bool  // a task of the doer's with activity they haven't seen, unless the page shows it
	Branch   string
	Mark     anorak_model.AgentRepoMark // its repo's colour and icon, as the doer picked them
	// SubAgentsRunning is how many sub-agents its running turn has working now
	SubAgentsRunning int
}

// Tip is the row's hover text: what it waits for, then the agent's last line.
func (r SidebarRow) Tip() string {
	if r.Reason != "" && r.Line != "" {
		return r.Reason + " · " + r.Line
	}
	return r.Reason + r.Line
}

// SidebarUpdate is a shared pipeline update in Needs you: an Ask me offer the doer is asked about.
type SidebarUpdate struct {
	Title, Where, Link string
	Bare               bool   // of the one repo focused: Where without its name
	Dismiss            string // its Not now, from its menu
	RepoID             int64
	Mark               anorak_model.AgentRepoMark
}

// SidebarLink is one of a repo's parts its sidebar row opens.
type SidebarLink struct {
	Key     string // the page it opens, as Sidebar.At names it
	Text    string // locale key
	Icon    string
	Link    string
	Active  bool
	Shipped bool // one of the links every repo shows until its "+" changes them
}

// SidebarRepo is a repo under the sidebar's Repositories or a project under its Projects, with what it shows opened.
type SidebarRepo struct {
	Repo     *repo_model.Repository
	Project  bool
	Name     string // the repo's without its owner, or the project's
	NeedsYou int
	Open     bool
	Forced   bool   // opened by Home's ?repo=, whatever the session remembers
	NewLink  string // Home's prompt box set to it, where the doer may run its agents
	CanFocus bool   // the list holds it by itself, so SetFocus takes it: its row's menu offers that
	NoTasks  bool   // the one focused, opened, with no task of the doer's
	Unread   bool   // closed, and holds a task of the doer's with activity they haven't seen
	Mark     anorak_model.AgentRepoMark
	Links    []SidebarLink
	Tasks    []SidebarRow
}

// SidebarSection is one of the sidebar's sections, which the doer drags by its title.
type SidebarSection struct {
	ID     string // as the saved layout names it
	Title  string // locale key
	Empty  bool   // listed in Customize alone, to give it a place
	Folded bool   // only its title shows
	Count  int    // its tasks, beside a folded title; Needs you has its own count
}

// Sidebar is the AI workspace's sidebar: the tasks the doer pinned, their tasks waiting for them, those with a pull
// request to review and those running, of every repo, then their projects and repos, in the order the doer put them.
type Sidebar struct {
	Sections                 []SidebarSection
	OwnLayout                bool   // the doer moved something in the list
	Base                     string // where its own routes hang off: the page's repo, or /user on Home
	NewLink                  string
	At                       string // the repo page the sidebar sits on, as its link is keyed
	Pinned, NeedsYou, Review []SidebarRow
	Updates                  []SidebarUpdate // above NeedsYou's tasks
	NeedsYouCount            int             // NeedsYou with the pins that wait for the doer and the updates, as Home counts them
	Running                  []SidebarRow
	Projects                 []*SidebarRepo
	MoreProjects             bool
	NewProject               bool // the doer may make one
	Repos                    []*SidebarRepo
	OwnOrder                 bool // Repos are in the order the doer dragged them into
	MoreRepos, Migrations    bool
	Pick                     string // the repo Home was asked to pick, which its refreshes name again
	PickOpened               bool
	Beside                   string  // the repo whose ordinary page the list is beside, which its refreshes name again
	Focus                    []int64 // the projects and repos the list narrows to (FocusOf), none for all
	Elsewhere                int     // what needs the doer outside the focus, of the whole count this read made
	listed                   []int64 // Projects and Repos past the page's and the pick, before the extra ones
}

// Focused is the group of the first focused project or repo, which the focus button wears; nil with no focus.
func (s *Sidebar) Focused() *SidebarRepo {
	if len(s.Focus) == 0 {
		return nil
	}
	for _, r := range slices.Concat(s.Projects, s.Repos) {
		if r.Repo.ID == s.Focus[0] {
			return r
		}
	}
	return nil
}

// FocusName names the focused projects and repos, in the order they were picked.
func (s *Sidebar) FocusName() string {
	var names []string
	for _, id := range s.Focus {
		for _, r := range slices.Concat(s.Projects, s.Repos) {
			if r.Repo.ID == id {
				names = append(names, r.Name)
				break
			}
		}
	}
	return strings.Join(names, ", ")
}

// FocusIDs is the focus as the rows' root names it.
func (s *Sidebar) FocusIDs() string {
	ids := make([]string, len(s.Focus))
	for i, id := range s.Focus {
		ids[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(ids, ",")
}

// SidebarPick is the repo Home was asked to pick (?repo=): always among the sidebar's repos, and shown opened
// whatever the session remembers while Opened, which lasts until its group is opened or closed by hand.
type SidebarPick struct {
	Repo   *anorak_service.HomeRepo
	Opened bool
	Beside bool // an ordinary page of the repo instead: opened unless closed by hand, at marks its link, New task starts on it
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

// SetSidebarFolded remembers the section folded or opened in the doer's list; false for a section there is none of.
func SetSidebarFolded(ctx *context.Context, id string, folded bool) (bool, error) {
	if !slices.Contains(anorak_service.AgentLayoutSections, id) {
		return false, nil
	}
	s, _ := ctx.Session.Get(sessionSidebarFolded).(string)
	ids := slices.DeleteFunc(strings.Split(s, ","), func(item string) bool {
		return item == id || !slices.Contains(anorak_service.AgentLayoutSections, item)
	})
	if folded {
		ids = append(ids, id)
	}
	return true, ctx.Session.Set(sessionSidebarFolded, strings.Join(ids, ","))
}

// SetSidebarOpen remembers the repo opened or closed in the doer's list.
func SetSidebarOpen(ctx *context.Context, repoID int64, open bool) error {
	s, _ := ctx.Session.Get(sessionSidebarOpen).(string)
	id := strconv.FormatInt(repoID, 10)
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

// ids are the repos read, those gone left out.
func (r *sidebarRepos) ids() []int64 {
	ids := make([]int64, 0, len(r.byID))
	for id, repo := range r.byID {
		if repo != nil {
			ids = append(ids, id)
		}
	}
	return ids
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
		if repos[id] == nil {
			r.byID[id] = nil // gone: its rows are left out
			continue
		}
		if err := r.addRead(ctx, repos[id]); err != nil {
			return err
		}
	}
	return nil
}

// addRead adds the repo with the doer's permission in it.
func (r *sidebarRepos) addRead(ctx *context.Context, repo *repo_model.Repository) error {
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
	return nil
}

// shows reports whether the doer sees the task in the sidebar: their own where they may run agents, a pin where they
// may read its tasks, never a node task they may not see.
func (r *sidebarRepos) shows(ctx *context.Context, t *anorak_model.AgentTask, pin bool) bool {
	if r.byID[t.RepoID] == nil {
		return false
	}
	perm := r.perms[t.RepoID]
	if anorak_service.TaskHidden(perm, t) {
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

// LoadSidebar reads the doer's sidebar for the page's repo with sel, the task the page shows, highlighted, and at, the
// repo page it sits on, whose link it marks. Home has no repo: no task open, and pick, if any, the repo it was asked
// to pick. With a focus in this browser it lists only the focus's tasks, its projects and repos and the page's repo.
func LoadSidebar(ctx *context.Context, sel int64, at string, pick *SidebarPick) (*Sidebar, error) {
	focus, err := FocusOf(ctx)
	if err != nil {
		return nil, err
	}
	return loadSidebar(ctx, ctx.Repo.Repository, ctx.Repo.Permission, sel, at, pick, focus)
}

// loadSidebar reads it for page, a repo whose agents the doer may run by perm, on one of its AI pages, or for none
func loadSidebar(ctx *context.Context, page *repo_model.Repository, perm access_model.Permission, sel int64, at string, pick *SidebarPick, focus []*anorak_service.HomeRepo) (*Sidebar, error) {
	s := &Sidebar{At: at, Migrations: !setting.Repository.DisableMigrations}
	repos := newSidebarRepos()
	var pageID int64
	var openID int64                  // the repo that is open until closed by hand, and whose link at marks
	var pageHidden bool               // the lists hold no hidden repo, the page's own row can be one
	var also *anorak_service.HomeRepo // the repo that's listed whatever its place among the doer's
	var err error
	for _, r := range focus {
		s.Focus = append(s.Focus, r.Repo.ID)
	}
	focused := func(repoID int64) bool { return len(focus) == 0 || slices.Contains(s.Focus, repoID) }
	scoped := func(cond builder.Cond) builder.Cond { // narrowed in the read, before any cap
		if len(focus) == 0 {
			return cond
		}
		return cond.And(builder.In("repo_id", s.Focus))
	}
	if page == nil {
		s.Base, s.NewLink = setting.AppSubURL+"/user", setting.AppSubURL+"/"
		sel = 0
		if pick != nil && !focused(pick.Repo.Repo.ID) { // a refresh's: opening Home for it ended the focus
			pick = nil
		}
		if pick != nil {
			also = pick.Repo
			repos.add(also.Repo, also.Perm, true)
		}
		switch {
		case pick == nil:
		case pick.Beside:
			s.Beside, openID = also.Repo.FullName(), also.Repo.ID
			if !also.Repo.IsEmpty && also.Repo.DefaultBranch != "" { // what Home's ?repo= takes
				s.NewLink = anorak_service.HomeRepoLink(also.Repo)
			}
		default:
			s.Pick, s.PickOpened = also.Repo.FullName(), pick.Opened
		}
	} else {
		pick = nil
		pageID, openID = page.ID, page.ID
		s.Base, s.NewLink = page.Link(), anorak_service.HomeRepoLink(page)
		repos.add(page, perm, true) // the page shows the workspace only to whom may run its agents
		also = &anorak_service.HomeRepo{Repo: page, Perm: perm}
		if also.Project, err = anorak_model.IsProject(ctx, pageID); err != nil {
			return nil, err
		}
		if pageHidden, err = repo_model.IsHiddenRepo(ctx, pageID); err != nil {
			return nil, err
		}
	}
	if s.NewProject, err = anorak_service.CanMakeProjects(ctx, ctx.Doer); err != nil {
		return nil, err
	}
	keepCount := anorak_service.NeedsYouRead(ctx.Doer.ID) // before the reads
	listed := &anorak_service.HomeRepoLists{}
	if len(focus) == 0 {
		if listed, err = anorak_service.AgentRepos(ctx, ctx.Doer); err != nil {
			return nil, err
		}
	}
	for _, r := range focus { // listed while focused, wherever they stand among the doer's
		if r.Project {
			listed.Projects = append(listed.Projects, r)
		} else {
			listed.Repos = append(listed.Repos, r)
		}
	}
	for _, r := range listed.All() {
		if r.Repo.ID != pageID {
			repos.add(r.Repo, r.Perm, true)
		}
	}

	layout, err := anorak_service.AgentLayoutOf(ctx, ctx.Doer.ID)
	if err != nil {
		return nil, err
	}
	pinned, pins, err := loadPinned(ctx, layout.List.Pins, s.Focus)
	if err != nil {
		return nil, err
	}
	unpinned := func(tasks []*anorak_model.AgentTask, limit int) []*anorak_model.AgentTask {
		tasks = slices.DeleteFunc(tasks, func(t *anorak_model.AgentTask) bool { return pins[keyOf(t)] != 0 })
		return tasks[:min(len(tasks), limit)]
	}
	now := time.Now()
	needs := anorak_model.NeedsDriverCond(ctx.Doer.ID, now) // Home's inbox's Needs you
	waiting, err := readTasks(ctx, 0, scoped(needs), sidebarGroupCap+len(pinned))
	if err != nil {
		return nil, err
	}
	pulls, err := readTasks(ctx, 0, scoped(builder.Eq{"status": agent.StatusIdle, "node_run_id": 0}.And(builder.Neq{"pr_index": 0}, builder.Not{needs})), sidebarGroupCap+len(pinned))
	if err != nil {
		return nil, err
	}
	running, err := readTasks(ctx, 0, scoped(builder.In("status", sidebarRunning)), sidebarGroupCap+len(pinned))
	if err != nil {
		return nil, err
	}
	needCounts, err := anorak_service.TasksNeedingByRepo(ctx, ctx.Doer.ID, 0, now)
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
	review, failing := readyToReview(ctx, repos, unpinned(repos.keep(ctx, pulls, false), sidebarGroupCap), now)

	b := sidebarBuilder{locale: ctx.Locale, now: now, doerID: ctx.Doer.ID, page: pageID, sel: sel, repos: repos, where: true, bare: len(focus) == 1, failing: failing}
	s.Pinned = b.rows(pinned)
	s.NeedsYou = b.rows(waiting)
	updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, 0)
	if err != nil {
		return nil, err
	}
	updateCounts := map[int64]int{}
	whole := len(updates) // every repo's, for the top bar, whatever the focus
	for _, u := range updates {
		updateCounts[u.Repo.ID]++
		if !focused(u.Repo.ID) {
			continue
		}
		where := ctx.Locale.TrString("agents.home.update_out", u.To.Number)
		if !b.bare {
			where = u.Repo.FullName() + " · " + where
		}
		s.Updates = append(s.Updates, SidebarUpdate{Title: u.Trigger.Name, Link: u.Link, Where: where, Bare: b.bare, RepoID: u.Repo.ID, Dismiss: u.Dismiss})
		s.NeedsYouCount++
	}
	for id, n := range needCounts {
		if repos.byID[id] != nil && repos.runs[id] { // the rows' own rule: the doer's tasks where they may run agents
			whole += n
			if focused(id) {
				s.NeedsYouCount += n
			}
		}
	}
	s.Elsewhere = whole - s.NeedsYouCount
	for i, t := range pinned {
		row := &s.Pinned[i]
		row.Pinned, row.Pin, row.Waits = true, pins[keyOf(t)], pinWaits[keyOf(t)] && repos.runs[t.RepoID] && row.Reason != ""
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
		if err != nil || anorak_service.TaskHidden(perm, t) {
			return nil // gone meanwhile, or not the doer's to see: nothing to highlight
		}
		return t
	}

	var ids []int64
	for _, r := range listed.All() {
		ids = append(ids, r.Repo.ID)
	}
	if also != nil {
		ids = append(ids, also.Repo.ID)
	}
	counts, err := anorak_model.CountAgentTasksNeedingDriverByRepo(ctx, ctx.Doer.ID, ids) // uncapped and with pins
	if err != nil {
		return nil, err
	}
	for id, n := range updateCounts {
		counts[id] += n
	}
	alsoRepo, alsoProject := also, (*anorak_service.HomeRepo)(nil)
	if also != nil && also.Project {
		alsoRepo, alsoProject = nil, also
	}
	open := slices.Concat(waiting, review, running)
	var cut bool
	s.Repos, cut = sidebarRepoList(listed.Repos, alsoRepo, counts, open)
	s.MoreRepos = listed.MoreRepos || cut
	s.Projects, cut = sidebarRepoList(listed.Projects, alsoProject, counts, open)
	s.MoreProjects = listed.MoreProjects || cut
	if also == nil { // as Home lists them asked for none: what a focus may name
		for _, r := range slices.Concat(s.Projects, s.Repos) {
			s.listed = append(s.listed, r.Repo.ID)
		}
	}
	var others []*SidebarRepo
	if len(focus) == 0 { // listed for their saved work or memory alone, no task of a focus
		if others, err = sidebarOtherRepos(ctx, repos, slices.Concat(s.Projects, s.Repos)); err != nil {
			return nil, err
		}
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, repos.ids()) // every listed repo and every row's, for names, links and marks
	if err != nil {
		return nil, err
	}
	for _, r := range others {
		if setups[r.Repo.ID].ProjectName() != "" {
			s.Projects = append(s.Projects, r)
		} else {
			s.Repos = append(s.Repos, r)
		}
	}
	folded, _ := ctx.Session.Get(sessionSidebarFolded).(string)
	s.Sections = s.sections(layout.List.Sections, strings.Split(folded, ","))
	s.OwnLayout, s.OwnOrder = layout.List.Own(), len(layout.List.Repos) > 0
	anorak_service.SortLayoutOrder(s.Repos, layout.List.Repos, func(r *SidebarRepo) int64 { return r.Repo.ID })
	opened := sidebarOpened(ctx)
	all := slices.Concat(s.Projects, s.Repos)
	b.where = false
	for _, r := range all {
		open, set := opened[r.Repo.ID]
		r.Forced = pick != nil && pick.Opened && r.Repo.ID == also.Repo.ID
		r.Open = r.Forced || util.Iif(set, open, r.Repo.ID == openID)
		setup := setups[r.Repo.ID]
		r.Mark, r.Name = setup.Mark(), cmp.Or(setup.ProjectName(), r.Repo.Name)
		r.Project = r.Mark.Project
		if repos.runs[r.Repo.ID] && !r.Repo.IsEmpty && r.Repo.DefaultBranch != "" && !(pageHidden && r.Repo.ID == pageID) { // what Home's ?repo= takes
			r.NewLink = anorak_service.HomeRepoLink(r.Repo)
		}
		if !r.Open {
			continue
		}
		runs := repos.runs[r.Repo.ID]
		parts, err := sidebarParts(ctx, r.Repo, r.Project, repos.perms[r.Repo.ID], util.Iif(r.Repo.ID == openID, at, ""), runs)
		if err != nil {
			return nil, err
		}
		r.Links = chosenLinks(parts, linkChoice(setups, r.Repo.ID))
		if !runs || !focused(r.Repo.ID) { // the doer's rows show only where they may run agents, and of the focus
			continue
		}
		limit := sidebarRepoTasks
		if len(focus) == 1 { // the one focused: its open tasks, as many as a group shows
			limit = sidebarGroupCap
		}
		tasks, err := readTasks(ctx, r.Repo.ID, builder.Eq{"archived": false}, limit)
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
		r.NoTasks = len(focus) == 1 && len(tasks) == 0
		shown = append(shown, tasks...)
	}
	groups := [][]SidebarRow{s.Pinned, s.NeedsYou, s.Review, s.Running}
	for _, r := range all {
		groups = append(groups, r.Tasks)
	}
	if err := markDeletable(ctx, repos, shown, groups...); err != nil {
		return nil, err
	}
	if err := markUnread(ctx, repos, shown, all, taskKey{pageID, sel}, groups...); err != nil {
		return nil, err
	}
	fillMarks(setups, groups...)
	for i := range s.Updates {
		s.Updates[i].Mark = setups[s.Updates[i].RepoID].Mark()
	}
	keepCount(whole)
	return s, nil
}

// sections are the sidebar's sections in the doer's order, those with nothing to show marked empty. Projects isn't one
// for somebody who has none and may not make one.
func (s *Sidebar) sections(order, folded []string) []SidebarSection {
	titles := map[string]string{
		"pinned": "agents.sidebar.pinned", "needs": "agents.sidebar.needs_you", "review": "agents.sidebar.review",
		"running": "agents.sidebar.running", "projects": "agents.project.projects", "repos": "agents.sidebar.repos",
	}
	empty := map[string]bool{
		"pinned": len(s.Pinned) == 0, "needs": s.NeedsYouCount == 0, "review": len(s.Review) == 0, "running": len(s.Running) == 0,
		"repos": len(s.Focus) > 0 && len(s.Repos) == 0, // Projects stays for its "+ New project"
	} // a focus leaves out what it holds none of
	counts := map[string]int{"pinned": len(s.Pinned), "review": len(s.Review), "running": len(s.Running)}
	out := make([]SidebarSection, 0, len(order))
	for _, id := range order {
		if id != "projects" || len(s.Projects) > 0 || s.NewProject {
			out = append(out, SidebarSection{ID: id, Title: titles[id], Empty: empty[id], Folded: slices.Contains(folded, id), Count: counts[id]})
		}
	}
	return out
}

// loadPinned reads the tasks the doer pinned and their pins' IDs, as many of the latest pinned as a group shows, in the
// saved order with the ones it lacks on top, the latest pinned first; whether the doer may still see each is for the
// caller.
func loadPinned(ctx *context.Context, saved, repoIDs []int64) ([]*anorak_model.AgentTask, map[taskKey]int64, error) {
	pins, err := anorak_model.AgentTaskPinsOf(ctx, ctx.Doer.ID, sidebarGroupCap, repoIDs...)
	if err != nil {
		return nil, nil, err
	}
	anorak_service.SortLayoutOrder(pins, saved, func(p *anorak_model.AgentTaskPin) int64 { return p.ID })
	keys := make([]taskKey, 0, len(pins))
	ids := make(map[taskKey]int64, len(pins))
	for _, p := range pins {
		key := taskKey{p.RepoID, p.TaskIndex}
		keys = append(keys, key)
		ids[key] = p.ID
	}
	if len(keys) == 0 {
		return nil, nil, nil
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
		return nil, nil, err
	}
	byKey := make(map[taskKey]*anorak_model.AgentTask, len(tasks))
	for _, t := range tasks {
		byKey[keyOf(t)] = t
	}
	pinned := make([]*anorak_model.AgentTask, 0, len(keys))
	for _, k := range keys {
		if t := byKey[k]; t != nil {
			pinned = append(pinned, t)
		}
	}
	return pinned, ids, nil
}

// readyToReview are the idle tasks with a pull request that the task list shows as Ready to review: its open pull
// request the doer may read; failing are those whose checks failed, by task ID.
func readyToReview(ctx *context.Context, repos *sidebarRepos, idle []*anorak_model.AgentTask, now time.Time) (review []*anorak_model.AgentTask, failing map[int64]bool) {
	pullRepos := map[int64]bool{}
	for _, t := range idle {
		if perm := repos.perms[t.RepoID]; perm.CanRead(unit_model.TypePullRequests) {
			pullRepos[t.RepoID] = true
		}
	}
	if len(pullRepos) == 0 {
		return nil, nil
	}
	pulls := anorak_service.TaskPulls(ctx, idle, ctx.Doer.ID, repos.byID, pullRepos)
	failing = map[int64]bool{}
	for id, p := range pulls {
		failing[id] = p.Checks == "failure" || p.Checks == "error"
	}
	return slices.DeleteFunc(idle, func(t *anorak_model.AgentTask) bool {
		return pulls[t.ID] == nil || !anorak_service.ReadyToReview(t, ctx.Doer.ID, true, now)
	}), failing
}

// sidebarRepoList is Home's repos, or its projects, sorted by the sidebar's counts and their open tasks' latest change,
// with the page's repo, if any, always among them.
func sidebarRepoList(listed []*anorak_service.HomeRepo, page *anorak_service.HomeRepo, needsYou map[int64]int, open []*anorak_model.AgentTask) ([]*SidebarRepo, bool) {
	isPage := func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == page.Repo.ID }
	pageOwn := page == nil || slices.ContainsFunc(listed, isPage)
	if !pageOwn {
		listed = append(listed, page)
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
	own := len(sorted) // past these comes the page's, listed whatever its place
	if page != nil && !slices.ContainsFunc(sorted, isPage) {
		sorted = append(sorted, byID[page.Repo.ID])
	}
	out := make([]*SidebarRepo, len(sorted))
	for i, r := range sorted {
		out[i] = &SidebarRepo{Repo: r.Repo, NeedsYou: r.NeedsYou, CanFocus: i < own && (pageOwn || !isPage(r))}
	}
	return out, cut
}

// sidebarParts are the parts of the repo the doer may open, as its header's tabs and the AI pages show them, in the
// order the sidebar lists them: today's eight, then those a person may add from the repo's "+"; at is the one the page
// is, if any, and runs whether the doer may run its agents, which its terminal needs. A project has projectLinks alone.
func sidebarParts(ctx *context.Context, repo *repo_model.Repository, project bool, perm access_model.Permission, at string, runs bool) ([]SidebarLink, error) {
	var links []SidebarLink
	add := func(key, text, icon, path string) {
		if project && !slices.Contains(projectLinks, key) {
			return
		}
		links = append(links, SidebarLink{Key: key, Text: text, Icon: icon, Link: repo.Link() + path, Active: key == at, Shipped: slices.Contains(shippedLinks, key)})
	}
	code := perm.CanRead(unit_model.TypeCode)
	if code {
		text, icon := "repo.code", "octicon-code"
		if project {
			text, icon = "agents.project.files", "octicon-file"
		}
		add("code", text, icon, util.Iif(repo.IsEmpty || project, "", "/src/branch/"+util.PathEscapeSegments(repo.DefaultBranch))) // a project's own page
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
	if ctx.IsSigned && anorak_service.CanReadAgents(ctx, perm) { // the repo's shared note, and the doer's own
		add("memory", "agents.memory.title", "octicon-book", "/agents/memory")
	}
	saves, err := anorak_model.HasVisibleAgentSave(ctx, repo.ID, ctx.Doer.ID, perm.IsAdmin(), code)
	if err != nil {
		return nil, err
	}
	if saves {
		add("saved", "agents.saved.title", "octicon-archive", "/agents/saved")
	}
	if runs {
		add("shell", "agents.terminal.title", "octicon-terminal", "/agents/shell")
	}
	if projectsOpen(ctx, repo, perm) {
		add("projects", "repo.projects", "octicon-project", "/projects")
	}
	if perm.CanRead(unit_model.TypeReleases) && !repo.IsEmpty {
		add("releases", "repo.releases", "octicon-tag", "/releases")
	}
	if setting.Packages.Enabled && perm.CanRead(unit_model.TypePackages) {
		add("packages", "packages.title", "octicon-package", "/packages")
	}
	if perm.CanReadAny(unit_model.TypePullRequests, unit_model.TypeIssues, unit_model.TypeReleases, unit_model.TypeCode) && !repo.IsEmpty {
		add("activity", "repo.activity", "octicon-pulse", "/activity")
	}
	if perm.CanRead(unit_model.TypeWiki) {
		add("wiki", "repo.wiki", "octicon-book", "/wiki")
	}
	if perm.IsAdmin() {
		add("settings", "repo.settings", "octicon-tools", "/settings")
	}
	return links, nil
}

// projectsOpen reports whether the repo's Projects tab shows, as its header decides it.
func projectsOpen(ctx *context.Context, repo *repo_model.Repository, perm access_model.Permission) bool {
	return !unit_model.TypeProjects.UnitGlobalDisabled() && perm.CanRead(unit_model.TypeProjects) &&
		repo.MustGetUnit(ctx, unit_model.TypeProjects).ProjectsConfig().IsProjectsAllowed(repo_model.ProjectsModeRepo)
}

// sidebarOtherRepos are the repos past listed where the doer has saved work or a memory note but may not run agents any
// more (archived, agents switched off, write access lost), whose group is the way left to those
//: the latest changed first, read in one query.
func sidebarOtherRepos(ctx *context.Context, repos *sidebarRepos, listed []*SidebarRepo) ([]*SidebarRepo, error) {
	saved, err := anorak_model.AgentSaveRepoIDs(ctx, ctx.Doer.ID)
	if err != nil {
		return nil, err
	}
	noted, err := anorak_service.MemoryRepoIDs(ctx, ctx.Doer)
	if err != nil {
		return nil, err
	}
	ids := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(slices.Concat(saved, noted)))), func(id int64) bool {
		return slices.ContainsFunc(listed, func(r *SidebarRepo) bool { return r.Repo.ID == id })
	})
	if len(ids) == 0 {
		return nil, nil
	}
	var found []*repo_model.Repository
	if err := db.GetEngine(ctx).Where(builder.In("`repository`.id", ids).And(repo_model.NotHiddenRepoCond())).
		OrderBy("`repository`.updated_unix DESC, `repository`.id DESC").Limit(sidebarOthersRead).Find(&found); err != nil {
		return nil, err
	}
	var others []*SidebarRepo
	for _, repo := range found {
		if len(others) == sidebarOthers {
			break
		}
		if repos.byID[repo.ID] == nil {
			if err := repos.addRead(ctx, repo); err != nil {
				return nil, err
			}
		}
		if repos.runs[repo.ID] || !anorak_service.CanReadAgents(ctx, repos.perms[repo.ID]) {
			continue // a runnable one past the list stays out, as it would without saves; saves and memory need the code read
		}
		others = append(others, &SidebarRepo{Repo: repos.byID[repo.ID]})
	}
	return others, nil
}

// markDeletable marks the rows the doer may delete now, by each repo's permission.
func markDeletable(ctx *context.Context, repos *sidebarRepos, shown []*anorak_model.AgentTask, groups ...[]SidebarRow) error {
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
	for _, rows := range groups {
		for i := range rows {
			rows[i].Delete = deletable[taskKey{rows[i].RepoID, rows[i].Index}]
		}
	}
	return nil
}

// markUnread marks the rows of tasks with activity the doer hasn't seen, and the closed repos that hold one, all but
// the task open on the page.
func markUnread(ctx *context.Context, repos *sidebarRepos, shown []*anorak_model.AgentTask, listed []*SidebarRepo, open taskKey, groups ...[]SidebarRow) error {
	unread, err := anorak_model.AgentTasksUnread(ctx, ctx.Doer.ID, shown)
	if err != nil {
		return err
	}
	keys := map[taskKey]bool{}
	for _, t := range shown {
		keys[keyOf(t)] = unread[t.ID]
	}
	for _, rows := range groups {
		for i := range rows {
			rows[i].Unread = keys[taskKey{rows[i].RepoID, rows[i].Index}] && !rows[i].Selected
		}
	}
	var closed []int64
	for _, r := range listed {
		if !r.Open && repos.runs[r.Repo.ID] { // an open repo shows its rows instead
			closed = append(closed, r.Repo.ID)
		}
	}
	has, err := anorak_model.UnreadAgentRepos(ctx, ctx.Doer.ID, closed, open.repo, open.index)
	for _, r := range listed {
		r.Unread = has[r.Repo.ID]
	}
	return err
}

// LoadSidebarMatches reads the doer's tasks of every repo whose title holds q, the latest changed first, those listed
// already too: the page leaves those out.
func LoadSidebarMatches(ctx *context.Context, q string) ([]SidebarRow, error) {
	repos := newSidebarRepos()
	if ctx.Repo.Repository != nil {
		repos.add(ctx.Repo.Repository, ctx.Repo.Permission, true)
	}
	tasks, err := readTasks(ctx, 0, anorak_service.TitleHolds(q), sidebarMatches)
	if err != nil {
		return nil, err
	}
	if err := repos.load(ctx, nil, tasks); err != nil {
		return nil, err
	}
	tasks = repos.keep(ctx, tasks, false)
	b := sidebarBuilder{locale: ctx.Locale, now: time.Now(), doerID: ctx.Doer.ID, repos: repos, where: true}
	rows := b.rows(tasks)
	if err := markDeletable(ctx, repos, tasks, rows); err != nil {
		return nil, err
	}
	if err := markUnread(ctx, repos, tasks, nil, taskKey{}, rows); err != nil {
		return nil, err
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, repos.ids())
	if err != nil {
		return nil, err
	}
	fillMarks(setups, rows)
	return rows, nil
}

// fillMarks gives the rows their repo's colour and icon, as the doer picked them, and a project's name in place of its
// address.
func fillMarks(setups map[int64]*anorak_model.AgentRepoSetup, groups ...[]SidebarRow) {
	for _, rows := range groups {
		for i := range rows {
			setup := setups[rows[i].RepoID]
			rows[i].Mark = setup.Mark()
			if rows[i].Where != "" {
				rows[i].Where = cmp.Or(setup.ProjectName(), rows[i].Where)
			}
		}
	}
}

// sidebarBuilder makes the sidebar's rows.
type sidebarBuilder struct {
	locale  translation.Locale
	now     time.Time
	doerID  int64
	page    int64 // the page's repo, whose task sel is
	sel     int64
	repos   *sidebarRepos
	where   bool           // the rows name their repo
	bare    bool           // unless it is the one focused
	failing map[int64]bool // the tasks whose pull request's checks failed, by ID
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
		Rename: t.DriverID == b.doerID && !anorak_service.ServerDriven(t) && b.repos.runs[t.RepoID], Pipeline: t.NodeRunID != 0, Branch: t.Branch, SubAgentsRunning: t.SubAgentsRunning,
		Age: shortAge(b.locale, b.now.Sub(t.UpdatedUnix.AsTime())), Line: cmp.Or(t.Headline, t.LastAgentText), Head: t.HeadSeq,
	}
	if b.where {
		row.Bare = b.bare
		row.Where = repo.FullName()
		if repo.OwnerID == b.doerID {
			row.Where = repo.Name
		}
	}
	row.Close, row.Archive = row.Rename && t.Status != agent.StatusDone, row.Rename && !t.Archived
	perm := b.repos.perms[t.RepoID]
	row.Stop = (t.Status == agent.StatusQueued || t.Status == agent.StatusRunning) && t.NodeRunID == 0 && (t.DriverID == b.doerID || perm.IsAdmin()) // as RunAgentCommand allows, also once the repo can't run agents
	if row.Rename && b.failing[t.ID] {
		row.Fix = t.PRIndex
	}
	status := DisplayStatus(t)
	switch status {
	case agent.StatusNeedsYou, agent.StatusPlanReady, agent.StatusIdle:
		row.Dot = "yellow"
	case agent.StatusFailed:
		row.Dot = "red"
	case agent.StatusQueued, agent.StatusRunning:
		row.Dot = "blue"
	case agent.StatusDone:
		row.Dot = "done"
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
	switch held := anorak_service.QueuedHeld(t); {
	case t.DriverID != b.doerID:
	case held == anorak_service.HeldQuestion, held == anorak_service.HeldReview, held == anorak_service.HeldFailed, held == anorak_service.HeldStopped, held == anorak_service.HeldStoppedOther, held == anorak_service.HeldUnsent:
		row.Reason = b.locale.TrString("agents.sidebar.tag_not_sent")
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
