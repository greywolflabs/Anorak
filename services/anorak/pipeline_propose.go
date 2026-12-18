// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/util"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"go.yaml.in/yaml/v4"
)

const (
	maxProposalBranch   = 100
	maxProposalTitle    = 255
	maxProposalTriggers = 10
	maxBranchSlug       = 60
)

// ErrProposalStale says a file of the changeset changed on its branch since its draft started from it.
var ErrProposalStale = errors.New("this file changed since your edits started")

// ProposalStale is ErrProposalStale for one file, with what happened to it.
type ProposalStale struct {
	File    string
	Message string
}

func (e *ProposalStale) Error() string { return e.File + ": " + e.Message }
func (e *ProposalStale) Unwrap() error { return ErrProposalStale }

// ProposalFieldError refuses one field of the dialog: branch or title, or content for the draft itself.
type ProposalFieldError struct {
	Field   string
	Message string
}

func (e *ProposalFieldError) Error() string { return e.Message }

// ProposalRefused is a proposal the repository doesn't take from the person: no pull requests, a protected branch or
// file, a blocked poster.
type ProposalRefused struct{ Message string }

func (e *ProposalRefused) Error() string { return e.Message }

// ProposalFinding is a validation error of a draft, with its file and the node it's on ("" for the file).
type ProposalFinding struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Node    string `json:"node"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ProposalInvalid refuses a changeset whose files don't validate.
type ProposalInvalid struct{ Findings []ProposalFinding }

func (e *ProposalInvalid) Error() string {
	return fmt.Sprintf("the files have %d errors", len(e.Findings))
}

// ProposalFile is one file of the changeset: its draft and, for a file at the commit, the blob it started from.
type ProposalFile struct {
	Path    string
	Op      string // create, update, rename or delete
	From    string // a renamed file's old path
	Content []byte
	Blob    string
}

// at is the path the file has at the commit: a renamed file's old one.
func (f ProposalFile) at() string { return cmp.Or(f.From, f.Path) }

// ProposalInput is a branch's changeset and, for the real call, the dialog's branch and title.
type ProposalInput struct {
	Doer      *user_model.User
	CIRepo    *repo_model.Repository
	Branch    string // the page's branch, the pull request's base
	Files     []ProposalFile
	NewBranch string
	Title     string
	AddToPull int64          // the open pull request from Branch that takes the changes as one more commit, 0 for a new one
	Fork      bool           // the person can't write the repo's code, so the changes go through their fork
	OwnDrafts bool           // the person may only save their own drafts in this store: a new branch is their draft branch
	Draft     bool           // a saved draft of the person's goes out as it is: Branch is it, Files are read from it
	Save      bool           // Save to the branch: one commit straight onto Branch, no pull request
	restore   *restoreSource // a Restore of one of production's versions: Files are what puts it back
	unsaved   bool           // the person's unsaved changes going live: Files are theirs, checked against production's head
}

// goesLive reports whether the changes go straight into production: a saved draft or a Restore.
func (in *ProposalInput) goesLive() bool { return in.Draft || in.restore != nil || in.unsaved }

// ProposalTrigger is a trigger that runs the file, as the dialog says when it picks up the change.
type ProposalTrigger struct {
	Repo    string `json:"repo"`
	Trigger string `json:"trigger"`
	Via     string `json:"via,omitempty"` // the file calling this one, for a trigger of a caller
	Kind    string `json:"kind"`          // same_branch, other_branch, tag, newest_tag, version or version_ask
	Ref     string `json:"ref"`           // the branch, tag or tag pattern it follows, or the commit it stays on
}

// ProposalFileCheck is what the dialog says about one file.
type ProposalFileCheck struct {
	Path         string            `json:"path"`
	Op           string            `json:"op"`
	From         string            `json:"from,omitempty"`
	Changed      []string          `json:"changed"`
	Triggers     []ProposalTrigger `json:"triggers"`
	TriggersMore int               `json:"triggers_more"`
	UsedBy       []FileCaller      `json:"used_by,omitempty"` // a node file's users after the changes, whose triggers are Triggers
	// a saved draft's file: its text in production and in the draft
	Original *string           `json:"original,omitempty"`
	Content  *string           `json:"content,omitempty"`
	StartsOn *ProposalStartsOn `json:"starts_on,omitempty"` // a repository's own pipeline that has a start rule, before or after
	StartsIn *ProposalStartsIn `json:"starts_in,omitempty"` // a pipeline starting in code repositories linking it, before or after
}

// ProposalCheck is what the dialog opens with.
type ProposalCheck struct {
	Branch    string              `json:"branch"`
	Base      string              `json:"base,omitempty"` // a saved draft's: the branch its pull request goes into
	Title     string              `json:"title"`
	Files     []ProposalFileCheck `json:"files"`
	OthersOKs int                 `json:"others_oks"` // Run as OKs other people hold on the branch, which the change clears when it lands there
	Pull      *ProposalCheckPull  `json:"pull,omitempty"`
	Fork      *ProposalFork       `json:"fork,omitempty"` // the fork the pull request comes from, for someone who can't write the repo
	// DraftBranch is the person's own draft branch, the only new branch they may make, when they only save drafts here
	DraftBranch string             `json:"draft_branch,omitempty"`
	DraftLink   string             `json:"draft_link,omitempty"` // the builder on DraftBranch once it exists, where changes add to it
	Head        string             `json:"head,omitempty"`       // a saved draft's head, which Promote pins
	Ask         bool               `json:"ask,omitempty"`        // the person saves drafts but may not promote: Promote asks people who can
	Review      *PromoteReview     `json:"review,omitempty"`     // Promote's: production asks for approvals first
	Save        *ProposalCheckSave `json:"save,omitempty"`       // offered for a code repository's workflow files
	PullsOff    bool               `json:"pulls_off,omitzero"`   // pull requests are off in the repository: only Save takes them
	behind      bool               // a saved draft production moved on from
}

// ProposalCheckPull is the open pull request whose head is the page's branch, which can take the changes as one more
// commit on that branch.
type ProposalCheckPull struct {
	Number  int64  `json:"number"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	CanPush bool   `json:"can_push"` // as protected branch rules say now; the push checks again
	Why     string `json:"why,omitempty"`
}

// ProposalPull is the pull request a proposal opened, or added its commit to.
type ProposalPull struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
	Added  bool   `json:"added,omitempty"`
	Fork   string `json:"fork,omitempty"` // the fork it comes from
	Saved  bool   `json:"saved,omitzero"` // Save to the branch: URL is the commit's
	Commit string `json:"commit,omitempty"`
	Warn   string `json:"warn,omitempty"` // a saved commit that read back wrong: it landed, so the person checks it
}

// proposal is a changeset that passed the checks shared by CheckProposal and Propose: the files in write order, with
// the old content of each update.
type proposal struct {
	ref    PipelineRef
	files  []ProposalFile
	old    map[string][]byte
	draft  *Draft            // a saved draft's, as read
	starts startRulesOutcome // what the changes going live do to what starts their pipelines
}

