// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

// maxFleetToolText is how much of the fleet's file texts list_runner_templates answers without a template asked for
const maxFleetToolText = 96 * 1024

var (
	errNoFleet         = agentErr(http.StatusNotFound, "not_found", "the instance has no fleet yet: a site administrator sets it up in Site Administration → Actions → Fleet")
	errFleetUnreadable = agentErr(http.StatusForbidden, "refused", "you can't read the instance's fleet repository")
)

// fleetTextsOpen reports whether the fleet tools of a task in taskRepo answer the fleet's file texts, the templates'
// repos and secrets, validation findings and apply notes naming repositories, as what they answer every reader of
// taskRepo reads. Any driver who reads the fleet repo gets them for now.
var fleetTextsOpen = func(_ context.Context, _, _ *repo_model.Repository) bool { return true }

// leaseFleetFlags says which runner template tools a turn's lease offers: the reads when there is a fleet and the
// driver reads it, the task's fleet draft in a build turn of a driver who may write the fleet repo
func leaseFleetFlags(ctx context.Context, driverID int64, mode agent.Phase) (templates, drafts bool, _ error) {
	if mode != agent.PhasePlan && mode != agent.PhaseBuild {
		return false, false, nil
	}
	repo, gone, err := FleetRepo(ctx)
	if err != nil || repo == nil || gone {
		return false, false, err
	}
	driver, err := user_model.GetUserByID(ctx, driverID)
	if user_model.IsErrUserNotExist(err) {
		return false, false, nil
	} else if err != nil {
		return false, false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return false, false, err
	}
	templates = perm.CanRead(unit_model.TypeCode)
	drafts = templates && mode == agent.PhaseBuild && perm.CanWrite(unit_model.TypeCode) && !repo.IsArchived
	return templates, drafts, nil
}

// fleetForDriver is the instance's fleet repo, which the driver reads; an answer to one who can't doesn't name it
func fleetForDriver(ctx context.Context, d *leaseDriver) (*repo_model.Repository, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil || gone {
		return nil, errNoFleet
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, d.driver)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, errFleetUnreadable
	}
	return repo, nil
}

func readFleetForTool(ctx context.Context) (*FleetEditor, error) {
	e, err := ReadFleetEditor(ctx)
	if err == nil && e.RepoID == 0 {
		return nil, errNoFleet
	}
	return e, err
}

// AgentLeaseRunnerTemplates answers list_runner_templates: the templates in production, or with draft at the task's
// fleet draft, one with its text when template names it, and the applied fleet's runner counts, with each runner's
// name and job for a site administrator's agent
func AgentLeaseRunnerTemplates(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, template string, draft bool) (*agent.RunnerFleet, error) {
	if template != "" && !fleetNameRE.MatchString(template) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "template is a template's name, like go")
	}
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	fleet, err := fleetForDriver(ctx, d)
	if err != nil {
		return nil, err
	}
	s, err := FleetStatusOf(ctx)
	if err != nil {
		return nil, err
	}
	var fd *FleetDraft
	if draft {
		if fd, err = taskFleetDraft(ctx, d, fleet); err != nil {
			return nil, err
		}
	}
	var e *FleetEditor
	if fd != nil {
		e = fd.Editor
	} else if e, err = readFleetForTool(ctx); err != nil {
		return nil, err
	}
	open := fleetTextsOpen(ctx, d.repo, fleet)
	out := fleetToolView(ctx, s, e, d.driver.IsAdmin, open, template)
	switch {
	case fd != nil:
		out.Draft = &agent.RunnerFleetDraft{Branch: fd.Draft.Branch, Head: e.Commit, Behind: fd.Draft.ProductionMoved(), Changes: []agent.RunnerChangeFile{}}
		for _, c := range fd.Draft.Changes {
			out.Draft.Changes = append(out.Draft.Changes, agent.RunnerChangeFile{Path: c.Path, Op: c.Op})
		}
		if out.Problems, err = fleetProblemsAt(ctx, fleet, e.Commit); err != nil {
			return nil, err
		}
		if !open {
			for i := range out.Problems {
				out.Problems[i].Field, out.Problems[i].Message = "", ""
			}
		}
		out.Changes = []agent.RunnerFleetChange{} // Status's changes are production's
	case draft:
		out.Note = strings.TrimPrefix(out.Note+"; this task has no fleet draft yet, so this is production: write one with draft_runner_template", "; ")
	}
	if template != "" && len(out.Templates) == 0 {
		return nil, agentErr(http.StatusNotFound, "not_found", "there is no template %s in %s on %s", template, runnerfleet.TemplatesDir, e.Branch)
	}
	return out, nil
}

