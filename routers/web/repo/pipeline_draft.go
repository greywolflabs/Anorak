// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"path"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/ownstore"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// draftBar is what a draft saver's bar under the graph shows and where its buttons post.
type draftBar struct {
	SaveLink       string        `json:"save_link"`
	DiscardLink    string        `json:"discard_link"`
	UpdateLink     string        `json:"update_link"`
	Branch         string        `json:"branch"`
	Head           string        `json:"head,omitempty"` // "" while the person has no draft
	On             string        `json:"on"`             // production or draft: the version the page shows
	SavedUnix      int64         `json:"saved_unix,omitempty"`
	Changes        []string      `json:"changes"` // the files the draft changes, by their paths in the draft
	Count          int           `json:"count"`   // the changes in them, as the bar says
	DraftLink      string        `json:"draft_link"`
	ProductionLink string        `json:"production_link"`
	Pull           *draftBarPull `json:"pull,omitempty"` // the open pull request from the draft
	PromotedUnix   int64         `json:"promoted_unix"`  // production's head
	PromotedBy     string        `json:"promoted_by,omitempty"`
	PromotedByYou  bool          `json:"promoted_by_you,omitempty"`
	Version        int           `json:"version,omitempty"` // production's, as History numbers it
	HistoryLink    string        `json:"history_link,omitempty"`
	PromoteLink    string        `json:"promote_link"`
	TryLink        string        `json:"try_link,omitempty"`    // Try draft, when the person may run it in some code repo
	CanPromote     bool          `json:"can_promote,omitempty"` // else Promote asks people who can
	Owner          int64         `json:"owner,omitempty"`       // on "others": the draft's owner, who asks to promote it
	OwnerName      string        `json:"owner_name,omitempty"`
	TakeBackLink   string        `json:"take_back_link,omitempty"`
	// Review is where the draft's open pull request stands while it waits to go live
	Review *anorak_service.DraftReview `json:"review,omitempty"`
	// ProductionMoved says production took changes since the draft left it, which Update draft brings in
	ProductionMoved bool          `json:"production_moved,omitempty"`
	Task            *draftBarTask `json:"task,omitempty"` // an agent task's draft
}

// draftBarTask is the agent task whose draft a bar is.
type draftBarTask struct {
	Agent string `json:"agent"`
	Title string `json:"title"`
	Link  string `json:"link"`
}

// taskDraft is one of the doer's agent tasks' drafts on a site.
type taskDraft struct {
	anorak_service.DraftRef
	Draft *anorak_service.Draft
	Agent string // as History names it
	Link  string // the task's page
}

// taskDrafts are the drafts of the agent tasks the doer drives on this site, nil when they don't save drafts here. Read
// once per request.
func (s *pipelineSite) taskDrafts(ctx *context.Context) ([]*taskDraft, error) {
	if s.tasksDone {
		return s.tasks, s.tasksErr
	}
	s.tasksDone = true
	if saver, err := s.draftSaver(ctx); err != nil || !saver {
		s.tasksErr = err
		return nil, err
	}
	refs, err := anorak_service.TaskDrafts(ctx, s.Repo, ctx.Doer.ID)
	if err != nil {
		s.tasksErr = err
		return nil, err
	}
	for _, ref := range refs {
		d, err := anorak_service.ReadDraft(ctx, s.Repo, ref.Branch)
		if err != nil {
			s.tasksErr = err
			return nil, err
		}
		if !d.Exists() {
			continue // promoted or discarded: the task starts it again
		}
		repo, err := repo_model.GetRepositoryByID(ctx, ref.Task.RepoID)
		if err != nil {
			s.tasksErr = err
			return nil, err
		}
		s.tasks = append(s.tasks, &taskDraft{DraftRef: ref, Draft: d, Agent: anorak_service.TaskAgentName(ref.Task), Link: repo.Link() + "/agents/" + strconv.FormatInt(ref.Task.Index, 10)})
	}
	return s.tasks, nil
}