func prepareProposal(ctx context.Context, in *ProposalInput) (*proposal, error) {
	if in.unsaved { // Save pushes, so it needs no pull requests; Save and ask checks for them itself
		return prepareUnsavedProposal(ctx, in)
	}
	if !in.CIRepo.UnitEnabled(ctx, unit.TypePullRequests) { // only Save to the branch can take the changes then
		if offered, err := saveOffered(ctx, in); err != nil {
			return nil, err
		} else if !offered {
			return nil, &ProposalRefused{Message: "pull requests are off in this repository"}
		}
	}
	if in.Draft {
		return prepareDraftProposal(ctx, in)
	}
	if in.restore != nil {
		return prepareRestoreProposal(ctx, in)
	}
	if in.Branch == "" {
		return nil, util.ErrNotExist
	}
	if len(in.Files) == 0 {
		return nil, &ProposalFieldError{Field: "content", Message: "there is nothing to propose"}
	}
	p, err := prepareChangeset(ctx, in.CIRepo, in.Branch, in.Files, false)
	if err != nil {
		return nil, err
	}
	if err := validateChangeset(ctx, in.CIRepo, p.ref.Commit, p.files); err != nil {
		return nil, err
	}
	return p, nil
}

// prepareChangeset checks a changeset against the branch's head: the limits, that every file starts from the blob the
// branch has and every new path is free. A file left as it is refuses it, or with dropSame is left out. The files come
// back in write order.
func prepareChangeset(ctx context.Context, repo *repo_model.Repository, branch string, files []ProposalFile, dropSame bool) (*proposal, error) {
	return prepareChangesetWithin(ctx, repo, branch, files, dropSame, proposalLimits)
}

// prepareChangesetWithin is prepareChangeset with the limits given.
func prepareChangesetWithin(ctx context.Context, repo *repo_model.Repository, branch string, files []ProposalFile, dropSame bool, limits changesetLimits) (*proposal, error) {
	drafts := make(map[string]FileDraft, len(files))
	for _, f := range files {
		if _, dup := drafts[f.Path]; dup {
			return nil, &ChangesetError{Message: f.Path + " is in the changes twice"}
		}
		drafts[f.Path] = FileDraft{Op: f.Op, From: f.From, Content: string(f.Content)}
	}
	if err := checkChangesetWithin(drafts, limits); err != nil {
		return nil, err
	}
	ref, err := ResolvePipelineRef(ctx, repo, "branch", branch)
	if err != nil {
		return nil, err
	}
	p := &proposal{ref: ref, old: map[string][]byte{}}
	for _, f := range files {
		if f.Op != "create" {
			old, err := ReadPipelineSource(ctx, repo, ref.Commit, f.at())
			if errors.Is(err, util.ErrNotExist) {
				return nil, &ProposalStale{File: f.Path, Message: f.at() + " was removed from " + branch}
			} else if errors.Is(err, ErrPipelineFileTooLarge) {
				return nil, &ProposalFieldError{Field: "content", Message: f.Path + ": " + err.Error()}
			} else if err != nil {
				return nil, err
			}
			if blob, err := PipelineFileBlobID(ctx, repo, ref.Commit, f.at()); err != nil {
				return nil, err
			} else if blob != f.Blob {
				return nil, &ProposalStale{File: f.Path, Message: ErrProposalStale.Error()}
			}
			if f.Op == "update" && bytes.Equal(old, f.Content) {
				if dropSame {
					continue
				}
				return nil, &ProposalFieldError{Field: "content", Message: "there is nothing to propose in " + f.Path + ": the draft is the file as it is"}
			}
			p.old[f.Path] = old
		}
		switch f.Op {
		case "create", "rename":
			free, err := PipelinePathFree(ctx, repo, ref.Commit, f.Path)
			if err != nil {
				return nil, err
			} else if !free {
				return nil, &ProposalStale{File: f.Path, Message: "a file or folder at this path now exists on " + branch}
			}
		}
		p.files = append(p.files, f)
	}
	// deletes first, then updates, then the new paths, so ChangeRepoFiles sees each new path free
	slices.SortStableFunc(p.files, func(a, b ProposalFile) int { return cmp.Compare(opOrder[a.Op], opOrder[b.Op]) })
	return p, nil
}

var opOrder = map[string]int{"delete": 0, "rename": 1, "update": 2, "create": 3}

// validateChangeset validates every file of the changeset as its page does, other files read with the changeset on top
// of the commit: ProposalInvalid on any error. A new file needs at least one node. A pipeline file left out of the changes
// that uses a changed node file is validated again, and what the change breaks in it is reported on it.
func validateChangeset(ctx context.Context, ciRepo *repo_model.Repository, commit string, files []ProposalFile) error {
	committed, labels, _, done, err := ReadNodeEditorInput(ctx, ciRepo, commit, "")
	if err != nil {
		return err
	}
	defer done()
	drafts := make(map[string]FileDraft, len(files))
	var nodeFiles, servers []string // the node and server file paths the changes touch, at the commit and after
	for _, f := range files {
		drafts[f.Path] = FileDraft{Op: f.Op, From: f.From, Content: string(f.Content)}
		switch fileKind(f.Path) {
		case kindNode:
			nodeFiles = append(nodeFiles, f.Path)
			if f.From != "" {
				nodeFiles = append(nodeFiles, f.From)
			}
		case kindMCP:
			servers = append(servers, f.Path)
		}
	}
	read := overlayReader(committed, drafts)
	var findings []ProposalFinding
	gone := goneFiles(drafts)
	var all map[string][]byte
	var tooLarge []string
	if len(gone) > 0 || len(nodeFiles) > 0 || len(servers) > 0 {
		if all, tooLarge, err = effectiveFiles(ctx, ciRepo, commit, drafts); err != nil {
			return err
		}
	}
	inChanges := func(p string) bool { _, ok := drafts[p]; return ok }
	var mcp *mcpScan // the MCP tool names of the files left out of the changes
	if len(servers) > 0 {
		mcp = scanMCPRefs(all, tooLarge, inChanges)
	}
	for _, g := range slices.Sorted(maps.Keys(gone)) { // no file left out of the changes may call or use a removed path
		var users []FileCaller
		var err error
		what := "calls "
		switch fileKind(g) {
		case kindNode:
			var unknown []ProposalFinding
			users, unknown = scanNodeFileUsers(all, tooLarge, g, inChanges)
			findings = append(findings, unknown...)
			what = "uses "
		case kindMCP:
			refs, unknown := mcp.users(fileStem(g))
			findings = append(findings, unknown...)
			for _, r := range refs {
				field := r.Field
				if r.Node != "" {
					field = "jobs." + r.Node + "." + r.Field
				}
				findings = append(findings, ProposalFinding{File: r.File, Node: r.Node, Field: field, Message: "names tools of " + g + ", which these changes remove"})
			}
			continue
		default:
			users, err = callersOf(all, g, inChanges)
		}
		if refused, ok := errors.AsType[*ChangesetError](err); ok {
			findings = append(findings, ProposalFinding{Message: refused.Message})
		} else if err != nil {
			return err
		}
		for _, c := range users {
			findings = append(findings, ProposalFinding{File: c.File, Node: c.Node, Field: "jobs." + c.Node + ".uses", Message: what + g + ", which these changes remove"})
		}
	}
	for _, f := range files {
		if f.Op == "delete" {
			continue
		}
		var errs []pipeline.Finding
		switch fileKind(f.Path) {
		case kindNode:
			errs = validateNodeFile(f.Path, f.Content, read)
		case kindMCP:
			if _, err := pipeline.ParseMCPServer(f.Path, f.Content); err != nil {
				errs = []pipeline.Finding{{Message: mcpProblem(err)}}
			}
		default:
			errs = validatePipelineFile(f, read, labels)
		}
		for _, e := range errs {
			findings = append(findings, ProposalFinding{File: f.Path, Node: findingNode(e.Field), Field: e.Field, Message: e.Message})
		}
	}
	checked := map[string]bool{}
	for _, nf := range nodeFiles {
		if gone[nf] {
			continue
		}
		users, unknown := scanNodeFileUsers(all, tooLarge, nf, inChanges)
		for _, u := range unknown { // unchecked: they may use it
			if !checked[u.File] {
				checked[u.File] = true
				findings = append(findings, u)
			}
		}
		for _, u := range users {
			if checked[u.File] {
				continue
			}
			checked[u.File] = true
			for _, e := range newFindings(u.File, all[u.File], committed, read, labels) {
				findings = append(findings, ProposalFinding{File: u.File, Node: findingNode(e.Field), Field: e.Field, Message: e.Message})
			}
		}
	}
	for _, sv := range servers { // a changed server is read again by the files left out of the changes that name it
		if gone[sv] {
			continue
		}
		refs, unknown := mcp.users(fileStem(sv))
		for _, u := range unknown {
			if !checked[u.File] {
				checked[u.File] = true
				findings = append(findings, u)
			}
		}
		for _, c := range mcpCallers(refs) {
			if checked[c.File] {
				continue
			}
			checked[c.File] = true
			var errs []pipeline.Finding
			if pipeline.IsNodeFilePath(c.File) {
				errs = newNodeFileFindings(c.File, all[c.File], committed, read)
			} else {
				errs = newFindings(c.File, all[c.File], committed, read, labels)
			}
			for _, e := range errs {
				findings = append(findings, ProposalFinding{File: c.File, Node: findingNode(e.Field), Field: e.Field, Message: e.Message})
			}
		}
	}
	if len(findings) == 0 {
		return nil
	}
	return &ProposalInvalid{Findings: findings}
}

