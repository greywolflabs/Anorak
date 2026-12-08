// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"

	"go.yaml.in/yaml/v4"
)

// FleetEditor is what the Fleet page's Edit tab opens with: the fleet repository's default branch head and its fleet
// files with the blobs a proposal's stale check compares
type FleetEditor struct {
	Repo     string            `json:"repo"`
	RepoID   int64             `json:"repo_id"`
	RepoLink string            `json:"repo_link"`
	Branch   string            `json:"branch"`
	Commit   string            `json:"commit"`
	Refused  string            `json:"refused"` // why Save can't open a pull request, "" when it can
	Files    []FleetEditorFile `json:"files"`   // fleet.yaml when it exists, then the templates by name
}

type FleetEditorFile struct {
	Path   string `json:"path"`
	Blob   string `json:"blob"`
	Folder bool   `json:"folder"` // a template with a build context folder, which the editor doesn't delete
	FleetEditResult
}

// FleetTemplateForm is a template file's fields as written, for the form; values the form can't show leave it nil
type FleetTemplateForm struct {
	Labels        []string `json:"labels"`
	From          string   `json:"from"`
	Packages      []string `json:"packages"`
	Run           []string `json:"run"`
	Containerfile string   `json:"containerfile"`
	CPU           string   `json:"cpu"`
	Memory        string   `json:"memory"`
	Lifetime      string   `json:"lifetime"`
	Repos         []string `json:"repos"`
	Refs          []string `json:"refs"`
	Events        []string `json:"events"`
	Secrets       []string `json:"secrets"`
	Cache         []string `json:"cache"`
}

// ReadFleetEditor reads the fleet files at the fleet repository's default branch, util.ErrNotExist without one
func ReadFleetEditor(ctx context.Context) (*FleetEditor, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil || gone {
		return nil, util.ErrNotExist
	}
	e := &FleetEditor{Repo: repo.FullName(), RepoID: repo.ID, RepoLink: repo.Link(), Branch: repo.DefaultBranch, Files: []FleetEditorFile{}}
	switch {
	case repo.IsEmpty:
		e.Refused = "the fleet repository has no commits yet: push a first commit to its default branch"
		return e, nil
	case repo.IsArchived:
		e.Refused = "the fleet repository is archived"
	case !repo.UnitEnabled(ctx, unit.TypePullRequests):
		e.Refused = "pull requests are off in " + repo.FullName()
	}
	return e, e.read(ctx, repo)
}

func (e *FleetEditor) read(ctx context.Context, repo *repo_model.Repository) error {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return err
	}
	e.Commit = commit.ID.String()
	entries, err := fleetEntries(ctx, gitRepo, commit)
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		e.Refused = problems.Error()
		return nil
	} else if err != nil {
		return err
	}
	folders := map[string]bool{}
	for _, en := range entries {
		if en.Kind == runnerfleet.EntryDir {
			folders[en.Path] = true
		}
	}
	for _, en := range entries {
		name, ok := fleetFilePath(en.Path)
		if !ok || en.Kind != runnerfleet.EntryFile || len(en.Data) > runnerfleet.MaxFileSize {
			continue
		}
		te, err := commit.GetTreeEntryByPath(ctx, gitRepo, en.Path)
		if err != nil {
			return err
		}
		f := FleetEditorFile{Path: en.Path, Blob: te.ID.String(), Folder: name != "" && folders[strings.TrimSuffix(en.Path, ".yaml")]}
		f.FleetEditResult = *fleetFileView(name, en.Data)
		e.Files = append(e.Files, f)
	}
	slices.SortStableFunc(e.Files, func(a, b FleetEditorFile) int {
		if (a.Path == runnerfleet.FleetFile) != (b.Path == runnerfleet.FleetFile) {
			if a.Path == runnerfleet.FleetFile {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	return nil
}

// fleetFileView parses a fleet file for the form: fleet.yaml's counts, or a template's fields, with its problems
func fleetFileView(name string, content []byte) *FleetEditResult {
	r := &FleetEditResult{Content: string(content)}
	var problems runnerfleet.Errors
	if name == "" {
		r.Counts, problems = runnerfleet.ParseFleet(content)
	} else {
		_, problems = runnerfleet.ParseTemplate(name, content)
		r.Form = templateForm(content)
	}
	r.Problems = fleetFindings(problems)
	return r
}

// templateForm reads a template's fields as written, nil when one has a shape the form can't show
func templateForm(content []byte) *FleetTemplateForm {
	f := &FleetTemplateForm{}
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil
	}
	if len(doc.Content) == 0 {
		return f
	}
	ok := true
	scalar := func(n *yaml.Node, to *string) {
		if n.Kind != yaml.ScalarNode || n.ShortTag() == "!!null" {
			ok = ok && n.ShortTag() == "!!null"
			return
		}
		*to = n.Value
	}
	list := func(n *yaml.Node, to *[]string) {
		if n.ShortTag() == "!!null" {
			return
		}
		if n.Kind != yaml.SequenceNode {
			ok = false
			return
		}
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				ok = false
				return
			}
			*to = append(*to, c.Value)
		}
	}
	fields := func(n *yaml.Node, each func(key string, v *yaml.Node)) {
		if n.Kind != yaml.MappingNode {
			ok = false
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			each(n.Content[i].Value, n.Content[i+1])
		}
	}
	fields(doc.Content[0], func(key string, v *yaml.Node) {
		switch key {
		case "labels":
			list(v, &f.Labels)
		case "image":
			fields(v, func(key string, v *yaml.Node) {
				switch key {
				case "from":
					scalar(v, &f.From)
				case "packages":
					list(v, &f.Packages)
				case "run":
					list(v, &f.Run)
				case "containerfile":
					scalar(v, &f.Containerfile)
				}
			})
		case "resources":
			fields(v, func(key string, v *yaml.Node) {
				switch key {
				case "cpu":
					scalar(v, &f.CPU)
				case "memory":
					scalar(v, &f.Memory)
				}
			})
		case "lifetime":
			scalar(v, &f.Lifetime)
		case "repos":
			list(v, &f.Repos)
		case "takes-jobs-from":
			fields(v, func(key string, v *yaml.Node) {
				switch key {
				case "refs":
					list(v, &f.Refs)
				case "events":
					list(v, &f.Events)
				}
			})
		case "secrets":
			list(v, &f.Secrets)
		case "cache":
			list(v, &f.Cache)
		}
	})
	if !ok {
		return nil
	}
	return f
}