// draftOn is the doer's draft a page at ref works on: their agent task's whose branch ref is, else their own; nil when
// they don't save drafts here.
func (s *pipelineSite) draftOn(ctx *context.Context, ref anorak_service.PipelineRef) (*anorak_service.Draft, *taskDraft, error) {
	if ref.Type == "branch" {
		tasks, err := s.taskDrafts(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range tasks {
			if t.Branch == ref.Name {
				return t.Draft, t, nil
			}
		}
	}
	d, err := s.draft(ctx)
	return d, nil, err
}

type draftBarPull struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
}

// draftSaver reports whether the doer saves their changes to a draft on this site: a pipeline repository's builder, not
// archived, where they may write their own draft branch. Readers propose through a fork and workflow files go out as
// pull requests, as before.
func (s *pipelineSite) draftSaver(ctx *context.Context) (bool, error) {
	if ctx.Doer == nil || s.Workflows || s.Repo.IsArchived || s.Code != nil && s.Code.IsArchived {
		return false, nil
	}
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); s.Code == nil && !isCI {
		return false, nil
	}
	return s.Perm.CanWriteRef(ctx, s.Repo.ID, ctx.Doer, git.RefNameFromBranch(ownstore.DraftBranch(ctx.Doer.ID)))
}

// draft is the doer's draft on this site, nil when they don't save drafts here. Read once per request.
func (s *pipelineSite) draft(ctx *context.Context) (*anorak_service.Draft, error) {
	if s.draftDone {
		return s.draftOf, s.draftErr
	}
	s.draftDone = true
	var saver bool
	if saver, s.draftErr = s.draftSaver(ctx); saver && s.draftErr == nil {
		s.draftOf, s.draftErr = anorak_service.ReadDraft(ctx, s.Repo, ownstore.DraftBranch(ctx.Doer.ID))
	}
	return s.draftOf, s.draftErr
}

// pageAt is the request's page with its ref set to a branch.
func (s *pipelineSite) pageAt(ctx *context.Context, branch string) string {
	q := ctx.Req.URL.Query()
	q.Set(s.RefPrefix+"ref_type", "branch")
	q.Set(s.RefPrefix+"ref", branch)
	return ctx.Req.URL.Path + "?" + q.Encode()
}

// draftBarFor fills the bar of a page at production or one of the doer's drafts (task, for an agent task's).
func (s *pipelineSite) draftBarFor(ctx *context.Context, ref anorak_service.PipelineRef, d *anorak_service.Draft, task *taskDraft) (*draftBar, error) {
	b := &draftBar{
		SaveLink: s.Post("draft"), DiscardLink: s.Post("draft/discard"), UpdateLink: s.Post("draft/update"), PromoteLink: s.Post("promote"), CanPromote: s.Perm.CanPromote(),
		Branch: d.Branch, Head: d.Head, On: "production",
		ProductionMoved: d.ProductionMoved(),
		SavedUnix:       int64(d.SavedUnix), Changes: []string{}, DraftLink: s.pageAt(ctx, d.Branch), ProductionLink: s.pageAt(ctx, s.Repo.DefaultBranch),
	}
	if ref.Name == d.Branch {
		b.On = "draft"
	}
	if task != nil {
		b.Task = &draftBarTask{Agent: task.Agent, Title: task.Task.Title, Link: task.Link}
	}
	for _, c := range d.Changes {
		b.Changes = append(b.Changes, c.Path)
	}
	b.Count = d.Count()
	if repos, err := anorak_service.TryRepos(ctx, ctx.Doer, s.Repo); err != nil {
		return nil, err
	} else if len(repos) > 0 {
		b.TryLink = s.Post("try")
	}
	if d.Exists() {
		pr, has, err := anorak_service.DraftPull(ctx, s.Repo, d.Branch)
		if err != nil {
			return nil, err
		} else if has {
			b.Pull = &draftBarPull{Number: pr.Index, URL: s.Repo.Link() + "/pulls/" + strconv.FormatInt(pr.Index, 10)}
			b.TakeBackLink = s.Post("promote/take-back")
			if b.Review, err = anorak_service.ReadDraftReview(ctx, s.Repo, pr); err != nil {
				return nil, err
			}
		}
	}
	v, err := anorak_service.ProductionVersion(ctx, s.Repo)
	if err != nil || v == nil {
		return b, err
	}
	b.PromotedUnix, b.PromotedBy, b.Version, b.HistoryLink = v.When.Unix(), v.ByName, v.Number, s.Link+"/history"
	if v.Agent != "" {
		b.PromotedBy = ctx.Locale.TrString("repo.pipelines_versions_agent_for", v.Agent, v.ByName)
	}
	b.PromotedByYou = v.Agent == "" && v.By != nil && v.By.ID == ctx.Doer.ID
	return b, nil
}

