// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// pipelineSite is where the builder runs: a CI repo's own Pipelines tab, or a code repo's page on a linked one. Pages
// link within the site; edits post to the CI repo's own endpoints, whose route checks the doer's rights there, so writing
// the code repo alone never edits its pipelines.
type pipelineSite struct {
	Repo *repo_model.Repository  // the CI repo
	Perm access_model.Permission // the doer's, on the CI repo
	Link string                  // the builder page
	CI   string                  // the CI repo's full name on a code repo's page, carried in every page link
	Code *repo_model.Repository  // the code repo; nil on the CI repo's own tab
	// Workflows is the site of the repo's own workflow files: Repo is the repo whose tab it is
	Workflows bool
	RefPrefix string     // "wf_" on a code repo, whose workflow ref is wf_ref_type and wf_ref
	Keep      url.Values // the page's query its links carry: on a code repo the pipeline side's ci, ref_type and ref

	forkDone bool
	forkTo   *anorak_service.ProposalFork
	forkWhy  string

	draftDone bool
	draftOf   *anorak_service.Draft
	draftErr  error

	tasksDone bool
	tasks     []*taskDraft
	tasksErr  error

	liveDone bool
	live     *liveBar
}

// fork is the doer's fork that a proposal goes through when they can't write the repo's code, nil for a writer, or why
// they can't propose at all. Looked up once per request.
func (s *pipelineSite) fork(ctx *context.Context) (*anorak_service.ProposalFork, string) {
	if s.forkDone {
		return s.forkTo, s.forkWhy
	}
	s.forkDone = true
	switch {
	case ctx.Doer == nil:
		s.forkWhy = "sign in to propose changes"
	case s.Perm.CanWrite(unit.TypeCode):
	case !s.Perm.CanRead(unit.TypeCode):
		s.forkWhy = "you can't read this repository's code"
	default:
		var err error
		if s.forkTo, s.forkWhy, err = anorak_service.ForkFor(ctx, ctx.Doer, s.Repo); err != nil {
			log.Error("ForkFor(%s): %v", s.Repo.FullName(), err)
			s.forkWhy = "the fork couldn't be looked up"
		}
	}
	return s.forkTo, s.forkWhy
}

// Query is q with ci= added on a code repo's page, and the query the site keeps, encoded.
func (s *pipelineSite) Query(q url.Values) string {
	if s.CI != "" {
		q.Set("ci", s.CI)
	}
	for k, v := range s.Keep {
		if !q.Has(k) {
			q[k] = v
		}
	}
	return q.Encode()
}

// Page is a builder page: sub "" or "/<escaped path>", with q's query.
func (s *pipelineSite) Page(sub string, q url.Values) string {
	if enc := s.Query(q); enc != "" {
		return s.Link + sub + "?" + enc
	}
	return s.Link + sub
}

// Post is one of the CI repo's own endpoints.
func (s *pipelineSite) Post(sub string) string {
	return s.Repo.Link() + "/pipelines/" + sub
}

// RefQuery is the query that pins a page's ref, ref_type first as the pages have always written it.
func (s *pipelineSite) RefQuery(refType, ref string) string {
	q := s.RefPrefix + "ref_type=" + url.QueryEscape(refType) + "&" + s.RefPrefix + "ref=" + url.QueryEscape(ref)
	if s.CI != "" {
		q = "ci=" + url.QueryEscape(s.CI) + "&" + q
	}
	if keep := s.keepWithout(s.RefPrefix+"ref_type", s.RefPrefix+"ref"); keep != "" {
		q += "&" + keep
	}
	return q
}

func (s *pipelineSite) keepWithout(keys ...string) string {
	q := url.Values{}
	for k, v := range s.Keep {
		if !slices.Contains(keys, k) {
			q[k] = v
		}
	}
	return q.Encode()
}

