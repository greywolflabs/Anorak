// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

// The agent tools on the driver's own unsaved pipeline changes:
// the same services as the pages and the REST API, as the driver, in a turn a person drives on their own account.

// UnsavedLeaseBody is what the unsaved-change lease writes take; each uses its part.
type UnsavedLeaseBody struct {
	Repo      string         `json:"repo"`
	Path      string         `json:"path"`
	Version   int64          `json:"version"`
	Base      string         `json:"base"`
	Files     []UnsavedFile  `json:"files"`
	Rows      []UnsavedPick  `json:"rows"`
	Note      string         `json:"note"`
	Reviewers []int64        `json:"reviewers"`
	Teams     []int64        `json:"teams"`
	Head      string         `json:"head"`      // save and ask: the production head the card showed
	File      string         `json:"file"`      // try: the pipeline to run
	CodeRepo  int64          `json:"code_repo"` // try: the code repository it runs in
	Ref       string         `json:"ref"`       // try: its ref
	Params    map[string]any `json:"params"`
	Commit    string         `json:"commit"` // undo: the save
}

var (
	errUnsavedNotMine  = agentErr(http.StatusForbidden, "refused", "only a turn the person drives on their own account works on their unsaved changes")
	errUnsavedReadOnly = agentErr(http.StatusForbidden, "refused", "this turn changes nothing: unsaved changes change only in build turns")
)

// unsavedDriver is the turn's driver, the pipeline repository their unsaved changes are in and their permission there.
type unsavedDriver struct {
	*leaseDriver
	ci   *repo_model.Repository
	perm access_model.Permission
}

// leaseUnsavedDriver is as whom a call on unsaved changes acts: the driver of a person's turn on their own account, in
// a build turn for a write, on the pipeline repository named (the one the task repository uses,
// when empty).
func leaseUnsavedDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, write bool) (*unsavedDriver, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if !leaseHistoryRepos(d.task, d.turn) {
		return nil, errUnsavedNotMine
	}
	if write && d.turn.Mode != agent.PhaseBuild {
		return nil, errUnsavedReadOnly
	}
	ci, err := unsavedRepoOf(ctx, d, name)
	if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, d.driver)
	if err != nil {
		return nil, err
	}
	return &unsavedDriver{leaseDriver: d, ci: ci, perm: perm}, nil
}

// unsavedRepoOf is the pipeline repository named among those the task's repository uses: the ones it links, or itself
// when it is one.
func unsavedRepoOf(ctx context.Context, d *leaseDriver, name string) (*repo_model.Repository, error) {
	repos, err := anorak_model.ListReachableCIRepos(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	if is, err := anorak_model.IsPipelineRepo(ctx, d.repo.ID); err != nil {
		return nil, err
	} else if is {
		repos = append([]*repo_model.Repository{d.repo}, repos...)
	}
	repos = slices.CompactFunc(repos, func(a, b *repo_model.Repository) bool { return a.ID == b.ID })
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.FullName())
	}
	switch i := slices.IndexFunc(repos, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), name) }); {
	case i >= 0:
		return repos[i], nil
	case name == "" && len(repos) > 0:
		return repos[0], nil
	case len(repos) == 0:
		return nil, agentErr(http.StatusNotFound, "not_found", "this repository uses no pipeline repository")
	}
	return nil, agentErr(http.StatusNotFound, "not_found", "%s isn't a pipeline repository this repository uses: give one of %s", name, strings.Join(names, ", "))
}

// unsavedLeaseErr is a service's refusal as the agent reads it.
func unsavedLeaseErr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*AgentError](err); ok {
		return err
	}
	if errors.Is(err, util.ErrNotExist) || errors.Is(err, util.ErrPermissionDenied) {
		return agentErr(http.StatusNotFound, "not_found", "no such unsaved changes of the person's in this pipeline repository, or they can't save drafts there")
	}
	if changed, ok := errors.AsType[*UnsavedChanged](err); ok {
		if changed.Current == nil {
			return agentErr(http.StatusConflict, "stale", "%s: they're gone", changed.Error())
		}
		return agentErr(http.StatusConflict, "stale", "%s: the stored version is %d now, read it again", changed.Error(), changed.Current.Version)
	}
	if moved, ok := errors.AsType[*HeadMoved](err); ok {
		paths := make([]string, 0, len(moved.Files))
		for _, f := range moved.Files {
			paths = append(paths, f.Path)
		}
		return agentErr(http.StatusConflict, "moved", "%s (%s, production now at %s): tell the person, who keeps theirs or takes production's", moved.Error(), strings.Join(paths, ", "), cardSHA(moved.Head))
	}
	if refused, ok := errors.AsType[*SaveRefused](err); ok {
		msg := refused.Message
		if refused.CanAsk {
			msg += ": ask_unsaved_pipeline_changes can send them for review instead"
		}
		return agentErr(http.StatusForbidden, "refused", "%s", msg)
	}
	if blocked, ok := errors.AsType[*PromoteBlocked](err); ok && blocked.Pull != nil {
		return agentErr(http.StatusConflict, "blocked", "%s: %s", blocked.Message, blocked.Pull.URL)
	}
	if try, ok := errors.AsType[*TryError](err); ok {
		return agentErr(util.Iif(try.Forbidden, http.StatusForbidden, http.StatusUnprocessableEntity), util.Iif(try.Forbidden, "refused", "invalid"), "%s", try.Message)
	}
	if fields, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", fields.Error())
	}
	var stale *ProposalStale
	var refused *ProposalRefused
	var field *ProposalFieldError
	var changeset *ChangesetError
	var invalid *ProposalInvalid
	var behind *DraftBehind
	var waiting *RestoreWaiting
	switch {
	case errors.As(err, &stale):
		return agentErr(http.StatusConflict, "stale", "%s", stale.Message)
	case errors.As(err, &refused):
		return agentErr(http.StatusForbidden, "refused", "%s", refused.Message)
	case errors.As(err, &field):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", field.Message)
	case errors.As(err, &changeset):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", changeset.Message)
	case errors.As(err, &invalid):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", invalid.Error())
	case errors.As(err, &behind), errors.As(err, &waiting):
		return agentErr(http.StatusConflict, "stale", "%s", err.Error())
	}
	return err
}