// fleetToolView keeps of the fleet's status what a task's chat may hold: per applied template its runner counts, and
// each runner's name, version and job only for a site administrator; file texts, repos and secrets only when open
func fleetToolView(ctx context.Context, s *FleetStatus, e *FleetEditor, admin, open bool, template string) *agent.RunnerFleet {
	out := &agent.RunnerFleet{
		Repository: e.Repo, Branch: e.Branch, Head: e.Commit, ContainersOn: s.ContainersOn,
		Templates: []agent.RunnerTemplate{}, Problems: []agent.RunnerFleetProblem{}, Changes: []agent.RunnerFleetChange{},
	}
	size, counts := 0, map[string]int{}
	var fleetFile *FleetEditorFile
	for i, f := range e.Files {
		size += len(f.Content)
		if f.Path == runnerfleet.FleetFile {
			fleetFile, counts = &e.Files[i], f.Counts
		}
	}
	texts := open && (template != "" || size <= maxFleetToolText)
	for _, f := range e.Files {
		name, _ := fleetFilePath(f.Path)
		if name == "" || template != "" && name != template {
			continue
		}
		t := agent.RunnerTemplate{Name: name, File: f.Path, Count: counts[name]}
		if fm := f.Form; fm != nil {
			t.Labels, t.CPU, t.Memory, t.Lifetime, t.Refs, t.Events, t.Cache = fm.Labels, fm.CPU, fm.Memory, fm.Lifetime, fm.Refs, fm.Events, fm.Cache
			if fm.From != "" || fm.Containerfile != "" || len(fm.Packages)+len(fm.Run) > 0 {
				t.Image = &agent.RunnerTemplateImage{From: fm.From, Packages: fm.Packages, Run: fm.Run, Containerfile: fm.Containerfile}
			}
			if open {
				t.Repos, t.Secrets = fm.Repos, fm.Secrets
			}
		}
		if texts {
			t.Content = f.Content
		}
		out.Templates = append(out.Templates, t)
	}
	switch {
	case !open:
		out.Note = "the files' texts, repos and secrets are left out, as some readers of this task's repository can't read the fleet repository"
	case !texts:
		out.Note = "the files' texts are left out, as together they're large: ask with template for one file's text, with fleet.yaml's"
	case fleetFile != nil:
		out.FleetFile = &agent.RunnerFleetFile{Content: fleetFile.Content}
	}
	if h := s.Head; h != nil {
		for _, p := range h.Problems {
			problem := agent.RunnerFleetProblem{File: p.File, Line: p.Line}
			if open {
				problem.Field, problem.Message = p.Field, p.Message
			}
			out.Problems = append(out.Problems, problem)
		}
		for _, c := range h.Changes {
			out.Changes = append(out.Changes, agent.RunnerFleetChange{Template: c.Template, Kind: c.Kind, From: c.From, To: c.To, Fields: c.Fields})
		}
	}
	a := s.Applied
	if a == nil {
		return out
	}
	out.Applied = &agent.RunnerFleetApplied{Commit: a.Apply.CommitSHA, SameAsHead: s.Head != nil && s.Head.SameCommit, Templates: []agent.RunnerFleetAppliedTemplate{}}
	if s.Head != nil && s.Head.AheadKnown {
		out.Applied.Ahead = new(s.Head.Ahead)
	}
	for _, t := range a.Templates {
		at := agent.RunnerFleetAppliedTemplate{Name: t.Name, Count: t.Count, Ready: t.Ready, Starting: t.Starting, Leaving: t.Leaving, Removed: t.Removed}
		for _, r := range t.Runners {
			if r.Task != nil {
				at.Busy++
			}
			if !admin || r.Runner == nil {
				continue
			}
			runner := agent.RunnerFleetRunner{Name: r.Runner.Name, Status: r.Runner.StatusName(), Version: r.Runner.Version}
			if task := r.Task; task != nil && task.Job != nil && task.Job.Run != nil && task.Job.Run.Repo != nil {
				runner.Job = &agent.RunnerFleetJob{Name: task.Job.Name, RunURL: task.Job.Run.HTMLURL(ctx), Repository: task.Job.Run.Repo.FullName()}
			}
			at.Runners = append(at.Runners, runner)
		}
		out.Applied.Templates = append(out.Applied.Templates, at)
	}
	return out
}