// askBar is the bar a promoter sees on another person's draft that asks to be promoted: nil when they can't promote it
// or it asks nothing.
func (s *pipelineSite) askBar(ctx *context.Context, draft anorak_service.DraftRef, name string) (*draftBar, error) {
	if !s.Perm.CanPromote() {
		return nil, nil //nolint:nilnil // nothing to show
	}
	owner := draft.OwnerID
	pr, has, err := anorak_service.DraftPull(ctx, s.Repo, draft.Branch)
	if err != nil || !has {
		return nil, err
	}
	d, err := anorak_service.ReadDraft(ctx, s.Repo, draft.Branch)
	if err != nil || !d.Exists() {
		return nil, err
	}
	b := &draftBar{
		PromoteLink: s.Post("promote"), CanPromote: true, Owner: owner, OwnerName: name, Branch: d.Branch, Head: d.Head, On: "others",
		SavedUnix: int64(d.SavedUnix), Changes: []string{}, Count: d.Count(), DraftLink: s.pageAt(ctx, d.Branch), ProductionLink: s.pageAt(ctx, s.Repo.DefaultBranch),
		Pull: &draftBarPull{Number: pr.Index, URL: s.Repo.Link() + "/pulls/" + strconv.FormatInt(pr.Index, 10)},
	}
	for _, c := range d.Changes {
		b.Changes = append(b.Changes, c.Path)
	}
	if b.Review, err = anorak_service.ReadDraftReview(ctx, s.Repo, pr); err != nil {
		return nil, err
	}
	return b, nil
}

// setDraftEditing gives a draft saver's page on production or their draft its bar. On production while they have a
// draft, a file the draft leaves as it is edits into the draft and the page then switches to it; one the draft changes
// is read-only there. Another person's draft is read-only to everyone else.
func setDraftEditing(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string, e *pipelineEditing) {
	if e.ReadOnly != "" || site.Workflows {
		return
	}
	if ref.Type == "branch" && ref.Name != site.Repo.DefaultBranch {
		draft, ok, err := anorak_service.ResolveDraft(ctx, site.Repo, ref.Name)
		if err != nil {
			log.Error("ResolveDraft(%s, %s): %v", site.Repo.FullName(), ref.Name, err)
			return
		}
		if ok && draft.OwnerID != ctx.Doer.ID {
			name := ref.Name
			if u, err := user_model.GetUserByID(ctx, draft.OwnerID); err == nil {
				name = u.GetDisplayName()
			}
			*e = pipelineEditing{Repo: e.Repo, File: file, ReadOnly: "others_draft", ReadOnlyWhy: name}
			if bar, err := site.askBar(ctx, draft, name); err != nil {
				log.Error("ask bar of %s in %s: %v", draft.Branch, site.Repo.FullName(), err)
			} else {
				e.Draft = bar
			}
			return
		}
	}
	d, task, err := site.draftOn(ctx, ref)
	if err != nil {
		log.Error("draft of %s in %s: %v", ctx.Doer.Name, site.Repo.FullName(), err)
		return
	}
	if d == nil || ref.Name != site.Repo.DefaultBranch && ref.Name != d.Branch {
		return
	}
	if e.Draft, err = site.draftBarFor(ctx, ref, d, task); err != nil {
		log.Error("draft bar of %s in %s: %v", ctx.Doer.Name, site.Repo.FullName(), err)
		return
	}
	if ref.Name != site.Repo.DefaultBranch || !d.Exists() {
		return
	}
	same := true
	if file != "" {
		atProd, errProd := anorak_service.PipelineFileBlobID(ctx, site.Repo, ref.Commit, file)
		atDraft, errDraft := anorak_service.PipelineFileBlobID(ctx, site.Repo, d.Head, file)
		same = atProd == atDraft && (errProd == nil) == (errDraft == nil)
	}
	if same {
		e.Branch, e.SwitchLink = d.Branch, e.Draft.DraftLink
		return
	}
	draft := e.Draft
	*e = pipelineEditing{Repo: e.Repo, File: file, ReadOnly: "in_draft", Draft: draft}
}