// AgentLeaseListUnsaved lists the driver's unsaved changes in a pipeline repository, without the files' text.
func AgentLeaseListUnsaved(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repo string) (*UnsavedList, error) {
	d, err := leaseUnsavedDriver(ctx, runner, attemptID, gen, repo, false)
	if err != nil {
		return nil, err
	}
	list, err := ListUnsaved(ctx, d.driver, d.ci)
	return list, unsavedLeaseErr(err)
}

// AgentLeaseReadUnsaved reads the driver's unsaved changes to one pipeline, with the files' text.
func AgentLeaseReadUnsaved(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repo, path string) (*Unsaved, error) {
	d, err := leaseUnsavedDriver(ctx, runner, attemptID, gen, repo, false)
	if err != nil {
		return nil, err
	}
	u, err := GetUnsaved(ctx, d.driver, d.ci, path)
	return u, unsavedLeaseErr(err)
}

// AgentLeaseCheckUnsaved says what saving the picked unsaved changes would do; nothing is written.
func AgentLeaseCheckUnsaved(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in *UnsavedLeaseBody) (*UnsavedCheck, error) {
	d, err := leaseUnsavedDriver(ctx, runner, attemptID, gen, in.Repo, false)
	if err != nil {
		return nil, err
	}
	c, err := CheckUnsaved(ctx, d.driver, d.perm, d.ci, in.Rows)
	return c, unsavedLeaseErr(err)
}

// AgentLeaseUnsavedWrite is one of the unsaved-change writes of tool, once the driver's settings or card let it.
func AgentLeaseUnsavedWrite(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, tool string, in *UnsavedLeaseBody) (any, error) {
	d, err := leaseUnsavedDriver(ctx, runner, attemptID, gen, in.Repo, true)
	if err != nil {
		return nil, err
	}
	if err := checkLeaseTool(ctx, d.leaseDriver, attemptID, tool); err != nil {
		return nil, err
	}
	var out any
	switch tool {
	case "write_unsaved_pipeline_change":
		out, err = PutUnsaved(ctx, &PutUnsavedInput{Doer: d.driver, Repo: d.ci, Path: in.Path, Version: in.Version, Base: in.Base, Files: in.Files})
	case "discard_unsaved_pipeline_change":
		err = DiscardUnsaved(ctx, d.driver, d.ci, in.Path, in.Version)
		out = map[string]any{"discarded": in.Path}
	case "try_unsaved_pipeline_changes":
		out, err = TryUnsavedStarted(ctx, &TryUnsavedInput{Doer: d.driver, Repo: d.ci, Rows: in.Rows, File: in.File, RepoID: in.CodeRepo, Ref: git.RefName(in.Ref), Params: in.Params})
	case "save_unsaved_pipeline_changes":
		out, err = SaveUnsaved(ctx, &SaveUnsavedInput{Doer: d.driver, Perm: d.perm, Repo: d.ci, Rows: in.Rows, Note: in.Note, Head: in.Head})
	case "ask_unsaved_pipeline_changes":
		out, err = AskUnsaved(ctx, &AskUnsavedInput{Doer: d.driver, Perm: d.perm, Repo: d.ci, Rows: in.Rows, Note: in.Note, Reviewers: in.Reviewers, Teams: in.Teams, Head: in.Head})
	case "undo_pipeline_save":
		out, err = UndoSave(ctx, &UndoInput{Doer: d.driver, Perm: d.perm, Repo: d.ci, Commit: in.Commit, Note: in.Note, Reviewers: in.Reviewers, Teams: in.Teams})
	default:
		return nil, agentErr(http.StatusNotFound, "not_found", "no such unsaved-change write: %s", tool)
	}
	if err != nil {
		return nil, unsavedLeaseErr(err)
	}
	return out, nil
}

// unsavedWritePaths are the lease paths of the unsaved-change writes, by tool.
var unsavedWritePaths = map[string]string{
	"write_unsaved_pipeline_change":   "/unsaved/file",
	"discard_unsaved_pipeline_change": "/unsaved/discard",
	"try_unsaved_pipeline_changes":    "/unsaved/try",
	"save_unsaved_pipeline_changes":   "/unsaved/save",
	"ask_unsaved_pipeline_changes":    "/unsaved/ask",
	"undo_pipeline_save":              "/unsaved/undo",
}

// UnsavedWriteTool is the tool of an unsaved-change write's lease path.
func UnsavedWriteTool(path string) (string, bool) {
	for tool, p := range unsavedWritePaths {
		if p == path {
			return tool, true
		}
	}
	return "", false
}

func unsavedRowsWords(rows []UnsavedPick) string {
	words := make([]string, 0, len(rows))
	for _, r := range rows {
		words = append(words, fmt.Sprintf("%s (version %d)", r.Path, r.Version))
	}
	return strings.Join(words, ", ")
}