// validateNodeFile validates a node file; read gives the server files its MCP tools name.
func validateNodeFile(p string, content []byte, read pipeline.Reader) []pipeline.Finding {
	nf, err := pipeline.ParseNodeFile(p, content)
	if err != nil {
		return []pipeline.Finding{{Message: err.Error()}}
	}
	errs, _ := nf.Validate(pipeline.Options{Read: read})
	return errs
}

// newNodeFileFindings are the errors a node file outside the changes has with the changes' server files that it didn't
// have at the commit.
func newNodeFileFindings(p string, content []byte, before, after pipeline.Reader) []pipeline.Finding {
	nf, err := pipeline.ParseNodeFile(p, content)
	if err != nil {
		return nil // its MCP tools were read from it, so it parses
	}
	type key struct{ field, message string }
	old, _ := nf.Validate(pipeline.Options{Read: before})
	had := map[key]bool{}
	for _, e := range old {
		had[key{e.Field, e.Message}] = true
	}
	cur, _ := nf.Validate(pipeline.Options{Read: after})
	return slices.DeleteFunc(cur, func(e pipeline.Finding) bool { return had[key{e.Field, e.Message}] })
}

func validatePipelineFile(f ProposalFile, read pipeline.Reader, labels pipeline.Labels) []pipeline.Finding {
	g, parseErr := pipeline.ParseGraph(f.Path, f.Content)
	var errs []pipeline.Finding
	if fieldErrs, ok := errors.AsType[pipeline.FieldErrors](parseErr); ok {
		for _, fe := range fieldErrs {
			errs = append(errs, pipeline.Finding{Field: fe.Field, Message: fe.Message})
		}
	} else if parseErr != nil {
		errs = append(errs, pipeline.Finding{Message: parseErr.Error()})
	}
	if g != nil {
		verrs, _ := g.Validate(pipeline.Options{Read: read, Labels: labels, CallsAbove: 1})
		errs = append(errs, verrs...)
		if f.Op == "create" && len(g.Nodes) == 0 {
			errs = append(errs, pipeline.Finding{Field: "jobs", Message: "add a node first"})
		}
	}
	return errs
}

// newFindings are the errors a pipeline file outside the changes has with the changes' node files that it didn't have
// at the commit.
func newFindings(p string, content []byte, before, after pipeline.Reader, labels pipeline.Labels) []pipeline.Finding {
	g, _ := pipeline.ParseGraph(p, content)
	if g == nil {
		return nil // nodeFileUsers found nodes in it, so it parses
	}
	type key struct{ field, message string }
	old, _ := g.Validate(pipeline.Options{Read: before, Labels: labels, CallsAbove: 1})
	had := map[key]bool{}
	for _, e := range old {
		had[key{e.Field, e.Message}] = true
	}
	cur, _ := g.Validate(pipeline.Options{Read: after, Labels: labels, CallsAbove: 1})
	return slices.DeleteFunc(cur, func(e pipeline.Finding) bool { return had[key{e.Field, e.Message}] })
}

// findingNode is the node a finding's field is on: jobs.<id> or jobs.<id>.<...>.
func findingNode(field string) string {
	rest, ok := strings.CutPrefix(field, "jobs.")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, ".["); i >= 0 {
		rest = rest[:i]
	}
	if !pipeline.IsNodeID(rest) {
		return ""
	}
	return rest
}