type draftSaveRequest struct {
	Branch string                      `json:"branch"`
	Files  []shared_anorak.ProposeFile `json:"files"`
}

// PipelineDraftSaver lets through those who save their changes to a draft in this pipeline repository.
func PipelineDraftSaver(ctx *context.Context) {
	if saver, err := pipelineSiteOf(ctx).draftSaver(ctx); err != nil {
		ctx.ServerError("draftSaver", err)
	} else if !saver {
		ctx.JSONErrorNotFound()
	}
}

// PipelineDraftSavePost saves a page's unsaved changes to the doer's draft, one commit, and answers the draft's head.
func PipelineDraftSavePost(ctx *context.Context) {
	var req draftSaveRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the changes are too large or aren't JSON")
		return
	}
	site := pipelineSiteOf(ctx)
	head, err := anorak_service.SaveDraft(ctx, &anorak_service.SaveDraftInput{Doer: ctx.Doer, Repo: site.Repo, Branch: req.Branch, Files: shared_anorak.ProposalFiles(req.Files)})
	if exists, ok := errors.AsType[*anorak_service.DraftExists](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"draft_exists": true, "errorMessage": exists.Error()})
		return
	}
	branch := req.Branch
	if branch == site.Repo.DefaultBranch {
		branch = ownstore.DraftBranch(ctx.Doer.ID)
	}
	shared_anorak.AnswerProposal(ctx, map[string]string{"branch": branch, "head": head}, err)
}

// PipelineDraftUpdatePost brings production's changes into the doer's draft; a file both changed that doesn't combine
// answers 409 with the files to pick a version of, until choices names one for each.
func PipelineDraftUpdatePost(ctx *context.Context) {
	var req struct {
		Branch  string            `json:"branch"` // "" for the doer's own draft
		Head    string            `json:"head"`
		Choices map[string]string `json:"choices"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil || req.Head == "" {
		ctx.JSONError("say which draft to update")
		return
	}
	head, err := anorak_service.UpdateDraft(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Branch, req.Head, req.Choices)
	if conflicts, ok := errors.AsType[*anorak_service.DraftConflicts](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"conflicts": conflicts.Files, "errorMessage": conflicts.Error()})
		return
	}
	shared_anorak.AnswerProposal(ctx, map[string]string{"head": head}, err)
}

// PipelineDraftDiscardPost deletes the doer's draft, as long as its head is the one their page read.
func PipelineDraftDiscardPost(ctx *context.Context) {
	var req struct {
		Branch string `json:"branch"` // "" for the doer's own draft
		Head   string `json:"head"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4096)).Decode(&req); err != nil || req.Head == "" {
		ctx.JSONError("say which draft to discard")
		return
	}
	err := anorak_service.DiscardDraft(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Branch, req.Head)
	shared_anorak.AnswerProposal(ctx, map[string]bool{"ok": true}, err)
}

// draftShown is the doer's draft the page works on when it shows production or that draft, else nil.
func (s *pipelineSite) draftShown(ctx *context.Context, ref anorak_service.PipelineRef) *anorak_service.Draft {
	d, _, err := s.draftOn(ctx, ref)
	if err != nil {
		log.Error("draft of %s in %s: %v", ctx.Doer.Name, s.Repo.FullName(), err)
		return nil
	}
	if d == nil || ref.Type != "branch" || ref.Name != s.Repo.DefaultBranch && ref.Name != d.Branch {
		return nil
	}
	return d
}

// draftRunsBranch is the branch of the doer's draft the page is on, their own or an agent task's, whose tries it lists;
// "" on production or anywhere else.
func (s *pipelineSite) draftRunsBranch(ctx *context.Context, ref anorak_service.PipelineRef) string {
	if ref.Type != "branch" || ref.Name == s.Repo.DefaultBranch {
		return ""
	}
	d, _, err := s.draftOn(ctx, ref)
	if err != nil {
		log.Error("draft of %s in %s: %v", ctx.Doer.Name, s.Repo.FullName(), err)
		return ""
	}
	if d == nil || !d.Exists() || d.Branch != ref.Name {
		return ""
	}
	return d.Branch
}