// makeRunnerTemplate makes a template for a repo the driver reads, the task's by default, from its root files at the
// task's branch (else the default branch) and its languages, with notes for a name or label the draft's files have
func makeRunnerTemplate(ctx context.Context, d *leaseDriver, repoName, stack, name string, files []FleetEditorFile) (*agent.RunnerTemplateDraft, error) {
	repo, branch := d.repo, d.task.Branch
	var err error
	if repoName != "" && !strings.EqualFold(repoName, d.repo.FullName()) {
		if repo, err = readableRepo(ctx, d.driver, repoName); err != nil {
			return nil, err
		}
		branch = ""
	}
	root, ref, err := draftFiles(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	stats, err := repo_model.GetTopLanguageStats(ctx, repo, 5)
	if err != nil {
		return nil, err
	}
	var langs []runnerfleet.LangShare
	for _, s := range stats {
		if s.Language != "other" {
			langs = append(langs, runnerfleet.LangShare{Language: s.Language, Percent: float64(s.Percentage)})
		}
	}
	dr, err := runnerfleet.DraftTemplate(root, langs, stack, name)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
	}
	out := &agent.RunnerTemplateDraft{Name: dr.Name, File: dr.File, Content: dr.Content, Repository: repo.FullName(), Ref: ref, Signals: []agent.RunnerDraftSignal{}, Notes: dr.Notes}
	for _, s := range dr.Signals {
		out.Signals = append(out.Signals, agent.RunnerDraftSignal{File: s.File, Found: s.Found})
	}
	for _, a := range dr.Alternatives {
		out.Alternatives = append(out.Alternatives, agent.RunnerDraftAlternative{Stack: a.Stack, From: a.From})
	}
	for _, f := range files {
		tpl, _ := fleetFilePath(f.Path)
		switch {
		case tpl == "":
		case tpl == dr.Name: // the caller refuses to write it over
		case f.Form != nil && slices.Contains(f.Form.Labels, dr.Name):
			out.Notes = append(out.Notes, fmt.Sprintf("the label %s is also the %s template's: give the made one another name, or change one of them", dr.Name, tpl))
		}
	}
	return out, nil
}

// readableRepo is the repo owner/name the user reads the code of; one they can't answers as one that doesn't exist
func readableRepo(ctx context.Context, u *user_model.User, fullName string) (*repo_model.Repository, error) {
	notFound := agentErr(http.StatusNotFound, "not_found", "no repository %s you can read", fullName)
	owner, name, ok := strings.Cut(fullName, "/")
	if !ok {
		return nil, notFound
	}
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, notFound
	} else if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, u)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, notFound
	}
	return repo, nil
}

// draftFiles reads the root files a draft reads at branch when it exists, else at the default branch
func draftFiles(ctx context.Context, repo *repo_model.Repository, branch string) (map[string][]byte, string, error) {
	files := map[string][]byte{}
	if repo.IsEmpty {
		return files, "", nil
	}
	ref, sha := repo.DefaultBranch, ""
	var err error
	if branch != "" {
		if sha, err = taskBranchHead(ctx, repo, branch); err != nil {
			return nil, "", err
		} else if sha != "" {
			ref = branch
		}
	}
	if sha == "" {
		if sha, err = taskBranchHead(ctx, repo, ref); err != nil || sha == "" {
			return files, ref, err
		}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		return nil, "", err
	}
	for _, name := range runnerfleet.DraftFiles {
		te, err := commit.GetTreeEntryByPath(ctx, gitRepo, name)
		if git.IsErrNotExist(err) {
			continue
		} else if err != nil {
			return nil, "", err
		}
		if entryKind(te) != runnerfleet.EntryFile {
			continue
		}
		data, err := te.Blob(gitRepo).GetBlobBytes(ctx, runnerfleet.MaxFileSize+1)
		if err != nil {
			return nil, "", err
		}
		if len(data) <= runnerfleet.MaxFileSize {
			files[name] = data
		}
	}
	return files, ref, nil
}