// CheckProposal checks a changeset and answers what the dialog suggests and says. Nothing is written.
func CheckProposal(ctx context.Context, in *ProposalInput) (*ProposalCheck, error) {
	p, err := prepareProposal(ctx, in)
	if err != nil {
		return nil, err
	}
	title, slugName := changesetSuggestion(in.Files, p.old)
	c := &ProposalCheck{Title: title}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.CIRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	branchRepo, branchGit := in.CIRepo, gitRepo
	if in.Fork {
		var fork *repo_model.Repository
		var why string
		if fork, c.Fork, why, err = proposalFork(ctx, in); err != nil {
			return nil, err
		} else if why != "" {
			return nil, &ProposalRefused{Message: why}
		}
		if fork != nil {
			forkGit, forkCloser, err := git.RepositoryFromContextOrOpen(ctx, fork)
			if err != nil {
				return nil, err
			}
			defer forkCloser.Close()
			branchRepo, branchGit = fork, forkGit
		}
	}
	if in.Draft {
		c.Base, c.Head, c.behind = in.CIRepo.DefaultBranch, p.draft.Head, p.draft.ProductionMoved()
	}
	if in.unsaved {
		c.Base, c.Branch, c.Head = in.CIRepo.DefaultBranch, in.CIRepo.DefaultBranch, p.ref.Commit
	} else if in.restore != nil {
		c.Base, c.Branch = in.CIRepo.DefaultBranch, putlive.RestoreBranch(in.Doer.ID)
	} else if in.Draft {
		c.Branch, c.DraftBranch = in.Branch, in.Branch
	} else if in.OwnDrafts {
		c.Branch, c.DraftBranch = putlive.DraftBranch(in.Doer.ID), putlive.DraftBranch(in.Doer.ID)
	} else if c.Branch, err = freeBranch(ctx, branchRepo, branchGit, branchPrefix(in.Files)+slugName); err != nil {
		return nil, err
	}
	var all map[string][]byte
	var tooLarge []string
	for _, f := range in.Files {
		fc := ProposalFileCheck{Path: f.Path, Op: f.Op, From: f.From}
		if kind := fileKind(f.Path); kind == kindNode || kind == kindMCP {
			if f.Op != "delete" {
				if all == nil {
					drafts := make(map[string]FileDraft, len(in.Files))
					for _, f := range in.Files {
						drafts[f.Path] = FileDraft{Op: f.Op, From: f.From, Content: string(f.Content)}
					}
					if all, tooLarge, err = effectiveFiles(ctx, in.CIRepo, p.ref.Commit, drafts); err != nil {
						return nil, err
					}
				}
				never := func(string) bool { return false }
				if kind == kindNode {
					fc.UsedBy, err = nodeFileUsers(all, tooLarge, f.Path, never)
				} else {
					fc.UsedBy, _, err = mcpServerUsers(all, tooLarge, f.Path, never)
				}
				if err != nil {
					return nil, err // validation passed, so every file reads
				}
				if fc.Triggers, fc.TriggersMore, err = nodeFileTriggers(ctx, in.Doer, in.CIRepo, p.ref, fc.UsedBy); err != nil {
					return nil, err
				}
			}
			fc.Changed = []string{}
		} else if f.Op != "create" {
			fc.Changed = changedNodes(f.Path, p.old[f.Path], f.Content).ids()
			if kind != kindWorkflow { // a workflow runs on its repo's own events, not from triggers
				if fc.Triggers, fc.TriggersMore, err = proposalTriggers(ctx, in.Doer, in.CIRepo, p.ref, f.at()); err != nil {
					return nil, err
				}
			}
		}
		if fc.Triggers == nil {
			fc.Triggers = []ProposalTrigger{} // the dialog lists them
		}
		if in.goesLive() { // the page has no changeset to draw the diff from
			fc.StartsOn, fc.StartsIn = p.starts.on[f.Path], p.starts.in[f.Path]
			if f.Op != "create" {
				fc.Original = new(string(p.old[f.Path]))
			}
			if f.Op != "delete" {
				fc.Content = new(string(f.Content))
			}
		}
		c.Files = append(c.Files, fc)
	}
	lands := in.Branch
	if in.goesLive() {
		lands = in.CIRepo.DefaultBranch
	}
	oks, err := anorak_model.ListNodeRunAsOKs(ctx, in.CIRepo.ID, anorak_model.RunAsOnBranch, lands, "", "") // where the change lands
	if err != nil {
		return nil, err
	}
	for _, ok := range oks {
		if ok.UserID != in.Doer.ID {
			c.OthersOKs++
		}
	}
	if !in.Fork && !in.goesLive() { // a fork's proposal can't add to the repo's branches, and a draft's is its own pull request
		if err := setBranchPull(ctx, in, gitRepo, p.files, c); err != nil {
			return nil, err
		}
	}
	if offered, err := saveOffered(ctx, in); err != nil {
		return nil, err
	} else if offered {
		why, err := branchSaveBlocked(ctx, in.CIRepo, gitRepo, in.Doer, in.Branch, p.files)
		if err != nil {
			return nil, err
		}
		c.Save = &ProposalCheckSave{CanSave: why == "", Why: why}
	}
	if !in.CIRepo.UnitEnabled(ctx, unit.TypePullRequests) && !in.unsaved {
		switch { // prepareProposal let it through when Save was offered; a pull request opened since takes it away
		case c.Save == nil:
			return nil, &ProposalRefused{Message: "pull requests are off in this repository"}
		case !c.Save.CanSave:
			return nil, &ProposalRefused{Message: "pull requests are off in this repository, and " + c.Save.Why}
		}
		c.PullsOff = true
	}
	return c, nil
}

// setBranchPull gives the check the open pull request from the page's branch into another branch of the CI repo, the
// lowest numbered of several (the commit lands in all of them), and whether the person may push there; none on the
// default branch.
func setBranchPull(ctx context.Context, in *ProposalInput, gitRepo *git.Repository, files []ProposalFile, c *ProposalCheck) error {
	if in.Branch == in.CIRepo.DefaultBranch {
		return nil
	}
	prs, err := issues_model.GetUnmergedPullRequestsByHeadInfo(ctx, in.CIRepo.ID, in.Branch)
	if err != nil {
		return err
	}
	prs = slices.DeleteFunc(prs, func(pr *issues_model.PullRequest) bool { return pr.BaseRepoID != in.CIRepo.ID })
	if len(prs) == 0 {
		return nil
	}
	pr := slices.MinFunc(prs, func(a, b *issues_model.PullRequest) int { return cmp.Compare(a.Index, b.Index) })
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	c.Pull = &ProposalCheckPull{Number: pr.Index, Title: pr.Issue.Title, URL: pullLink(in.CIRepo, pr.Index), CanPush: true}
	if err := checkOwnBranch(ctx, in); err != nil {
		c.Pull.CanPush, c.Pull.Why = false, err.Error()
		return nil
	}
	if err := files_service.VerifyBranchProtection(ctx, in.CIRepo, gitRepo, in.Doer, in.Branch, touchedPaths(files)); err != nil {
		refused, ok := errors.AsType[*ProposalFieldError](pushRefusal(err, in.Branch))
		if !ok {
			return err
		}
		c.Pull.CanPush, c.Pull.Why = false, refused.Message
	}
	return nil
}

func pullLink(repo *repo_model.Repository, index int64) string {
	return repo.HTMLURL() + fmt.Sprintf("/pulls/%d", index)
}

// touchedPaths are the paths a commit of the files writes or removes, both of a rename.
func touchedPaths(files []ProposalFile) []string {
	var out []string
	for _, f := range files {
		if f.From != "" {
			out = append(out, f.From)
		}
		out = append(out, f.Path)
	}
	return out
}

// pushRefusal says why protected branch rules keep the person from adding to branch, as field pull; other errors pass.
func pushRefusal(err error, branch string) error {
	var protected pull_service.ErrFilePathProtected
	switch {
	case files_service.IsErrUserCannotCommit(err):
		return &ProposalFieldError{Field: "pull", Message: "you can't push to " + branch + ", a protected branch: open a new pull request into it instead"}
	case errors.As(err, &protected):
		return &ProposalFieldError{Field: "pull", Message: protected.Path + " is protected on " + branch + ": open a new pull request into it instead"}
	}
	return err
}

// Propose writes the changeset as one commit by the person on a new branch from the page's branch and opens a pull
// request from it to that branch, or with AddToPull as one commit on the page's branch, which heads that pull request,
// or with Fork on a new branch of their fork.
func Propose(ctx context.Context, in *ProposalInput) (*ProposalPull, error) {
	title, err := proposalTitleOf(in.Title, in.AddToPull != 0 && !in.Fork || in.Save)
	if err != nil {
		return nil, err
	}
	if in.Draft { // a saved draft goes out with Promote
		return nil, util.ErrNotExist
	}
	p, err := prepareProposal(ctx, in)
	if err != nil {
		return nil, err
	}
	if in.Save {
		return saveToBranch(ctx, in, title, p)
	}
	if !in.CIRepo.UnitEnabled(ctx, unit.TypePullRequests) {
		return nil, &ProposalRefused{Message: "pull requests are off in this repository"}
	}
	if in.Fork {
		return proposeThroughFork(ctx, in, title, p)
	}
	if in.AddToPull != 0 {
		return addToPull(ctx, in, title, p)
	}
	if err := checkDraftBranch(ctx, in); err != nil {
		return nil, err
	}
	revalidate := func(ctx context.Context, head string, moved bool) error {
		if !moved {
			return nil
		}
		return validateChangeset(ctx, in.CIRepo, head, p.files) // the branch moved since the check
	}
	return writeProposal(ctx, in, title, p.ref.Commit, p.files, ReadPipelineSource, revalidate, nil, proposalBody(in.Files, p.old))
}

// proposalTitleOf checks the dialog's title, a commit message when adding to a pull request
func proposalTitleOf(title string, commit bool) (string, error) {
	title = strings.TrimSpace(title)
	switch {
	case title == "" && commit:
		return "", &ProposalFieldError{Field: "title", Message: "give the commit a message"}
	case title == "":
		return "", &ProposalFieldError{Field: "title", Message: "give the pull request a title"}
	case utf8.RuneCountInString(title) > maxProposalTitle:
		return "", &ProposalFieldError{Field: "title", Message: fmt.Sprintf("the title is over %d characters", maxProposalTitle)}
	case strings.ContainsAny(title, "\r\n"):
		return "", &ProposalFieldError{Field: "title", Message: "the title must be one line"}
	}
	return title, nil
}

