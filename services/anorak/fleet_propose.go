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
	"regexp"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

var fleetNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`) // runnerfleet's template names

const (
	maxFleetProposalFiles = runnerfleet.MaxTemplates + 2
	maxFleetEditOps       = 100
)

// fleetPullInput is fleet files to open as a pull request into the fleet repo's default branch, for a deploy whose
// default branch takes no direct commit: the head they were read at, their blobs there, the new branch and title.
type fleetPullInput struct {
	Doer      *user_model.User
	RepoID    int64
	Branch    string
	Files     []ProposalFile // create, update or delete of runners/fleet.yaml and runners/templates/<name>.yaml
	NewBranch string
	Title     string
	Commit    string // the default branch's head the files were read at, which must still be the head
}

type fleetProposal struct {
	repo   *repo_model.Repository
	commit string
	files  []ProposalFile // in write order
	old    map[string][]byte
	fleet  *runnerfleet.Fleet
}

// fleetFilePath reports whether p is a file the Fleet page edits, and the template it is, "" for fleet.yaml
func fleetFilePath(p string) (template string, ok bool) {
	if p == runnerfleet.FleetFile {
		return "", true
	}
	name, ok := strings.CutSuffix(strings.TrimPrefix(p, runnerfleet.TemplatesDir+"/"), ".yaml")
	if !ok || !strings.HasPrefix(p, runnerfleet.TemplatesDir+"/") || strings.Contains(name, "/") {
		return "", false
	}
	return name, fleetNameRE.MatchString(name)
}

func prepareFleetProposal(ctx context.Context, in *fleetPullInput) (*fleetProposal, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil || gone {
		return nil, util.ErrNotExist
	}
	if repo.ID != in.RepoID || repo.DefaultBranch != in.Branch {
		return nil, errFleetTargetStale()
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, in.Doer)
	if err != nil {
		return nil, err
	}
	switch {
	case repo.IsArchived:
		return nil, &ProposalRefused{Message: "the fleet repository is archived"}
	case !perm.CanWrite(unit.TypeCode):
		return nil, &ProposalRefused{Message: "you can't write to the fleet repository"}
	case !repo.UnitEnabled(ctx, unit.TypePullRequests):
		return nil, &ProposalRefused{Message: "pull requests are off in this repository"}
	case repo.IsEmpty:
		return nil, &ProposalRefused{Message: "the fleet repository has no commits yet: push a first commit to its default branch"}
	}
	if err := checkFleetFiles(in.Files, "propose"); err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	p := &fleetProposal{repo: repo, commit: commit.ID.String()}
	if in.Commit != "" && p.commit != in.Commit {
		return nil, fleetMoved(repo)
	}
	if p.files, p.old, err = fleetChangeset(ctx, gitRepo, commit, repo.DefaultBranch, in.Files, false); err != nil {
		return nil, err
	}
	entries, err := fleetEntries(ctx, gitRepo, commit)
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		return nil, &ProposalInvalid{Findings: fleetFindings(problems)}
	} else if err != nil {
		return nil, err
	}
	fleet, problems := runnerfleet.Load(overlayFleetEntries(entries, p.files))
	if problems != nil {
		return nil, &ProposalInvalid{Findings: fleetFindings(problems)}
	}
	if err := checkFleetRecipes(ctx, gitRepo, commit, fleet); err != nil {
		if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
			return nil, &ProposalInvalid{Findings: fleetFindings(problems)}
		}
		return nil, err
	}
	p.fleet = fleet
	return p, nil
}

// checkFleetFiles checks a changeset of the Fleet page's files, before anything is read: verb is what it is for
func checkFleetFiles(files []ProposalFile, verb string) error {
	switch {
	case len(files) == 0:
		return &ProposalFieldError{Field: "content", Message: "there is nothing to " + verb}
	case len(files) > maxFleetProposalFiles:
		return &ChangesetError{Message: fmt.Sprintf("the changes hold over %d files", maxFleetProposalFiles)}
	}
	seen := map[string]bool{}
	for _, f := range files {
		_, isFleetFile := fleetFilePath(f.Path)
		switch {
		case seen[f.Path]:
			return &ChangesetError{Message: f.Path + " is in the changes twice"}
		case !isFleetFile:
			return &ChangesetError{Message: f.Path + " isn't runners/fleet.yaml or runners/templates/<name>.yaml"}
		case f.Op != "create" && f.Op != "update" && f.Op != "delete" || f.From != "":
			return &ChangesetError{Message: f.Path + ": the Fleet page creates, updates and deletes files"}
		case len(f.Content) > runnerfleet.MaxFileSize:
			return &ProposalFieldError{Field: "content", Message: f.Path + " is over 64 KiB"}
		}
		seen[f.Path] = true
	}
	return nil
}

// fleetChangeset checks each file against branch's commit: a new path free, a changed or deleted file the blob it
// started from. A file left as it is refuses it, or with dropSame is left out. The files come back in write order, with
// the old text of each.
func fleetChangeset(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, branch string, files []ProposalFile, dropSame bool) ([]ProposalFile, map[string][]byte, error) {
	old := map[string][]byte{}
	out := make([]ProposalFile, 0, len(files))
	for _, f := range files {
		te, err := commit.GetTreeEntryByPath(ctx, gitRepo, f.Path)
		if err != nil && !git.IsErrNotExist(err) {
			return nil, nil, err
		}
		exists := err == nil
		switch {
		case f.Op == "create" && exists:
			return nil, nil, &ProposalStale{File: f.Path, Message: "a file or folder at this path now exists on " + branch}
		case f.Op == "create":
			out = append(out, f)
			continue
		case !exists || entryKind(te) != runnerfleet.EntryFile:
			return nil, nil, &ProposalStale{File: f.Path, Message: f.Path + " was removed from " + branch}
		case te.ID.String() != f.Blob:
			return nil, nil, &ProposalStale{File: f.Path, Message: ErrProposalStale.Error()}
		}
		text, err := te.Blob(gitRepo).GetBlobBytes(ctx, runnerfleet.MaxFileSize+1)
		if err != nil {
			return nil, nil, err
		}
		if f.Op == "update" && bytes.Equal(text, f.Content) {
			if dropSame {
				continue
			}
			return nil, nil, &ProposalFieldError{Field: "content", Message: "there is nothing to propose in " + f.Path + ": the draft is the file as it is"}
		}
		old[f.Path] = text
		out = append(out, f)
	}
	slices.SortStableFunc(out, func(a, b ProposalFile) int {
		return cmp.Or(cmp.Compare(opOrder[a.Op], opOrder[b.Op]), cmp.Compare(a.Path, b.Path))
	})
	return out, old, nil
}

func errFleetTargetStale() error {
	return &ProposalStale{File: runnerfleet.Dir, Message: "the fleet repository or its default branch changed since your edits started: open the editor again"}
}

// checkFleetTarget rechecks that repoID is still the fleet repository with branch its default branch
func checkFleetTarget(ctx context.Context, repoID int64, branch string) error {
	id, err := anorak_model.GetFleetRepoID(ctx, 0)
	if err != nil {
		return err
	} else if id != repoID {
		return errFleetTargetStale()
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return errFleetTargetStale()
	} else if err != nil {
		return err
	}
	if repo.DefaultBranch != branch {
		return errFleetTargetStale()
	}
	return nil
}

// overlayFleetEntries lays the drafts over the entries of runners/ at the commit
func overlayFleetEntries(entries []runnerfleet.Entry, files []ProposalFile) []runnerfleet.Entry {
	drafts := map[string]ProposalFile{}
	for _, f := range files {
		drafts[f.Path] = f
	}
	out := make([]runnerfleet.Entry, 0, len(entries)+len(files)+2)
	have := map[string]bool{}
	for _, e := range entries {
		if f, ok := drafts[e.Path]; ok {
			if f.Op == "delete" {
				continue
			}
			e.Data, e.Size = f.Content, int64(len(f.Content))
		}
		out = append(out, e)
		have[e.Path] = true
	}
	for _, f := range files {
		if f.Op == "delete" || have[f.Path] {
			continue
		}
		for _, dir := range []string{runnerfleet.Dir, path.Dir(f.Path)} {
			if !have[dir] {
				out = append(out, runnerfleet.Entry{Path: dir, Kind: runnerfleet.EntryDir})
				have[dir] = true
			}
		}
		out = append(out, runnerfleet.Entry{Path: f.Path, Kind: runnerfleet.EntryFile, Size: int64(len(f.Content)), Data: f.Content})
	}
	return out
}

// fleetFindings are the fleet's problems as the editor shows them on its fields: a template file's on its template, a
// fleet.yaml count's on the template it counts
func fleetFindings(errs runnerfleet.Errors) []ProposalFinding {
	out := make([]ProposalFinding, 0, len(errs))
	for _, e := range errs {
		f := ProposalFinding{File: e.File, Line: e.Line, Field: e.Field, Message: e.Message}
		if name, ok := fleetFilePath(e.File); ok && name != "" {
			f.Node = name
		} else if e.File == runnerfleet.FleetFile {
			f.Node = e.Field
		}
		out = append(out, f)
	}
	return out
}

// validateFleetAt reads the fleet at a commit as the default branch's head would be read
func validateFleetAt(ctx context.Context, repo *repo_model.Repository, commitSHA string) error {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return err
	}
	entries, err := fleetEntries(ctx, gitRepo, commit)
	if err == nil {
		if fleet, problems := runnerfleet.Load(entries); problems != nil {
			err = problems
		} else {
			err = checkFleetRecipes(ctx, gitRepo, commit, fleet)
		}
	}
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		return &ProposalInvalid{Findings: fleetFindings(problems)}
	}
	return err
}

// readFleetFile reads a fleet file at a commit, util.ErrNotExist when it isn't there
func readFleetFile(ctx context.Context, repo *repo_model.Repository, commitSHA, p string) ([]byte, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	te, err := commit.GetTreeEntryByPath(ctx, gitRepo, p)
	if git.IsErrNotExist(err) {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	if entryKind(te) != runnerfleet.EntryFile {
		return nil, util.ErrNotExist
	}
	return te.Blob(gitRepo).GetBlobBytes(ctx, runnerfleet.MaxFileSize+1)
}

// openFleetPull writes the files as one commit by the person on a new branch from the fleet repository's default branch
// and opens a pull request from it. What was written is read and validated again at its commit.
func openFleetPull(ctx context.Context, in *fleetPullInput) (*ProposalPull, error) {
	title, err := proposalTitleOf(in.Title, false)
	if err != nil {
		return nil, err
	}
	p, err := prepareFleetProposal(ctx, in)
	if err != nil {
		return nil, err
	}
	pin := &ProposalInput{Doer: in.Doer, CIRepo: p.repo, Branch: p.repo.DefaultBranch, Files: in.Files, NewBranch: in.NewBranch, Title: title}
	revalidate := func(ctx context.Context, head string, parentMoved bool) error {
		if in.Commit != "" && parentMoved {
			return fleetMoved(p.repo)
		}
		return validateFleetAt(ctx, p.repo, head)
	}
	target := func(ctx context.Context) error { return checkFleetTarget(ctx, p.repo.ID, p.repo.DefaultBranch) }
	return writeProposal(ctx, pin, title, p.commit, p.files, readFleetFile, revalidate, target, fleetProposalBody(p.files, p.old, false))
}

func fleetMoved(repo *repo_model.Repository) error {
	return &ProposalStale{File: runnerfleet.Dir, Message: repo.DefaultBranch + " moved on since the files were read"}
}

// fleetTouch is how a draft changes one template
type fleetTouch struct {
	name                    string
	added, removed, changed bool // its template file
	counted                 bool // its count in fleet.yaml
	from, to                int
}

func fleetTouches(files []ProposalFile, old map[string][]byte) []fleetTouch {
	byName := map[string]*fleetTouch{}
	touch := func(name string) *fleetTouch {
		if byName[name] == nil {
			byName[name] = &fleetTouch{name: name}
		}
		return byName[name]
	}
	for _, f := range files {
		name, _ := fleetFilePath(f.Path)
		if name == "" {
			oldCounts, _ := runnerfleet.ParseFleet(old[f.Path])
			newCounts := map[string]int{}
			if f.Op != "delete" {
				newCounts, _ = runnerfleet.ParseFleet(f.Content)
			}
			names := map[string]bool{}
			for n := range oldCounts {
				names[n] = true
			}
			for n := range newCounts {
				names[n] = true
			}
			for _, n := range slices.Sorted(maps.Keys(names)) {
				if oldCounts[n] != newCounts[n] {
					t := touch(n)
					t.counted, t.from, t.to = true, oldCounts[n], newCounts[n]
				}
			}
			continue
		}
		t := touch(name)
		switch f.Op {
		case "create":
			t.added = true
		case "delete":
			t.removed = true
		default:
			t.changed = true
		}
	}
	out := make([]fleetTouch, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		out = append(out, *byName[name])
	}
	return out
}

// fleetSuggestion suggests the title and the branch name after fleet/: one template's change in its own words,
// several by their names or count
func fleetSuggestion(files []ProposalFile, old map[string][]byte) (string, string) {
	touches := fleetTouches(files, old)
	switch n := len(touches); {
	case n == 0:
		return "ci(runners): update the fleet", "update"
	case n == 1:
		t := touches[0]
		switch {
		case t.added:
			return clipTitle("ci(runners): add the " + t.name + " template"), slug("add-" + t.name)
		case t.removed:
			return clipTitle("ci(runners): remove " + t.name), slug("remove-" + t.name)
		case t.changed:
			return clipTitle("ci(runners): change " + t.name), slug("change-" + t.name)
		}
		runnersWord := "runners"
		if t.to == 1 {
			runnersWord = "runner"
		}
		return clipTitle(fmt.Sprintf("ci(runners): set %s to %d %s", t.name, t.to, runnersWord)), slug(fmt.Sprintf("%s-%d", t.name, t.to))
	case n <= 3:
		names := make([]string, n)
		for i, t := range touches {
			names[i] = t.name
		}
		return clipTitle("ci(runners): change " + andList(names)), slug(strings.Join(names, "-"))
	default:
		return fmt.Sprintf("ci(runners): update %d templates", n), fmt.Sprintf("update-%d-templates", n)
	}
}

// fleetProposalBody says what the pull request changes, with only what the files say
func fleetProposalBody(files []ProposalFile, old map[string][]byte, byAgent bool) string {
	sorted := slices.Clone(files)
	rank := func(f ProposalFile) int {
		if f.Path == runnerfleet.FleetFile {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(sorted, func(a, b ProposalFile) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Path, b.Path)) })
	var counts []string
	for _, t := range fleetTouches(files, old) {
		if t.counted {
			counts = append(counts, fmt.Sprintf("%s %d → %d", t.name, t.from, t.to))
		}
	}
	parts := make([]string, 0, len(sorted))
	for _, f := range sorted {
		part := map[string]string{"create": "adds", "delete": "removes"}[f.Op]
		part = cmp.Or(part, "changes") + " `" + f.Path + "`"
		if f.Path == runnerfleet.FleetFile && f.Op != "delete" && len(counts) > 0 {
			part += " (" + strings.Join(counts, ", ") + ")"
		}
		parts = append(parts, part)
	}
	from := "Proposed from the Fleet page: "
	if byAgent {
		from = "Proposed by an agent: "
	}
	return from + strings.Join(parts, "; ") + "."
}

// FleetEditOp is one change the Fleet page's form makes to a fleet file
type FleetEditOp struct {
	Op       string                         `json:"op"` // set_count, remove_count, set_field, set_list, remove_field, new_template
	Template string                         `json:"template"`
	Count    int                            `json:"count"`
	Field    string                         `json:"field"`
	Value    string                         `json:"value"`
	Values   []string                       `json:"values"`
	Fields   *pipeline.RunnerTemplateFields `json:"fields"`
}

// FleetEditResult is a fleet file after the form's changes, with its problems
type FleetEditResult struct {
	Content  string             `json:"content"`
	Problems []ProposalFinding  `json:"problems"`
	Counts   map[string]int     `json:"counts,omitempty"` // fleet.yaml's
	Form     *FleetTemplateForm `json:"form,omitempty"`   // a template's, nil when the form can't show it
}

// ApplyFleetEdits applies the form's changes to a draft of a fleet file, keeping its comments and order, and parses the
// result: fleet.yaml takes counts, a template file its fields or, empty, a new template
func ApplyFleetEdits(file string, content []byte, ops []FleetEditOp) (*FleetEditResult, error) {
	name, ok := fleetFilePath(file)
	switch {
	case !ok:
		return nil, errors.New(file + " isn't runners/fleet.yaml or runners/templates/<name>.yaml")
	case len(ops) > maxFleetEditOps:
		return nil, fmt.Errorf("over %d changes at once", maxFleetEditOps)
	}
	var err error
	for _, op := range ops {
		isFleet := name == ""
		switch {
		case op.Op == "set_count" && isFleet:
			content, err = pipeline.SetFleetCount(content, op.Template, op.Count)
		case op.Op == "remove_count" && isFleet:
			content, err = pipeline.RemoveFleetCount(content, op.Template)
		case op.Op == "set_field" && !isFleet:
			content, err = pipeline.SetRunnerTemplateField(content, op.Field, op.Value)
		case op.Op == "set_list" && !isFleet:
			content, err = pipeline.SetRunnerTemplateList(content, op.Field, op.Values)
		case op.Op == "remove_field" && !isFleet:
			content, err = pipeline.RemoveRunnerTemplateField(content, op.Field)
		case op.Op == "new_template" && !isFleet && op.Fields != nil && len(bytes.TrimSpace(content)) == 0:
			content, err = pipeline.NewRunnerTemplate(*op.Fields)
		default:
			return nil, fmt.Errorf("%q isn't a change %s takes", op.Op, file)
		}
		if err != nil {
			return nil, err
		}
	}
	if len(content) > runnerfleet.MaxFileSize {
		return nil, errors.New(file + " would be over 64 KiB")
	}
	return fleetFileView(name, content), nil
}
