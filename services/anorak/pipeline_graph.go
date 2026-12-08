// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"path"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

const maxPipelineFileSize = 1024 * 1024

// ErrPipelineFileTooLarge is a pipeline or node file over maxPipelineFileSize, which the Pipelines tab won't read.
var ErrPipelineFileTooLarge = errors.New("the file is over 1 MiB")

// ReadPipelineGraph reads a CI repo's pipeline file at a commit, with every finding of ParseGraph and Validate. A broken
// file still returns its graph, so it can be drawn; one that isn't YAML at all returns no graph and a single finding. err
// is util.ErrNotExist for a file that isn't there or isn't a readable pipeline file, anything else for a failure.
func ReadPipelineGraph(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, file string) (g *pipeline.Graph, errs, warnings []pipeline.Finding, err error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, nil, nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, nil, nil, err
	}
	read := pipelineFileReader(ctx, gitRepo, commit)
	content, err := read(file)
	if errors.Is(err, ErrPipelineFileTooLarge) {
		return nil, []pipeline.Finding{{Message: err.Error()}}, nil, nil
	} else if err != nil {
		return nil, nil, nil, err
	}
	labels, err := runnerLabels(ctx, ciRepo.OwnerID)
	if err != nil {
		return nil, nil, nil, err
	}
	g, errs, warnings = BuildGraphView(file, content, read, labels)
	return g, errs, warnings, nil
}

// BuildGraphView parses and validates a pipeline file's content as the file page draws it, other files read through
// read. Content that isn't a graph at all answers no graph, with the parse error as its finding.
func BuildGraphView(file string, content []byte, read pipeline.Reader, labels pipeline.Labels) (g *pipeline.Graph, errs, warnings []pipeline.Finding) {
	g, err := pipeline.ParseGraph(file, content)
	if g == nil {
		return nil, []pipeline.Finding{{Message: err.Error()}}, nil
	}
	if fieldErrs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		for _, fe := range fieldErrs {
			errs = append(errs, pipeline.Finding{Field: fe.Field, Message: fe.Message})
		}
	}
	g.ResolveNodeFiles(read)
	validationErrs, warnings := g.Validate(pipeline.Options{Read: read, Labels: labels, CallsAbove: 1}) // a trigger runs a pipeline file under a generated caller
	return g, append(errs, validationErrs...), warnings
}

// ReadPipelineSource reads a pipeline, node or MCP server file's text at a commit through the same checks as
// ReadPipelineGraph: util.ErrNotExist when it isn't a readable file of those kinds there, ErrPipelineFileTooLarge when
// it's over the limit, anything else for a failure.
func ReadPipelineSource(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, file string) ([]byte, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if fileKind(file) == "" {
		return nil, util.NewNotExistErrorf("%s isn't a pipeline, node or MCP server file", file)
	}
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	return pipelineFileReader(ctx, gitRepo, commit)(file)
}

// pipelineFileReader reads the CI repo's YAML files at the commit, which pipeline files may call, and its node files:
// no other paths, links or submodules.
func pipelineFileReader(ctx context.Context, gitRepo *git.Repository, commit *git.Commit) pipeline.Reader {
	return func(p string) ([]byte, error) {
		if path.Clean(p) != p || strings.HasPrefix(p, "../") || path.IsAbs(p) || !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml") && !strings.HasPrefix(p, "nodes/") {
			return nil, util.NewNotExistErrorf("%s isn't a YAML or node file", p)
		}
		entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, p)
		if git.IsErrNotExist(err) {
			return nil, util.NewNotExistErrorf("%s isn't at this commit", p)
		} else if err != nil {
			return nil, err
		}
		if !entry.IsRegular() && !entry.IsExecutable() {
			return nil, util.NewNotExistErrorf("%s isn't a regular file", p)
		}
		blob := entry.Blob(gitRepo)
		if blob.Size(ctx) > maxPipelineFileSize {
			return nil, ErrPipelineFileTooLarge
		}
		content, err := blob.GetBlobContent(ctx, maxPipelineFileSize)
		return []byte(content), err
	}
}

// readRunNodeFile reads a node file of a run's CI repo at the run's CI commit, for the built-in runner.
func readRunNodeFile(ctx context.Context, run *actions_model.ActionRun, p string) ([]byte, error) {
	if !pipeline.IsNodeFilePath(p) {
		return nil, util.NewNotExistErrorf("%s isn't a node file", p)
	}
	if content, isTest, err := readTestNodeFile(ctx, run, p); err != nil || isTest {
		return content, err
	}
	return readRunCIFile(ctx, run, p)
}

// readRunCIFile reads a YAML file of a run's CI repo at the run's CI commit.
func readRunCIFile(ctx context.Context, run *actions_model.ActionRun, p string) ([]byte, error) {
	ciRepo, err := repo_model.GetRepositoryByID(ctx, run.WorkflowRepoID)
	if err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, run.WorkflowCommitSHA)
	if err != nil {
		return nil, err
	}
	return pipelineFileReader(ctx, gitRepo, commit)(p)
}

// runnerLabels lists the labels of the runners that can take a CI repo's jobs: its owner's and the instance's, since the
// code repos that run its pipelines share its owner and tasks are picked per run repo.
func runnerLabels(ctx context.Context, ownerID int64) (pipeline.Labels, error) {
	runners, err := db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{OwnerID: ownerID, WithAvailable: true})
	if err != nil {
		return pipeline.Labels{}, err
	}
	labels := pipeline.Labels{Known: true, Runners: make([][]string, 0, len(runners))}
	for _, r := range runners {
		own := make([]string, 0, len(r.AgentLabels))
		for _, l := range r.AgentLabels {
			name, _, _ := strings.Cut(l, ":")
			own = append(own, name)
		}
		labels.Names = append(labels.Names, own...)
		labels.Runners = append(labels.Runners, own)
	}
	return labels, nil
}