// proposalReader reads a file at a commit, util.ErrNotExist when it isn't there
type proposalReader func(ctx context.Context, repo *repo_model.Repository, commit, path string) ([]byte, error)

// writeProposal writes files, checked at the commit base, as one commit by the person on in.NewBranch from in.Branch
// and opens a pull request from it to in.Branch. read reads them back at the new commit; revalidate checks what was
// written, moved when the branch had moved on from base. target, when set, checks right before the commit and again
// before the pull request that the proposal still goes where it was checked to go.
func writeProposal(ctx context.Context, in *ProposalInput, title, base string, files []ProposalFile, read proposalReader,
	revalidate func(ctx context.Context, head string, moved bool) error, target func(context.Context) error, body string,
) (*ProposalPull, error) {
	if target == nil {
		target = func(context.Context) error { return nil }
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.CIRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if err := checkNewBranch(ctx, in.CIRepo, gitRepo, in.NewBranch, in.Branch); err != nil {
		return nil, err
	}
	// a rename is a delete of the old path and a create of the new one: ChangeRepoFiles' own rename writes the old blob
	var deletes, rest []*files_service.ChangeRepoFile
	for _, f := range files {
		switch f.Op {
		case "delete", "rename":
			deletes = append(deletes, &files_service.ChangeRepoFile{Operation: "delete", TreePath: f.at(), SHA: f.Blob})
		}
		switch f.Op {
		case "update":
			rest = append(rest, &files_service.ChangeRepoFile{Operation: "update", TreePath: f.Path, SHA: f.Blob, ContentReader: bytes.NewReader(f.Content)})
		case "create", "rename":
			rest = append(rest, &files_service.ChangeRepoFile{Operation: "create", TreePath: f.Path, ContentReader: bytes.NewReader(f.Content)})
		}
	}
	changes := slices.Concat(deletes, rest)
	if err := target(ctx); err != nil {
		return nil, err
	}
	res, err := files_service.ChangeRepoFiles(ctx, in.CIRepo, in.Doer, &files_service.ChangeRepoFilesOptions{
		OldBranch: in.Branch,
		NewBranch: in.NewBranch,
		Message:   title,
		Files:     changes,
	})
	if err != nil {
		return nil, proposalWriteError(err)
	}
	head := res.Commit.SHA
	parent := base
	if len(res.Commit.Parents) > 0 {
		parent = res.Commit.Parents[0].SHA
	}
	if err := checkWritten(ctx, in.CIRepo, head, files, read, ": nothing was proposed"); err != nil {
		return nil, dropProposalBranch(ctx, in.Doer, in.CIRepo, gitRepo, in.NewBranch, head, err)
	}
	if err := revalidate(ctx, head, parent != base); err != nil {
		return nil, dropProposalBranch(ctx, in.Doer, in.CIRepo, gitRepo, in.NewBranch, head, err)
	}
	if err := target(ctx); err != nil {
		return nil, dropProposalBranch(ctx, in.Doer, in.CIRepo, gitRepo, in.NewBranch, head, err)
	}
	pr, err := openPull(ctx, in.Doer, in.CIRepo, in.CIRepo, in.NewBranch, in.Branch, parent, title, body)
	if err != nil { // NewPullRequest can fail after saving the pull request, which then stands with its branch
		saved, getErr := issues_model.GetUnmergedPullRequest(ctx, in.CIRepo.ID, in.CIRepo.ID, in.NewBranch, in.Branch, issues_model.PullRequestFlowGithub)
		switch {
		case getErr == nil:
			log.Error("%s proposal pull request %s#%d opened with an error: %v", logPrefix, in.CIRepo.FullName(), saved.Index, err)
			pr, err = saved, nil
		case !issues_model.IsErrPullRequestNotExist(getErr): // whether it was saved is unknown, so the branch stays
			return nil, proposalKept(in.NewBranch, err, getErr)
		}
	}
	if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
		err = &ProposalRefused{Message: "the repository doesn't take a pull request from you"}
	}
	if err != nil {
		return nil, dropProposalBranch(ctx, in.Doer, in.CIRepo, gitRepo, in.NewBranch, head, err)
	}
	return &ProposalPull{Number: pr.Index, URL: in.CIRepo.HTMLURL() + fmt.Sprintf("/pulls/%d", pr.Index)}, nil
}

// addToPull writes the changeset, checked at the head p.ref, as one commit by the person on the page's branch, which
// heads the open pull request in.AddToPull, and answers that pull request.
func addToPull(ctx context.Context, in *ProposalInput, message string, p *proposal) (*ProposalPull, error) {
	if in.Branch == in.CIRepo.DefaultBranch {
		return nil, &ProposalFieldError{Field: "pull", Message: "changes to " + in.Branch + " go out as a new pull request"}
	}
	if err := checkOwnBranch(ctx, in); err != nil {
		return nil, err
	}
	if err := pullStillOpen(ctx, in); err != nil {
		return nil, err
	}
	head, err := commitOnBranch(ctx, in.Doer, in.CIRepo, in.Branch, message, p.ref.Commit, p.files, func(ctx context.Context) error { return pullStillOpen(ctx, in) })
	if err != nil {
		return nil, err
	}
	if err := checkWritten(ctx, in.CIRepo, head, p.files, ReadPipelineSource, ""); err != nil { // can't differ, as written
		what := err.Error()
		if _, refused := errors.AsType[*ProposalRefused](err); !refused {
			what = "reading it back failed: " + what
		}
		return nil, &ProposalRefused{Message: fmt.Sprintf("your commit %s was added to %s and pull request #%d, but %s; check the pull request", util.TruncateRunes(head, 10), in.Branch, in.AddToPull, what)}
	}
	return &ProposalPull{Number: in.AddToPull, URL: pullLink(in.CIRepo, in.AddToPull), Added: true}, nil
}

// checkOwnBranch refuses adding to the page's branch for someone who may only save their own drafts, unless it's theirs.
func checkOwnBranch(ctx context.Context, in *ProposalInput) error {
	if !in.OwnDrafts {
		return nil
	}
	own, err := putlive.IsOwnBranch(ctx, in.CIRepo.ID, in.Doer.ID, in.Branch)
	if err != nil || own {
		return err
	}
	return &ProposalFieldError{Field: "pull", Message: "you can add only to your own draft and your agent tasks' branches here: open a new pull request from your draft instead"}
}

// checkDraftBranch keeps someone who may only save their own drafts to their draft branch as the new branch, made once.
func checkDraftBranch(ctx context.Context, in *ProposalInput) error {
	if !in.OwnDrafts {
		return nil
	}
	draft := putlive.DraftBranch(in.Doer.ID)
	if in.NewBranch != draft {
		return &ProposalFieldError{Field: "branch", Message: "your changes here go to your own draft, " + draft}
	}
	if exists, err := git_model.IsBranchExist(ctx, in.CIRepo.ID, draft); err != nil {
		return err
	} else if exists {
		return &ProposalFieldError{Field: "branch", Message: "you have a draft already, " + draft + ": open it and add your changes there"}
	}
	return nil
}

