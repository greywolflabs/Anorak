// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"path"
	"strings"

	repo_model "gitea.dev/models/repo"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
)

// WorkflowFiles are a repo's workflow files as Actions runs them: the YAML files under the first workflow folder that
// exists. A file's EntryName, its path inside Dir, is the WorkflowID of its runs.
type WorkflowFiles struct {
	Dir   string
	Files []PipelineFile // Name is the EntryName
}

// Paths are the files' repo paths.
func (w *WorkflowFiles) Paths() []string {
	out := make([]string, 0, len(w.Files))
	for _, f := range w.Files {
		out = append(out, f.Path)
	}
	return out
}

// Callable are the files a workflow node of other may call, as ./<path>: those with on: workflow_call.
func (w *WorkflowFiles) Callable(other string) []string {
	var out []string
	for _, f := range w.Files {
		if f.Called && f.Path != other {
			out = append(out, "./"+f.Path)
		}
	}
	return out
}

// EntryName is a file's EntryName when it's one of these files' paths, else "".
func (w *WorkflowFiles) EntryName(p string) string {
	if w.Dir == "" || !strings.HasPrefix(p, w.Dir+"/") {
		return ""
	}
	return strings.TrimPrefix(p, w.Dir+"/")
}

// ActiveWorkflowDir is the workflow folder Actions runs a repo's workflows from at a commit: the first that exists, ""
// for none.
func ActiveWorkflowDir(ctx context.Context, repo *repo_model.Repository, commitSHA string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return "", err
	}
	for _, dir := range setting.Actions.WorkflowDirs {
		if _, err := commit.SubTree(ctx, gitRepo, dir); err == nil {
			return dir, nil
		} else if !git.IsErrNotExist(err) {
			return "", err
		}
	}
	return "", nil
}

// ListWorkflowFiles reads a repo's workflow files at a commit, each for whether a workflow node may call it.
func ListWorkflowFiles(ctx context.Context, repo *repo_model.Repository, commitSHA string) (*WorkflowFiles, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	dir, entries, err := actions_module.ListWorkflows(ctx, gitRepo, commit)
	if err != nil {
		return nil, err
	}
	res := &WorkflowFiles{Dir: dir}
	read := pipelineFileReader(ctx, gitRepo, commit)
	for _, e := range entries[:min(len(entries), maxParsedPipelineFiles)] {
		if !e.IsRegular() && !e.IsExecutable() {
			continue
		}
		f := PipelineFile{Path: path.Join(dir, e.Name()), Name: e.Name(), Broken: true}
		if content, err := read(f.Path); err == nil {
			if g, _ := pipeline.ParseGraph(f.Path, content); g != nil {
				f.Broken, f.Called, f.Description = false, g.Called, g.Description
			}
		}
		res.Files = append(res.Files, f)
	}
	return res, nil
}