// draftMarks marks a pipeline file's content against where the doer's draft left production. A file production doesn't
// have gets none: the list tags it as new as a whole.
func draftMarks(ctx *context.Context, site *pipelineSite, d *anorak_service.Draft, file string, content []byte) *anorak_service.DraftMarks {
	if d == nil {
		return nil
	}
	at := file
	for _, c := range d.Changes {
		if c.Op == "rename" && c.Path == file {
			at = c.From
		}
	}
	base, err := anorak_service.ReadPipelineSource(ctx, site.Repo, d.Base, at)
	if err != nil {
		return nil
	}
	return anorak_service.NodeMarks(file, base, content)
}

// draftListRow is a pipeline file the list shows only because of the doer's draft: one only the draft has, listed on
// production, or one the draft removes, listed on the draft.
type draftListRow struct {
	Path string
	Base string
	Link string
}

// setDraftTags tags the list's pipeline files for a draft saver with a draft: draft, new draft or live, and lists
// the files only one side has.
func setDraftTags(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, files *anorak_service.PipelineFiles) {
	d := site.draftShown(ctx, ref)
	if d == nil || !d.Exists() {
		return
	}
	onDraft := ref.Name == d.Branch
	tags := map[string]string{}
	var extra []draftListRow
	row := func(p, branch string) draftListRow {
		q := site.RefValues("branch", branch)
		q.Set("file", p)
		return draftListRow{Path: p, Base: path.Base(p), Link: site.Page("", q)}
	}
	for _, c := range d.Changes {
		if !isPipelineFile(c.Path) {
			continue
		}
		switch {
		case onDraft && c.Op == "create":
			tags[c.Path] = "newdraft"
		case onDraft && c.Op == "delete":
			extra = append(extra, row(c.Path, site.Repo.DefaultBranch))
		case onDraft:
			tags[c.Path] = "draft"
		case c.Op == "create":
			extra = append(extra, row(c.Path, d.Branch))
		case c.Op == "delete":
			tags[c.Path] = "removed"
		case c.Op == "rename":
			tags[c.From] = "draft"
			extra = append(extra, row(c.Path, d.Branch))
		default:
			tags[c.Path] = "draft"
		}
	}
	for _, f := range files.Files {
		if _, ok := tags[f.Path]; !ok {
			tags[f.Path] = "live"
		}
	}
	ctx.Data["DraftTags"], ctx.Data["DraftExtraRows"], ctx.Data["DraftExtraRemoved"] = tags, extra, onDraft
}

// isPipelineFile reports whether p is a pipeline file, not a node or MCP server file.
func isPipelineFile(p string) bool {
	return pipeline.IsPipelinePath(p) && !pipeline.IsNodeFilePath(p) && !pipeline.IsMCPServerPath(p)
}

// PipelinePromotePost puts the doer's saved draft live at the head their dialog showed, or with check answers what the
// dialog shows.
func PipelinePromotePost(ctx *context.Context) {
	var req struct {
		Head      string  `json:"head"`
		Note      string  `json:"note"`
		Check     bool    `json:"check"`
		Reviewers []int64 `json:"reviewers"`
		Teams     []int64 `json:"teams"`
		Branch    string  `json:"branch"` // the draft; "" for the doer's own
		Owner     int64   `json:"owner"`  // older pages: another person's own draft
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil {
		ctx.JSONError("the request isn't JSON")
		return
	}
	site := pipelineSiteOf(ctx)
	if req.Branch == "" && req.Owner != 0 && req.Owner != ctx.Doer.ID {
		req.Branch = ownstore.DraftBranch(req.Owner)
	}
	if req.Check {
		c, err := anorak_service.CheckPromote(ctx, ctx.Doer, site.Perm, site.Repo, req.Branch)
		if err == nil {
			for _, f := range c.Files {
				labelStartsOn(ctx, f.StartsOn)
			}
		}
		shared_anorak.AnswerProposal(ctx, c, err)
		return
	}
	out, err := anorak_service.PromoteDraft(ctx, &anorak_service.PromoteInput{
		Doer: ctx.Doer, Perm: site.Perm, Repo: site.Repo, Head: req.Head, Note: req.Note, Reviewers: req.Reviewers, Teams: req.Teams, Branch: req.Branch,
	})
	shared_anorak.AnswerProposal(ctx, out, err)
}

// PipelineTakeBackPost closes the pull request of a draft of the doer's; the draft stays.
func PipelineTakeBackPost(ctx *context.Context) {
	var req struct {
		Branch string `json:"branch"` // "" for the doer's own draft
	}
	if ctx.Req.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4096)).Decode(&req); err != nil {
			ctx.JSONError("the request isn't JSON")
			return
		}
	}
	err := anorak_service.TakeBack(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Branch)
	shared_anorak.AnswerProposal(ctx, map[string]bool{"ok": true}, err)
}