// RefValues is a ref as this site's links carry it.
func (s *pipelineSite) RefValues(refType, ref string) url.Values {
	q := url.Values{}
	if refType != "" {
		q.Set(s.RefPrefix+"ref_type", refType)
	}
	if ref != "" {
		q.Set(s.RefPrefix+"ref", ref)
	}
	return q
}

// FileLink is a file's page on the Files list, at a ref.
func (s *pipelineSite) FileLink(refType, ref, file string) string {
	q := s.RefValues(refType, ref)
	q.Set("file", file)
	return s.Page("", q)
}

// FilesLink is the Files list at a ref, ending in file= for a path to be appended.
func (s *pipelineSite) FilesLink(refType, ref string) string {
	return s.Page("", s.RefValues(refType, ref)) + "&file="
}

// Ref resolves the site's ref from the request: ref_type and ref, or the wf_ ones of a code repo's workflows; without
// them the default branch, where a draft from before is offered. A ref that doesn't resolve is a 404.
func (s *pipelineSite) Ref(ctx *context.Context) (anorak_service.PipelineRef, bool) {
	refType, name := ctx.FormString(s.RefPrefix+"ref_type"), ctx.FormString(s.RefPrefix+"ref")
	ref, err := anorak_service.ResolvePipelineRef(ctx, s.Repo, refType, name)
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return ref, false
	} else if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return ref, false
	}
	return ref, true
}

// setPipelineRef gives a page its ref, and the query its links carry, escaped already so an href doesn't escape it again.
func setPipelineRef(ctx *context.Context, ref anorak_service.PipelineRef) {
	site := pipelineSiteOf(ctx)
	ctx.Data["PipelineRef"] = ref
	ctx.Data["PipelineQuery"] = template.URL(site.RefQuery(ref.Type, ref.Name))
	setDraftSwitch(ctx, site, ref)
	setPipelineVersionLine(ctx, site, ref)
	setPipelineAsks(ctx, site)
	setTaskDraftLines(ctx, site, ref)
}

// setDraftSwitch marks a page on one of the doer's agent tasks' drafts with the task's name and the way back to the live
// version. Their own changes are unsaved changes on the live version, so there's nothing else to switch between.
func setDraftSwitch(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef) {
	if ref.Type != "branch" || ref.Name == site.Repo.DefaultBranch {
		return
	}
	tasks, err := site.taskDrafts(ctx)
	if err != nil {
		log.Error("task drafts of %s in %s: %v", ctx.Doer.Name, site.Repo.FullName(), err)
		return
	}
	for _, t := range tasks {
		if t.Branch == ref.Name {
			ctx.Data["PipelineTaskDraftChip"] = map[string]any{"Agent": t.Agent, "Title": t.Task.Title, "LiveLink": site.pageAt(ctx, site.Repo.DefaultBranch)}
		}
	}
}

// maxTaskDraftLines bounds the "Claude has a draft in …" lines a Pipelines page shows.
const maxTaskDraftLines = 3

// taskDraftLine says one of the doer's agent tasks has a draft here.
type taskDraftLine struct {
	Agent string
	Title string
	Link  string
}

// setTaskDraftLines lists the doer's agent tasks with a draft here, but the one the page shows.
func setTaskDraftLines(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef) {
	tasks, err := site.taskDrafts(ctx)
	if err != nil {
		log.Error("task drafts of %s in %s: %v", ctx.Doer.Name, site.Repo.FullName(), err)
		return
	}
	var lines []taskDraftLine
	for _, t := range tasks {
		if t.Draft.Count() > 0 && t.Branch != ref.Name && len(lines) < maxTaskDraftLines {
			lines = append(lines, taskDraftLine{Agent: t.Agent, Title: t.Task.Title, Link: site.pageAt(ctx, t.Branch)})
		}
	}
	ctx.Data["PipelineTaskDrafts"] = lines
}