// pullStillOpen checks that pull request in.AddToPull is open from the page's branch into another of the CI repo's.
func pullStillOpen(ctx context.Context, in *ProposalInput) error {
	pr, err := issues_model.GetPullRequestByIndex(ctx, in.CIRepo.ID, in.AddToPull)
	if err != nil && !issues_model.IsErrPullRequestNotExist(err) {
		return err
	}
	if err != nil || pr.HasMerged || pr.Issue.IsClosed || pr.Flow != issues_model.PullRequestFlowGithub || pr.HeadRepoID != in.CIRepo.ID || pr.HeadBranch != in.Branch {
		return &ProposalFieldError{Field: "pull", Message: fmt.Sprintf("pull request #%d was closed or merged, or no longer comes from %s: open a new pull request instead", in.AddToPull, in.Branch)}
	}
	return nil
}

// commitOnBranch writes files, checked at the commit base, as one commit by doer on repo's branch on top of base. The
// tree is base's with the files and the push only fast-forwards, so nothing lands that wasn't checked, and a branch that
// moved since refuses it. target runs right before the push.
func commitOnBranch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, message, base string, files []ProposalFile, target func(context.Context) error) (string, error) {
	moved := &ProposalRefused{Message: branch + " moved on while your changes were being added, so nothing was added: try again"}
	return commitOnto(ctx, doer, repo, branch, branch, message, base, files, target, moved)
}

// commitOnto is commitOnBranch with the commit pushed to branch to: the same branch, or a new one, which a branch of
// that name made since refuses with moved too.
func commitOnto(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, to, message, base string, files []ProposalFile, target func(context.Context) error, moved error) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	if err := files_service.VerifyBranchProtection(ctx, repo, gitRepo, doer, to, touchedPaths(files)); err != nil {
		return "", pushRefusal(err, to)
	}
	baseCommit, err := gitRepo.GetCommit(ctx, base)
	if err != nil {
		return "", err
	}
	t, err := files_service.NewTemporaryUploadRepository(repo)
	if err != nil {
		return "", err
	}
	defer t.Close()
	if err := t.Clone(ctx, branch, true); git.IsErrBranchNotExist(err) {
		return "", moved
	} else if err != nil {
		return "", err
	}
	if at, err := t.GetBranchCommit(ctx, branch); err != nil {
		return "", err
	} else if at.ID.String() != base {
		return "", moved
	}
	if err := t.SetDefaultIndex(ctx); err != nil {
		return "", err
	}
	for _, f := range files {
		if f.Op == "delete" || f.Op == "rename" {
			if err := t.RemoveFilesFromIndex(ctx, f.at()); err != nil {
				return "", err
			}
		}
		if f.Op == "delete" {
			continue
		}
		mode := git.EntryModeBlob
		if f.Op == "update" { // keeps an executable bit
			entry, err := baseCommit.GetTreeEntryByPath(ctx, gitRepo, f.Path)
			if err != nil {
				return "", err
			}
			mode = entry.Mode()
		}
		hash, err := t.HashObjectAndWrite(ctx, bytes.NewReader(f.Content))
		if err != nil {
			return "", err
		}
		if err := t.AddObjectToIndex(ctx, mode.String(), hash, f.Path); err != nil {
			return "", err
		}
	}
	tree, err := t.WriteTree(ctx)
	if err != nil {
		return "", err
	}
	commit, err := t.CommitTree(ctx, &files_service.CommitTreeUserOptions{ParentCommitID: base, TreeHash: tree, CommitMessage: message, DoerUser: doer})
	if err != nil {
		return "", err
	}
	if err := target(ctx); err != nil {
		return "", err
	}
	if err := t.Push(ctx, doer, commit, to, false); err != nil {
		return "", addPushError(err, moved)
	}
	return commit, nil
}

// addPushError says why git refused the fast-forward push of an added commit: the branch moved (non-fast-forward,
// fetch first), or a hook refused it.
func addPushError(err, moved error) error {
	rejected, isRejected := errors.AsType[*git.ErrPushRejected](err)
	switch {
	case git.IsErrPushOutOfDate(err), isRejected && !strings.Contains(rejected.StdErr, "[remote rejected]"):
		return moved
	case isRejected:
		return &ProposalRefused{Message: "the repository refused the commit: " + strings.TrimSpace(rejected.Message)}
	}
	return err
}

// checkWritten reads every file back at the new commit: the pull request must hold exactly the drafts. after ends a
// refusal's message.
func checkWritten(ctx context.Context, ciRepo *repo_model.Repository, head string, files []ProposalFile, read proposalReader, after string) error {
	for _, f := range files {
		if f.Op == "delete" || f.Op == "rename" {
			if _, err := read(ctx, ciRepo, head, f.at()); !errors.Is(err, util.ErrNotExist) {
				return &ProposalRefused{Message: f.at() + " is still there" + after}
			}
		}
		if f.Op == "delete" {
			continue
		}
		got, err := read(ctx, ciRepo, head, f.Path)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
		if err != nil || !bytes.Equal(got, f.Content) {
			return &ProposalRefused{Message: f.Path + " didn't come out as the draft" + after}
		}
	}
	return nil
}

// proposalBody says what the pull request changes: "adds `a.yaml`; changes `b.yaml` (x, y)".
func proposalBody(files []ProposalFile, old map[string][]byte) string {
	parts := make([]string, 0, len(files))
	for _, f := range files {
		switch f.Op {
		case "create":
			parts = append(parts, "adds `"+f.Path+"`")
			continue
		case "delete":
			parts = append(parts, "removes `"+f.Path+"`")
			continue
		case "rename":
			parts = append(parts, "renames `"+f.From+"` to `"+f.Path+"`")
			continue
		}
		part := "changes `" + f.Path + "`"
		if ids := changedNodes(f.Path, old[f.Path], f.Content).ids(); len(ids) > 0 {
			part += " (" + strings.Join(ids, ", ") + ")"
		}
		parts = append(parts, part)
	}
	return "Proposed from the Pipelines tab: " + strings.Join(parts, "; ") + "."
}

// changesetSuggestion suggests the title and the branch name after pipeline/: one file's change as its own rules say,
// several files by their names or count.
func changesetSuggestion(files []ProposalFile, old map[string][]byte) (string, string) {
	if len(files) == 1 && (fileKind(files[0].Path) == kindNode || fileKind(files[0].Path) == kindMCP) {
		f := files[0]
		sc, fallback := "nodes", "node-file"
		if fileKind(f.Path) == kindMCP {
			sc, fallback = "mcp", "mcp-server"
		}
		verb := map[string]string{"create": "add", "delete": "delete", "rename": "rename"}[f.Op]
		verb = cmp.Or(verb, "update")
		title := fmt.Sprintf("ci(%s): %s %s", sc, verb, fileStem(f.Path))
		if f.Op == "rename" {
			title = fmt.Sprintf("ci(%s): rename %s to %s", sc, fileStem(f.From), fileStem(f.Path))
		}
		branch := slug(fileStem(f.Path))
		if f.Op != "update" {
			branch = slug(verb + "-" + fileStem(f.Path))
		}
		return clipTitle(title), cmp.Or(branch, fallback)
	}
	if len(files) == 1 {
		f := files[0]
		stem := cmp.Or(scope(fileStem(f.Path)), "pipelines")
		switch f.Op {
		case "create":
			return clipTitle(fmt.Sprintf("ci(%s): add %s", stem, path.Base(f.Path))), cmp.Or(slug("add-"+fileStem(f.Path)), "add-file")
		case "delete":
			return clipTitle(fmt.Sprintf("ci(%s): remove %s", stem, path.Base(f.Path))), cmp.Or(slug("remove-"+fileStem(f.Path)), "remove-file")
		case "rename":
			return clipTitle(fmt.Sprintf("ci(%s): rename %s to %s", stem, path.Base(f.From), path.Base(f.Path))), cmp.Or(slug("rename-"+fileStem(f.Path)), "rename-file")
		}
		changes := changedNodes(f.Path, old[f.Path], f.Content)
		return proposalTitle(f.Path, changes), branchSlug(f.Path, changes)
	}
	slugName := fmt.Sprintf("update-%d-files", len(files))
	if len(files) > 3 {
		return fmt.Sprintf("ci(pipelines): update %d files", len(files)), slugName
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, path.Base(f.Path))
	}
	return clipTitle("ci(pipelines): update " + andList(names)), slugName
}