// setDraftGraphLink gives a pull request page from a person's draft into a pipeline repository's production its View on
// the graph link: the Pipelines page on that draft.
func setDraftGraphLink(ctx *context.Context, pr *issues_model.PullRequest) {
	repo := ctx.Repo.Repository
	if pr.HeadRepoID != repo.ID || pr.BaseBranch != repo.DefaultBranch {
		return
	}
	if _, ok, err := anorak_service.ResolveDraft(ctx, repo, pr.HeadBranch); err != nil || !ok {
		return
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil || !isCI {
		return
	}
	ctx.Data["AnorakDraftGraph"] = repo.Link() + "/pipelines?" + refQuery("branch", pr.HeadBranch).Encode()
}

// draftRunRow is one of the doer's other tries, listed under the one on the graph.
type draftRunRow struct {
	Run    *anorak_model.Run
	Dot    string
	Status string
	On     string // the branch, tag or pull request it ran on
	Link   string // Show: the draft's page with this run on the graph
}

// setDraftRuns fills Last run on one of the doer's drafts with their tries of file from it: the picked one (run=) or
// the newest on top, the other shown ones listed under it. Production's runs don't show there.
func setDraftRuns(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file, branch string, production *anorak_service.PipelineFileRuns) (*anorak_service.PipelineFileRuns, bool) {
	shown, err := anorak_service.ListDraftRuns(ctx, ctx.Doer, site.Repo, site.Code, file, branch)
	if err != nil {
		ctx.ServerError("ListDraftRuns", err)
		return nil, false
	}
	top := &anorak_service.PipelineFileRuns{}
	if id := ctx.FormInt64("run"); id != 0 {
		picked, err := anorak_service.PickedDraftRun(ctx, ctx.Doer, site.Repo, site.Code, file, branch, id)
		if errors.Is(err, util.ErrNotExist) {
			ctx.NotFound(nil)
			return nil, false
		} else if err != nil {
			ctx.ServerError("PickedDraftRun", err)
			return nil, false
		}
		top = picked
		ctx.Data["TracePicked"] = true
	} else if len(shown) > 0 {
		top = shown[0]
	}
	top.Triggers = production.Triggers
	rows := make([]draftRunRow, 0, len(shown))
	for _, fr := range shown {
		if top.LastRun != nil && fr.LastRun.ID == top.LastRun.ID {
			continue
		}
		if len(rows) == anorak_service.DraftRunsShown-1 { // a pick older than the newest shown ones takes a row
			break
		}
		status := ctx.Locale.TrString("actions.status." + string(fr.LastRun.Status))
		if fr.Dot == "wait" {
			status = ctx.Locale.TrString("repo.pipelines_run_node_waiting")
		}
		q := site.RefValues(ref.Type, ref.Name)
		q.Set("file", file)
		q.Set("run", strconv.FormatInt(fr.LastRun.ID, 10))
		rows = append(rows, draftRunRow{Run: fr.LastRun, Dot: fr.Dot, Status: status, On: pipelineRefLabel(git.RefName(fr.LastRun.Ref)), Link: site.Page("", q)})
	}
	ctx.Data["DraftRunsPage"], ctx.Data["DraftRuns"] = true, rows
	ctx.Data["DraftRunsOther"] = top.LastRun != nil && len(shown) > 0 && shown[0].LastRun.ID != top.LastRun.ID // an older one was picked
	if top.LastRun != nil {
		ctx.Data["TraceDraftOn"] = pipelineRefLabel(git.RefName(top.LastRun.Ref))
	}
	return top, true
}
