// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
)

// unsavedCard decodes an unsaved-change tool's input and reads its driver as the write route will. code is a try's
// code repository, by name.
func unsavedCard(ctx context.Context, c *cardCall, input json.Value, hint string) (d *unsavedDriver, body *UnsavedLeaseBody, code string, err error) {
	var in struct {
		UnsavedLeaseBody
		CodeRepo string `json:"code_repo"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil, nil, "", cardInvalid("%s", hint)
	}
	if d, err = leaseUnsavedDriver(ctx, c.runner, c.attemptID, c.gen, in.Repo, true); err != nil {
		return nil, nil, "", err
	}
	body = &in.UnsavedLeaseBody
	body.Repo = d.ci.FullName()
	return d, body, in.CodeRepo, nil
}

func mapOrNil(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func unsavedCardRequest(tool string, body *UnsavedLeaseBody) (agent.LeaseRequest, error) {
	b, err := json.Marshal(body)
	return agent.LeaseRequest{Method: http.MethodPost, Path: unsavedWritePaths[tool], Body: b}, err
}

// unsavedFilesWords say what each file of the changes does, as the check reads them against production.
func unsavedFilesWords(files []ProposalFileCheck) string {
	words := make([]string, 0, len(files))
	for _, f := range files {
		w := f.Op + " " + f.Path
		if f.From != "" {
			w = "rename " + f.From + " to " + f.Path
		}
		if len(f.Changed) > 0 {
			w += " (" + strings.Join(f.Changed, ", ") + ")"
		}
		if f.StartsOn != nil && f.StartsOn.Summary != "" {
			w += ", then starts on " + f.StartsOn.Summary
		}
		if s := f.StartsIn; s != nil {
			var on, off []string
			for _, r := range s.Repos {
				if r.On {
					on = append(on, r.Repo)
				} else {
					off = append(off, r.Repo)
				}
			}
			switch {
			case s.Stops:
				w += ", stops starting in " + strings.Join(on, ", ")
			case len(on) > 0:
				w += ", starts in " + strings.Join(on, ", ")
			}
			if len(off) > 0 {
				w += ", switched off in " + strings.Join(off, ", ")
			}
		}
		words = append(words, w)
	}
	return strings.Join(words, "; ")
}

func writeUnsavedCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	const tool = "write_unsaved_pipeline_change"
	d, in, _, err := unsavedCard(ctx, c, input, "give path, version (0 for none yet), base and files")
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if in.Path == "" || len(in.Files) == 0 {
		return "", agent.LeaseRequest{}, cardInvalid("give path, version (0 for none yet), base and files")
	}
	words := make([]string, 0, len(in.Files))
	for _, f := range in.Files {
		words = append(words, f.Op+" "+f.Path)
	}
	req, err := unsavedCardRequest(tool, &UnsavedLeaseBody{Repo: in.Repo, Path: in.Path, Version: in.Version, Base: in.Base, Files: in.Files})
	return fmt.Sprintf("Write your unsaved changes to %s in %s (over version %d, from %s): %s. Nothing goes live: they stay unsaved, yours to save or discard",
		in.Path, d.ci.FullName(), in.Version, cardSHA(in.Base), strings.Join(words, ", ")), req, err
}

func discardUnsavedCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	const tool = "discard_unsaved_pipeline_change"
	d, in, _, err := unsavedCard(ctx, c, input, "give path and version")
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	u, err := GetUnsaved(ctx, d.driver, d.ci, in.Path)
	if err != nil {
		return "", agent.LeaseRequest{}, unsavedLeaseErr(err)
	}
	if u.Version != in.Version {
		return "", agent.LeaseRequest{}, agentErr(http.StatusConflict, "stale", "these unsaved changes are at version %d now: read them again", u.Version)
	}
	words := make([]string, 0, len(u.Files))
	for _, f := range u.Files {
		words = append(words, f.Op+" "+f.Path)
	}
	req, err := unsavedCardRequest(tool, &UnsavedLeaseBody{Repo: in.Repo, Path: in.Path, Version: in.Version})
	return fmt.Sprintf("Discard your unsaved changes to %s in %s (version %d: %s). They can't be brought back", in.Path, d.ci.FullName(), u.Version, strings.Join(words, ", ")), req, err
}

func tryUnsavedCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	const tool = "try_unsaved_pipeline_changes"
	const hint = "give rows (each path and version), file, the pipeline to run, and code_repo, ref and params if you need them"
	d, in, name, err := unsavedCard(ctx, c, input, hint)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if len(in.Rows) == 0 || in.File == "" {
		return "", agent.LeaseRequest{}, cardInvalid(hint)
	}
	repos, err := TryRepos(ctx, d.driver, d.ci)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if name == "" && slices.ContainsFunc(repos, func(r *repo_model.Repository) bool { return r.ID == d.repo.ID }) {
		name = d.repo.FullName() // the task's own repository first
	}
	var id int64
	if i := slices.IndexFunc(repos, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), name) }); i >= 0 {
		id = repos[i].ID
	} else if name != "" {
		id = -1 // answered with the ones it can
	}
	code, err := tryRepoOf(repos, id)
	if err != nil {
		return "", agent.LeaseRequest{}, unsavedLeaseErr(err)
	}
	ref := in.Ref
	if ref == "" {
		ref = git.BranchPrefix + code.DefaultBranch
	} else if !strings.HasPrefix(ref, "refs/") {
		ref = git.BranchPrefix + ref
	}
	summary := fmt.Sprintf("Try %s once with your unsaved changes %s in %s, on %s %s, as you: it posts no status, and the changes stay unsaved",
		in.File, unsavedRowsWords(in.Rows), d.ci.FullName(), code.FullName(), cardRef(ref))
	if len(in.Params) > 0 {
		summary += "; params " + cardJSON(in.Params)
	}
	req, err := unsavedCardRequest(tool, &UnsavedLeaseBody{Repo: in.Repo, Rows: in.Rows, File: in.File, CodeRepo: code.ID, Ref: ref, Params: mapOrNil(in.Params)})
	return summary, req, err
}

// unsavedCheckCard reads the picked changes as Save would, for a Save or Save and ask card.
func unsavedCheckCard(ctx context.Context, c *cardCall, input json.Value) (*unsavedDriver, *UnsavedLeaseBody, *UnsavedCheck, error) {
	d, in, _, err := unsavedCard(ctx, c, input, "give rows (each path and version), and a note if you like")
	if err != nil {
		return nil, nil, nil, err
	}
	if len(in.Rows) == 0 {
		return nil, nil, nil, cardInvalid("give rows, each unsaved change's path and version")
	}
	check, err := CheckUnsaved(ctx, d.driver, d.perm, d.ci, in.Rows)
	if err != nil {
		return nil, nil, nil, unsavedLeaseErr(err)
	}
	return d, in, check, nil
}

func saveUnsavedCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	const tool = "save_unsaved_pipeline_changes"
	d, in, check, err := unsavedCheckCard(ctx, c, input)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if !check.CanSave {
		msg := check.Why
		if check.CanAsk {
			msg += ": ask_unsaved_pipeline_changes can send them for review instead"
		}
		return "", agent.LeaseRequest{}, agentErr(http.StatusForbidden, "refused", "%s", msg)
	}
	note := strings.TrimSpace(in.Note)
	if note == "" {
		note = check.Title
	}
	req, err := unsavedCardRequest(tool, &UnsavedLeaseBody{Repo: in.Repo, Rows: in.Rows, Note: in.Note, Head: check.Head})
	return fmt.Sprintf("Save to production in %s, live now as one new version on %s (%q): %s", d.ci.FullName(), cardSHA(check.Head), note, unsavedFilesWords(check.Files)), req, err
}

func askUnsavedCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	const tool = "ask_unsaved_pipeline_changes"
	d, in, check, err := unsavedCheckCard(ctx, c, input)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if !check.CanAsk {
		return "", agent.LeaseRequest{}, agentErr(http.StatusForbidden, "refused", "pull requests are off in %s", d.ci.FullName())
	}
	var asked []string
	if check.Review != nil {
		for _, r := range check.Review.Candidates {
			if !r.Team && slices.Contains(in.Reviewers, r.ID) || r.Team && slices.Contains(in.Teams, r.ID) {
				asked = append(asked, r.Name)
			}
		}
	}
	if len(asked) != len(in.Reviewers)+len(in.Teams) {
		return "", agent.LeaseRequest{}, cardInvalid("ask only the reviewers and teams check_unsaved_pipeline_changes gave as candidates")
	}
	then := "it merges now, or by itself once production's other rules let it"
	switch {
	case check.Ask:
		then = "you can't put changes live here, so it waits for someone who can"
	case check.Review != nil && check.Review.Approvals > 0:
		then = fmt.Sprintf("it merges by itself once %d approval(s) are in", check.Review.Approvals)
	}
	who := "no one"
	if len(asked) > 0 {
		who = strings.Join(asked, ", ")
	}
	req, err := unsavedCardRequest(tool, &UnsavedLeaseBody{Repo: in.Repo, Rows: in.Rows, Note: in.Note, Reviewers: in.Reviewers, Teams: in.Teams, Head: check.Head})
	return fmt.Sprintf("Send for review in %s: a pull request into production on %s with %s, asking %s; %s. Your unsaved changes go into it",
		d.ci.FullName(), cardSHA(check.Head), unsavedFilesWords(check.Files), who, then), req, err
}

func undoSaveCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	const tool = "undo_pipeline_save"
	d, in, _, err := unsavedCard(ctx, c, input, "give commit, the save to undo, and a note if you like")
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if !fullCommitID.MatchString(in.Commit) {
		return "", agent.LeaseRequest{}, cardInvalid("give commit, the save's full commit id")
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, d.ci)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	defer closer.Close()
	if head, err := gitRepo.GetBranchCommitID(ctx, d.ci.DefaultBranch); err != nil {
		return "", agent.LeaseRequest{}, err
	} else if head != in.Commit {
		return "", agent.LeaseRequest{}, agentErr(http.StatusConflict, "stale", "production changed since that save: History puts back what's needed")
	}
	commit, err := gitRepo.GetCommit(ctx, in.Commit)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if commit.ParentCount() != 1 {
		return "", agent.LeaseRequest{}, cardInvalid("that version isn't a save")
	}
	parent, err := commit.ParentID(0)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	names, _, runErr := gitcmd.NewCommand("diff", "--name-only", "--no-renames", "-z").AddDynamicArguments(parent.String(), in.Commit).WithRepo(d.ci).RunStdString(ctx)
	if runErr != nil {
		return "", agent.LeaseRequest{}, runErr
	}
	then := "now"
	if _, missing, err := approvalsMissing(ctx, d.ci, nil); err != nil {
		return "", agent.LeaseRequest{}, err
	} else if missing > 0 || !d.perm.CanPromote() {
		then = "after a review, as a restore"
	}
	req, err := unsavedCardRequest(tool, &UnsavedLeaseBody{Repo: in.Repo, Commit: in.Commit, Note: in.Note})
	return fmt.Sprintf("Undo the save %s (%q) in %s: production goes back to %s, putting back %s, %s",
		cardSHA(in.Commit), commit.MessageTitle(), d.ci.FullName(), cardSHA(parent.String()), strings.Join(strings.Split(strings.TrimSuffix(names, "\x00"), "\x00"), ", "), then), req, err
}