// runnerChangeFiles turns templates and counts into the fleet files they write, from the head's: a template text
// creates or updates its file, null deletes it with its count, and counts are set in fleet.yaml keeping its comments
// and order
func runnerChangeFiles(templates map[string]*string, counts map[string]int, head []FleetEditorFile) ([]ProposalFile, error) {
	byPath := map[string]FleetEditorFile{}
	for _, f := range head {
		byPath[f.Path] = f
	}
	fleetYAML, hasFleet := byPath[runnerfleet.FleetFile]
	text := []byte(fleetYAML.Content)
	var files []ProposalFile
	var err error
	for _, name := range slices.Sorted(maps.Keys(templates)) {
		p := runnerfleet.TemplatesDir + "/" + name + ".yaml"
		if tpl, ok := fleetFilePath(p); !ok || tpl == "" {
			return nil, fmt.Errorf("%q isn't a template name: a lowercase letter, then lowercase letters, digits or dashes, up to 31 characters", name)
		}
		cur, exists := byPath[p]
		body := templates[name]
		switch {
		case body == nil && !exists:
			return nil, fmt.Errorf("there is no template %s to remove", name)
		case body == nil:
			if _, counted := counts[name]; counted {
				return nil, fmt.Errorf("%s is removed, so it takes no count", name)
			}
			files = append(files, ProposalFile{Path: p, Op: "delete", Blob: cur.Blob})
			if text, err = pipeline.RemoveFleetCount(text, name); err != nil {
				return nil, err
			}
		case exists:
			files = append(files, ProposalFile{Path: p, Op: "update", Content: []byte(*body), Blob: cur.Blob})
		default:
			files = append(files, ProposalFile{Path: p, Op: "create", Content: []byte(*body)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		n := counts[name]
		switch {
		case !fleetNameRE.MatchString(name):
			return nil, fmt.Errorf("%q isn't a template name", name)
		case n < 0 || n > runnerfleet.MaxPerTemplate:
			return nil, fmt.Errorf("%s's count is 0 to %d", name, runnerfleet.MaxPerTemplate)
		}
		if text, err = pipeline.SetFleetCount(text, name, n); err != nil {
			return nil, err
		}
	}
	switch {
	case bytes.Equal(text, []byte(fleetYAML.Content)):
	case hasFleet:
		files = append(files, ProposalFile{Path: runnerfleet.FleetFile, Op: "update", Content: text, Blob: fleetYAML.Blob})
	default:
		files = append(files, ProposalFile{Path: runnerfleet.FleetFile, Op: "create", Content: text})
	}
	return files, nil
}

// fleetDraftErr is a fleet draft's refusal for the agent: validation findings as file:line field: message lines it
// can fix when open
func fleetDraftErr(err error, open bool) error {
	var field *ProposalFieldError
	var refused *ProposalRefused
	var invalid *ProposalInvalid
	var changeset *ChangesetError
	var gates FleetRefused
	switch {
	case errors.Is(err, util.ErrNotExist):
		return errNoFleet
	case errors.As(err, &invalid) && !open:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the fleet files don't validate (%d problems)", len(invalid.Findings))
	case errors.As(err, &invalid):
		lines := make([]string, 0, len(invalid.Findings))
		for _, f := range invalid.Findings {
			line := f.File
			if f.Line > 0 {
				line += ":" + strconv.Itoa(f.Line)
			}
			if f.Field != "" {
				line += " " + f.Field
			}
			lines = append(lines, line+": "+f.Message)
		}
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the fleet files don't validate:\n%s", strings.Join(lines, "\n"))
	case errors.As(err, &gates):
		return agentErr(http.StatusUnprocessableEntity, "refused", "Promote would refuse the fleet draft: %s", strings.Join(gates.Problems, "; "))
	case errors.As(err, &refused):
		return agentErr(http.StatusForbidden, "refused", "%s", refused.Message)
	case errors.As(err, &field):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", field.Message)
	case errors.As(err, &changeset):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", changeset.Message)
	}
	return err
}