// branchPrefix starts a proposal's branch name: workflow/ for changes to workflow files only, else pipeline/.
func branchPrefix(files []ProposalFile) string {
	for _, f := range files {
		if fileKind(f.Path) != kindWorkflow {
			return "pipeline/"
		}
	}
	return "workflow/"
}

func clipTitle(t string) string {
	if utf8.RuneCountInString(t) > maxProposalTitle {
		return string([]rune(t)[:maxProposalTitle])
	}
	return t
}

// dropProposalBranch deletes the branch of repo a proposal pushed, only while it still holds just that push (git compares and
// deletes in one step) and no open pull request uses it, so the name is free again; a branch it can't delete for
// another reason is named in the error.
func dropProposalBranch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, gitRepo *git.Repository, branch, head string, cause error) error {
	if err := repo_service.CanDeleteBranch(ctx, repo, branch, doer); err != nil {
		return proposalKept(branch, cause, err)
	}
	if used, err := issues_model.HasUnmergedPullRequestsByHeadInfo(ctx, repo.ID, branch); err != nil || used {
		if err != nil {
			log.Error("%s open pull requests from proposal branch %s of %s: %v", logPrefix, branch, repo.FullName(), err)
		}
		return cause // someone's open pull request uses it, or that's unknown: the branch stays
	}
	if _, _, err := gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(git.BranchPrefix+branch, head).WithRepo(repo).RunStdString(ctx); err != nil {
		return proposalKept(branch, cause, errors.New("it has moved on since"))
	}
	if err := repo_service.SyncBranchesToDB(ctx, repo, doer.ID, gitRepo, []string{branch}); err != nil { // from git as it is now, under the sync's lock
		log.Error("%s sync proposal branch %s of %s: %v", logPrefix, branch, repo.FullName(), err)
	}
	if err := repo_service.PushUpdates(&repo_module.PushUpdateOptions{
		RefFullName: git.RefNameFromBranch(branch), OldCommitID: head, NewCommitID: git.ObjectFormatFromName(repo.ObjectFormatName).EmptyObjectID().String(),
		PusherID: doer.ID, PusherName: doer.Name, RepoUserName: repo.OwnerName, RepoName: repo.Name,
	}); err != nil {
		log.Error("%s report the deleted proposal branch %s of %s: %v", logPrefix, branch, repo.FullName(), err)
	}
	return cause
}

func proposalKept(branch string, cause, why error) error {
	return &ProposalRefused{Message: fmt.Sprintf("the branch %s was pushed but the pull request didn't open (%v); the branch is kept (%v): open the pull request from it", branch, cause, why)}
}

// proposalWriteError says why the branch couldn't be pushed, in the dialog's terms.
func proposalWriteError(err error) error {
	switch {
	case errors.As(err, new(pull_service.ErrSHADoesNotMatch)):
		var e pull_service.ErrSHADoesNotMatch
		errors.As(err, &e)
		return &ProposalStale{File: e.Path, Message: ErrProposalStale.Error()}
	case errors.As(err, new(files_service.ErrRepoFileAlreadyExists)):
		var e files_service.ErrRepoFileAlreadyExists
		errors.As(err, &e)
		return &ProposalStale{File: e.Path, Message: "a file at this path now exists"}
	case git_model.IsErrBranchAlreadyExists(err):
		return &ProposalFieldError{Field: "branch", Message: "a branch with this name exists: pick another name"}
	case git.IsErrPushRejected(err):
		var rejected *git.ErrPushRejected
		errors.As(err, &rejected)
		return &ProposalRefused{Message: "the repository refused the branch: " + strings.TrimSpace(rejected.Message)}
	case errors.As(err, new(pull_service.ErrFilePathProtected)):
		return &ProposalRefused{Message: "this file is protected in the repository"}
	}
	return err
}

// checkNewBranch refuses a branch name that isn't a new branch git can create.
func checkNewBranch(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, name, base string) error {
	field := func(msg string) error { return &ProposalFieldError{Field: "branch", Message: msg} }
	switch {
	case name == "":
		return field("give the new branch a name")
	case name == base:
		return field("the new branch must differ from " + base)
	case len(name) > maxProposalBranch:
		return field(fmt.Sprintf("the branch name is over %d characters", maxProposalBranch))
	case strings.HasPrefix(name, "-") || !git.IsValidRefPattern(name):
		return field("this isn't a valid branch name")
	}
	taken, err := branchTaken(ctx, repo, gitRepo, name)
	if err != nil {
		return err
	}
	if taken {
		return field("a branch or tag with this name exists, or a branch is named like one of its folders: pick another name")
	}
	return nil
}

// branchTaken says whether creating name would clash: an existing branch or tag of that name, a branch named like one
// of its folders (a for a/b), or branches inside it (a/b for a).
func branchTaken(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, name string) (bool, error) {
	if exist, err := git_model.IsBranchExist(ctx, repo.ID, name); err != nil || exist {
		return exist, err
	}
	if gitRepo.IsTagExist(ctx, name) {
		return true, nil
	}
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		if exist, err := git_model.IsBranchExist(ctx, repo.ID, name[:i]); err != nil || exist {
			return exist, err
		}
	}
	out, _, err := gitcmd.NewCommand("for-each-ref", "--count=1", "--format=%(refname)").AddDynamicArguments(git.BranchPrefix + name).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// freeBranch is the first of name, name-2 … name-20 that's free, else name, which the dialog then refuses.
func freeBranch(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, name string) (string, error) {
	for i := 1; i <= 20; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d", name, i)
		}
		taken, err := branchTaken(ctx, repo, gitRepo, candidate)
		if err != nil || !taken {
			return candidate, err
		}
	}
	return name, nil
}

// proposalTriggers are the triggers that run the file, its own and those of the files calling it, from code repos the
// viewer can read, as the Pipelines tab shows them.
func proposalTriggers(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, ref PipelineRef, file string) ([]ProposalTrigger, int, error) {
	files, err := ListPipelineFiles(ctx, ciRepo, ref.Commit)
	if err != nil {
		return nil, 0, err
	}
	callers := files.CalledBy[file]
	runs, err := ListPipelineFileRuns(ctx, doer, ciRepo, nil, append([]string{file}, callers...))
	if err != nil {
		return nil, 0, err
	}
	var out []ProposalTrigger
	add := func(f, via string) {
		if runs[f] == nil {
			return
		}
		for _, t := range runs[f].Triggers {
			if via == "" && t.Trigger.File == f {
				continue // the file's own start rule, which the dialog shows as Starts on
			}
			out = append(out, classifyTrigger(t.Repo.FullName(), t.Trigger, via, ref.Name, ciRepo.DefaultBranch))
		}
	}
	add(file, "")
	for _, c := range callers {
		add(c, c)
	}
	if len(out) > maxProposalTriggers {
		return out[:maxProposalTriggers], len(out) - maxProposalTriggers, nil
	}
	return out, 0, nil
}