// setPipelineVersionLine says, on a page opened on one of production's versions from History, which one it is, in place
// of the ref chip.
func setPipelineVersionLine(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef) {
	if ref.Type != "commit" || site.Workflows {
		return
	}
	v, err := anorak_service.VersionAt(ctx, site.Repo, ref.Commit)
	if errors.Is(err, util.ErrNotExist) {
		return
	} else if err != nil {
		log.Error("VersionAt(%s, %s): %v", site.Repo.FullName(), ref.Commit, err)
		return
	}
	ctx.Data["PipelineVersionLine"] = map[string]any{"Number": v.Number, "Note": v.Note, "ProductionLink": site.pageAt(ctx, site.Repo.DefaultBranch)}
}

// pipelineAsk is a line on the Pipelines page for people who can promote: someone asks to promote their draft.
type pipelineAsk struct {
	Name    string
	Changes int
	Restore string // a Restore's note
	Link    string
}

// setPipelineAsks lists, for people who can promote, the drafts others ask them to promote here.
func setPipelineAsks(ctx *context.Context, site *pipelineSite) {
	if ctx.Doer == nil || site.Workflows || !site.Perm.CanPromote() {
		return
	}
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); site.Code == nil && !isCI {
		return
	}
	asks, err := anorak_service.ListAsks(ctx, site.Repo, ctx.Doer.ID)
	if err != nil {
		log.Error("asks in %s: %v", site.Repo.FullName(), err)
		return
	}
	lines := make([]pipelineAsk, 0, len(asks))
	for _, a := range asks {
		if a.Pull != 0 { // a Restore, reviewed and merged on its pull request
			lines = append(lines, pipelineAsk{Name: a.Owner.GetDisplayName(), Restore: a.Restore, Link: site.Repo.Link() + "/pulls/" + strconv.FormatInt(a.Pull, 10)})
			continue
		}
		lines = append(lines, pipelineAsk{Name: a.Owner.GetDisplayName(), Changes: a.Changes, Link: site.pageAt(ctx, a.Branch)})
	}
	ctx.Data["PipelineAsks"] = lines
}

// refQuery is a page's ref, as its links carry it.
func refQuery(refType, ref string) url.Values {
	q := url.Values{}
	if refType != "" {
		q.Set("ref_type", refType)
	}
	if ref != "" {
		q.Set("ref", ref)
	}
	return q
}

// NodeLink is a node page's address: the file and node in the path, the ref and the trace's run in the query. A node ID
// needs no escaping; "{node}" makes the graph's link template.
func (s *pipelineSite) NodeLink(refType, ref, file, node string, run int64) string {
	q := s.RefValues(refType, ref)
	if run != 0 {
		q.Set("run", strconv.FormatInt(run, 10))
	}
	return s.Page("/"+util.PathEscapeSegments(file)+"/"+node, q)
}

// pipelineSiteOf is the request's site: the one the code repo's page resolved, else the CI repo's own.
func pipelineSiteOf(ctx *context.Context) *pipelineSite {
	if s, ok := ctx.Data["PipelineSite"].(*pipelineSite); ok {
		return s
	}
	s := &pipelineSite{Repo: ctx.Repo.Repository, Perm: ctx.Repo.Permission, Link: ctx.Repo.RepoLink + "/pipelines"}
	ctx.Data["PipelineSite"] = s
	return s
}

// workflowSiteOf is the site of the repo's own workflow files: the repo whose tab it is. On a pipeline repo they share the
// pipeline files' ref; on a code repo they have their own, and links keep the pipeline side's query.
func workflowSiteOf(ctx *context.Context) *pipelineSite {
	s := &pipelineSite{Repo: ctx.Repo.Repository, Perm: ctx.Repo.Permission, Link: ctx.Repo.RepoLink + "/pipelines", Workflows: true}
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		s.RefPrefix, s.Keep = "wf_", url.Values{}
		for _, k := range []string{"ci", "ref_type", "ref"} {
			if v := ctx.FormString(k); v != "" {
				s.Keep.Set(k, v)
			}
		}
	}
	return s
}

// codeLink is a pipeline repository linked to the code repo whose tab it is, with the doer's permission there.
type codeLink struct {
	Repo *repo_model.Repository
	Perm access_model.Permission
}