// nodeFileTriggers are the triggers that run the files using a node file, each by way of its file.
func nodeFileTriggers(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, ref PipelineRef, users []FileCaller) ([]ProposalTrigger, int, error) {
	var out []ProposalTrigger
	more := 0
	seen := map[string]bool{}
	for _, u := range users {
		if seen[u.File] {
			continue
		}
		seen[u.File] = true
		ts, n, err := proposalTriggers(ctx, doer, ciRepo, ref, u.File)
		if err != nil {
			return nil, 0, err
		}
		for _, t := range ts {
			t.Via = cmp.Or(t.Via, u.File)
			out = append(out, t)
		}
		more += n
	}
	if len(out) > maxProposalTriggers {
		return out[:maxProposalTriggers], more + len(out) - maxProposalTriggers, nil
	}
	return out, more, nil
}

// classifyTrigger says how a trigger picks up a change merged into branch.
func classifyTrigger(repo string, t *anorak_model.Trigger, via, branch, defaultBranch string) ProposalTrigger {
	pt := ProposalTrigger{Repo: repo, Trigger: t.Name, Via: via, Ref: t.CIRef}
	switch t.CIRefType {
	case anorak_model.CIRefTag:
		pt.Kind = "tag"
	case anorak_model.CIRefNewestTag:
		pt.Kind = "newest_tag"
	case anorak_model.CIRefVersion:
		pt.Kind = "version"
		if t.AskUpdates {
			pt.Kind = "version_ask"
		}
	default:
		if pt.Ref == "" {
			pt.Ref = defaultBranch
		}
		pt.Kind = "other_branch"
		if pt.Ref == branch {
			pt.Kind = "same_branch"
		}
	}
	return pt
}

// nodeChange is how a proposal changes one node.
type nodeChange struct {
	ID      string
	Added   bool
	Removed bool
	Keys    []string // changed keys, inputs by their name
}

type fileChanges struct {
	Nodes     []nodeChange
	FileLevel bool // keys outside jobs: changed
}

func (c fileChanges) ids() []string {
	ids := make([]string, 0, len(c.Nodes))
	for _, n := range c.Nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// changedNodes compares two versions of a pipeline file node by node, in the new file's order then removed nodes.
func changedNodes(file string, old, cur []byte) fileChanges {
	var o, n struct {
		Jobs  map[string]map[string]any `yaml:"jobs"`
		Other map[string]any            `yaml:",inline"`
	}
	_ = yaml.Unmarshal(old, &o)
	_ = yaml.Unmarshal(cur, &n)
	var c fileChanges
	c.FileLevel = !reflect.DeepEqual(o.Other, n.Other)
	var order []string
	if g, _ := pipeline.ParseGraph(file, cur); g != nil {
		for _, node := range g.Nodes {
			order = append(order, node.ID)
		}
	}
	for id := range n.Jobs {
		if !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	var removed []string
	for id := range o.Jobs {
		if _, ok := n.Jobs[id]; !ok {
			removed = append(removed, id)
		}
	}
	slices.Sort(removed)
	for _, id := range order {
		nj, ok := n.Jobs[id]
		if !ok {
			continue
		}
		oj, had := o.Jobs[id]
		if !had {
			c.Nodes = append(c.Nodes, nodeChange{ID: id, Added: true})
			continue
		}
		if keys := changedKeys(nodeKeys(oj), nodeKeys(nj)); len(keys) > 0 {
			c.Nodes = append(c.Nodes, nodeChange{ID: id, Keys: keys})
		}
	}
	for _, id := range removed {
		c.Nodes = append(c.Nodes, nodeChange{ID: id, Removed: true})
	}
	return c
}

// nodeKeys flattens a job as the form shows it: its keys, with the inputs of a workflow or built-in node one by one.
func nodeKeys(job map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range job {
		switch k {
		case "with":
			if m, ok := v.(map[string]any); ok {
				for ik, iv := range m {
					out["with."+ik] = iv
				}
				continue
			}
		case "steps":
			if list, ok := v.([]any); ok {
				rest := make([]any, len(list))
				for i, s := range list {
					rest[i] = s
					m, ok := s.(map[string]any)
					uses, _ := m["uses"].(string)
					if _, builtin := pipeline.BuiltinKind(uses); !ok || !builtin {
						continue
					}
					stepRest := map[string]any{}
					for sk, sv := range m {
						if sk != "with" {
							stepRest[sk] = sv
						}
					}
					if with, ok := m["with"].(map[string]any); ok {
						for ik, iv := range with {
							out["with."+ik] = iv
						}
					}
					rest[i] = stepRest
				}
				out[k] = rest
				continue
			}
		}
		out[k] = v
	}
	return out
}

func changedKeys(old, cur map[string]any) []string {
	var keys []string
	for k, v := range cur {
		if ov, ok := old[k]; !ok || !reflect.DeepEqual(ov, v) {
			keys = append(keys, k)
		}
	}
	for k := range old {
		if _, ok := cur[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for i, k := range keys {
		keys[i] = strings.TrimPrefix(k, "with.")
	}
	return slices.Compact(keys)
}

func fileStem(file string) string {
	base := path.Base(file)
	return strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml")
}

var slugJunk = regexp.MustCompile(`[^a-z0-9._-]+`)

// slug makes s a branch name part: lower case, other characters as -, at most maxBranchSlug long.
func slug(s string) string {
	s = slugJunk.ReplaceAllString(strings.ToLower(s), "-")
	if len(s) > maxBranchSlug {
		s = s[:maxBranchSlug]
	}
	return strings.Trim(s, "-._")
}

// branchSlug suggests the new branch's name after pipeline/: the node and its one changed key, the node, or the file.
func branchSlug(file string, c fileChanges) string {
	s := ""
	if len(c.Nodes) == 1 && !c.FileLevel {
		n := c.Nodes[0]
		s = n.ID
		if len(n.Keys) == 1 {
			s += "-" + n.Keys[0]
		}
	}
	return cmp.Or(slug(s), slug(fileStem(file)), "change")
}

// proposalTitle suggests a Conventional Commits title for the change.
func proposalTitle(file string, c fileChanges) string {
	stem := cmp.Or(scope(fileStem(file)), "pipelines")
	var t string
	switch {
	case c.FileLevel || len(c.Nodes) == 0:
		t = fmt.Sprintf("ci(%s): update %s", stem, path.Base(file))
	case len(c.Nodes) == 1 && c.Nodes[0].Added:
		t = fmt.Sprintf("ci(%s): add the %s node", stem, c.Nodes[0].ID)
	case len(c.Nodes) == 1 && c.Nodes[0].Removed:
		t = fmt.Sprintf("ci(%s): remove the %s node", stem, c.Nodes[0].ID)
	case len(c.Nodes) == 1:
		n := c.Nodes[0]
		sc := cmp.Or(scope(n.ID), stem)
		if len(n.Keys) > 3 || len(n.Keys) == 0 {
			t = fmt.Sprintf("ci(%s): edit the %s node", sc, n.ID)
		} else {
			t = fmt.Sprintf("ci(%s): change %s", sc, andList(n.Keys))
		}
	case len(c.Nodes) <= 3:
		t = fmt.Sprintf("ci(%s): change %s", stem, andList(c.ids()))
	default:
		t = fmt.Sprintf("ci(%s): change %d nodes", stem, len(c.Nodes))
	}
	return clipTitle(t)
}

var scopeJunk = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// scope makes s a Conventional Commits scope: no spaces, parentheses or other punctuation.
func scope(s string) string {
	return strings.Trim(scopeJunk.ReplaceAllString(s, "-"), "-")
}

func andList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