// codeLinks are the code repo's linked pipeline repos as its tab shows them, read once per request
// (linked until it becomes a normal repository), then the others by name; those the doer can't read apart.
func codeLinks(ctx *context.Context) (readable []codeLink, unreadable []*repo_model.Repository, err error) {
	type both struct {
		readable   []codeLink
		unreadable []*repo_model.Repository
	}
	if b, ok := ctx.Data["codeLinks"].(*both); ok {
		return b.readable, b.unreadable, nil
	}
	code := ctx.Repo.Repository
	links, err := anorak_model.ListCILinks(ctx, code.ID)
	if err != nil {
		return nil, nil, err
	}
	b := &both{}
	for _, r := range links {
		perm, err := access_model.GetDoerRepoPermission(ctx, r, ctx.Doer)
		if err != nil {
			return nil, nil, err
		}
		if !perm.CanRead(unit.TypeCode) {
			b.unreadable = append(b.unreadable, r)
			continue
		}
		if err := r.LoadOwner(ctx); err != nil {
			return nil, nil, err
		}
		b.readable = append(b.readable, codeLink{Repo: r, Perm: perm})
	}
	ctx.Data["codeLinks"] = b
	return b.readable, b.unreadable, nil
}

// codePipelineSite resolves the code repo's page's pipeline repo: the linked one ci= names, else the first the doer can
// read; nil when it links none they can read, with unreadable the linked ones they can't. A ci= naming a pipeline repo
// that isn't linked is an older address of the list's picker, which redirects (redirectSharedCI).
func codePipelineSite(ctx *context.Context) (site *pipelineSite, unreadable []*repo_model.Repository, ok bool) {
	code := ctx.Repo.Repository
	links, unreadable, err := codeLinks(ctx)
	if err != nil {
		ctx.ServerError("codeLinks", err)
		return nil, nil, false
	}
	i := 0
	if want := ctx.FormString("ci"); want != "" {
		if i = slices.IndexFunc(links, func(l codeLink) bool { return strings.EqualFold(l.Repo.FullName(), want) }); i < 0 {
			redirectSharedCI(ctx, want)
			return nil, nil, false
		}
	}
	if len(links) == 0 {
		return nil, unreadable, true
	}
	l := links[i]
	if err := anorak_service.SyncStartRules(ctx, l.Repo, anorak_service.TriggerChangeBy{}, true); err != nil { // makes up for a missed push
		log.Error("SyncStartRules(%s): %v", l.Repo.FullName(), err)
	}
	return &pipelineSite{Repo: l.Repo, Perm: l.Perm, Link: ctx.Repo.RepoLink + "/pipelines", CI: l.Repo.FullName(), Code: code}, unreadable, true
}

// redirectSharedCI sends an older address of a code repo's Pipelines page on another pipeline repo it links and the doer
// can read: a pipeline file the repo uses from it to that use's page, anything else to the same page on the pipeline
// repo's own tab, which checks access itself. Any other ci= is a 404, the same for unlinked, missing and unreadable repos.
func redirectSharedCI(ctx *context.Context, want string) {
	code := ctx.Repo.Repository
	links, err := anorak_model.ListReachableCIRepos(ctx, code.ID)
	if err != nil {
		ctx.ServerError("ListReachableCIRepos", err)
		return
	}
	i := slices.IndexFunc(links, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), want) })
	if i < 0 {
		ctx.NotFound(nil)
		return
	}
	ci := links[i]
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, ctx.Doer)
	if err != nil {
		ctx.ServerError("GetDoerRepoPermission", err)
		return
	}
	if !perm.CanRead(unit.TypeCode) {
		ctx.NotFound(nil)
		return
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(ctx.Req.URL.EscapedPath(), code.Link()+"/pipelines"), "/")
	plain := strings.TrimPrefix(strings.TrimPrefix(ctx.Req.URL.Path, code.Link()+"/pipelines"), "/")
	if slices.ContainsFunc(strings.Split(rest, "/"), func(seg string) bool {
		s, err := url.PathUnescape(seg)
		return err != nil || s == "." || s == ".." || strings.Contains(s, "/")
	}) {
		ctx.NotFound(nil) // the Location would leave the page's path
		return
	}
	q := ctx.Req.URL.Query()
	q.Del("ci")
	enc := q.Encode()
	if isWorkflowPage(plain, q) { // the repo's own workflow, whose links only carried ci= for the list
		link := code.Link() + "/pipelines"
		if rest != "" {
			link += "/" + rest
		}
		if enc != "" {
			link += "?" + enc
		}
		ctx.Redirect(link, http.StatusFound)
		return
	}
	if file := ctx.FormString("file"); rest == "" && file != "" {
		if link, ok := sharedUseOfFile(ctx, ci, file); !ok {
			return
		} else if link != "" {
			ctx.Redirect(link, http.StatusFound)
			return
		}
	}
	link := ci.Link() + "/pipelines"
	if rest != "" {
		link += "/" + rest // escaped as the request had it
	}
	if enc != "" {
		link += "?" + enc
	}
	ctx.Redirect(link, http.StatusFound)
}

// isWorkflowPage reports whether a code repo's Pipelines path and query open one of its own workflow files' pages.
func isWorkflowPage(rest string, q url.Values) bool {
	if _, ok := startsOnPath(rest); ok {
		return true
	}
	if rest == "" {
		return q.Get("workflow") != "" || anorak_service.IsWorkflowFilePath(q.Get("file"))
	}
	return anorak_service.IsWorkflowFilePath(path.Dir(rest))
}

// sharedUseOfFile is the page of the code repo's use of ci's file that an older address names: the use whose run the
// address's run= is, else the oldest; "" when the repo doesn't use that file.
func sharedUseOfFile(ctx *context.Context, ci *repo_model.Repository, file string) (string, bool) {
	triggers, err := anorak_model.ListTriggers(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("ListTriggers", err)
		return "", false
	}
	var uses []*anorak_model.Trigger
	for _, t := range triggers {
		if !t.IsFileOwned() && t.CIRepoID == ci.ID && t.PipelineFile() == file {
			uses = append(uses, t)
		}
	}
	if len(uses) == 0 {
		return "", true
	}
	slices.SortFunc(uses, func(a, b *anorak_model.Trigger) int { return cmp.Compare(a.ID, b.ID) })
	use, run := uses[0], ctx.FormInt64("run")
	if run != 0 {
		r, err := anorak_model.GetRun(ctx, run)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			ctx.ServerError("GetRun", err)
			return "", false
		}
		if i := slices.IndexFunc(uses, func(t *anorak_model.Trigger) bool { return r != nil && t.ID == r.TriggerID }); i >= 0 {
			use = uses[i]
		} else {
			run = 0
		}
	}
	link := sharedUseLink(ctx.Repo.Repository, use.ID)
	if run != 0 {
		link += "?run=" + strconv.FormatInt(run, 10)
	}
	return link, true
}

// linkingCodeRepo is the code repo a request sent from its tab names, by full name, when it links the pipeline repo whose
// endpoint this is and the doer can read it; nil otherwise, so the request is answered as on the pipeline repo's own tab.
func linkingCodeRepo(ctx *context.Context, name string) (*repo_model.Repository, error) {
	owner, repoName, ok := strings.Cut(name, "/")
	if !ok {
		return nil, nil //nolint:nilnil // nil: no linking code repo named
	}
	code, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, repoName)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, nil //nolint:nilnil // nil: no linking code repo named
	} else if err != nil {
		return nil, err
	}
	if linked, err := anorak_model.IsCILinked(ctx, code.ID, ctx.Repo.Repository.ID); err != nil || !linked {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, code, ctx.Doer)
	if err != nil {
		return nil, err
	}
	return util.Iif(perm.CanRead(unit.TypeCode), code, nil), nil
}
