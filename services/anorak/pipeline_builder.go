// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"path"
	"regexp"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

const (
	maxListedPipelineFiles = 200
	maxParsedPipelineFiles = 1000 // bounds the reads behind Called by
	maxReadNodeFiles       = 100
)

// PipelineRef is the commit a Pipelines tab page reads, with the branch, tag or commit it was asked for.
type PipelineRef struct {
	Type   string `json:"type"` // branch, tag or commit
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

var fullCommitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ResolvePipelineRef resolves a typed ref once, so every read of a page sees the same commit. An empty ref is the default
// branch; a commit must be given as its full ID. Anything that doesn't resolve is util.ErrNotExist.
func ResolvePipelineRef(ctx context.Context, ciRepo *repo_model.Repository, refType, ref string) (PipelineRef, error) {
	notFound := util.NewNotExistErrorf("ref %s %s not found", refType, ref)
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return PipelineRef{}, err
	}
	defer closer.Close()

	var ciType anorak_model.CIRefType
	switch refType {
	case "", "branch":
		refType, ciType = "branch", anorak_model.CIRefBranch
		if ref == "" {
			ref = ciRepo.DefaultBranch
		}
	case "tag":
		ciType = anorak_model.CIRefTag
	case "commit":
		if !fullCommitID.MatchString(ref) {
			return PipelineRef{}, notFound
		}
		commit, err := gitRepo.GetCommit(ctx, ref)
		if git.IsErrNotExist(err) {
			return PipelineRef{}, notFound
		} else if err != nil {
			return PipelineRef{}, err
		}
		if commit.ID.String() != ref { // an annotated tag's object ID peels to its commit, but isn't one
			return PipelineRef{}, notFound
		}
		return PipelineRef{Type: refType, Name: ref, Commit: ref}, nil
	default:
		return PipelineRef{}, notFound
	}
	if !git.IsValidRefPattern(ref) {
		return PipelineRef{}, notFound
	}
	sha, refErr, err := resolveCIRef(ctx, gitRepo, ciType, ref, ciRepo.DefaultBranch)
	if err != nil {
		return PipelineRef{}, err
	}
	if refErr != nil {
		return PipelineRef{}, notFound
	}
	commit, err := gitRepo.GetCommit(ctx, sha) // peels an annotated tag to the commit it names
	if git.IsErrNotExist(err) {
		return PipelineRef{}, notFound // a tag can name a tree or blob instead
	} else if err != nil {
		return PipelineRef{}, err
	}
	return PipelineRef{Type: refType, Name: ref, Commit: commit.ID.String()}, nil
}

// PipelineFile is one of a CI repo's pipeline files, as the Pipelines tab lists it.
type PipelineFile struct {
	Path        string `json:"path"`
	Folder      string `json:"folder"` // its folder, "" at the root
	Name        string `json:"name"`
	Description string `json:"description"`
	Broken      bool   `json:"broken"` // isn't YAML a graph can be read from
	Called      bool   `json:"called"` // declares on.workflow_call, so a workflow node can call it
}

func (f PipelineFile) Base() string { return path.Base(f.Path) }

// NodeFileSummary is one of a CI repo's node files, as the file list and + Add node show it.
type NodeFileSummary struct {
	Path        string        `json:"path"`
	Name        string        `json:"name"`
	Title       string        `json:"title"`
	Description string        `json:"description,omitempty"`
	Kind        pipeline.Kind `json:"kind,omitempty"`
	Broken      bool          `json:"broken,omitempty"` // doesn't read or validate, so + Add node leaves it out
	UsedBy      int           `json:"used_by"`          // the custom nodes using it among the pipeline files read
}

var nodeKindOrder = []pipeline.Kind{pipeline.KindAgent, pipeline.KindPrompt, pipeline.KindTool}

type PipelineFiles struct {
	Files     []PipelineFile `json:"files"`      // root files first, then by folder and name, at most maxListedPipelineFiles
	More      int            `json:"more"`       // files past the cap, or past the files read; they still open when asked for
	NodeFiles int            `json:"node_files"` // node files in nodes/
	// Nodes are the first maxReadNodeFiles node files by path, in the order agent, prompt, tool, then by name, broken ones last
	Nodes []NodeFileSummary `json:"nodes"`
	// UsesUnknown says a pipeline file couldn't be read or parsed while naming a node file, so UsedBy may be short
	UsesUnknown bool                `json:"uses_unknown,omitempty"`
	CalledBy    map[string][]string `json:"called_by"` // a pipeline file's path to the files whose workflow nodes call it
	// CalledByPartial says CalledBy comes from only the first maxParsedPipelineFiles files, so callers past them are missing
	CalledByPartial bool `json:"called_by_partial"`
}

// ListPipelineFiles lists a CI repo's pipeline files at a commit, in every folder, with which files call which. YAML
// without jobs:, like a config file, is no workflow and isn't listed.
func ListPipelineFiles(ctx context.Context, ciRepo *repo_model.Repository, commitSHA string) (*PipelineFiles, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	entries, err := commit.Tree().ListEntriesRecursiveFast(ctx, gitRepo)
	if err != nil {
		return nil, err
	}
	res := &PipelineFiles{Files: []PipelineFile{}, Nodes: []NodeFileSummary{}, CalledBy: map[string][]string{}}
	var paths, nodePaths []string
	for _, e := range entries {
		p := e.Name()
		if !e.IsRegular() && !e.IsExecutable() {
			continue
		}
		if pipeline.IsNodeFilePath(p) {
			nodePaths = append(nodePaths, p)
		} else if pipeline.IsPipelinePath(p) {
			paths = append(paths, p)
		}
	}
	res.NodeFiles = len(nodePaths)
	slices.SortFunc(paths, func(a, b string) int { return cmp.Or(cmp.Compare(folderOf(a), folderOf(b)), cmp.Compare(a, b)) }) // the root's "" first

	read := pipelineFileReader(ctx, gitRepo, commit)
	listed := 0
	usedBy := map[string]int{}
	res.UsesUnknown = len(paths) > maxParsedPipelineFiles
	for _, p := range paths[:min(len(paths), maxParsedPipelineFiles)] {
		f := PipelineFile{Path: p, Folder: folderOf(p), Name: strings.TrimSuffix(strings.TrimSuffix(path.Base(p), ".yaml"), ".yml")}
		var g *pipeline.Graph
		var parseErr error
		content, err := read(p)
		if err == nil {
			if jobs, err := pipeline.HasJobs(content); err == nil && !jobs {
				continue
			}
			g, parseErr = pipeline.ParseGraph(p, content)
		}
		if g == nil {
			f.Broken = true
			res.UsesUnknown = true // it may use node files, so their counts can't be known
		} else {
			res.UsesUnknown = res.UsesUnknown || parseErr != nil // a partial graph may hide a use
			for _, n := range g.Nodes {
				if n.Kind == pipeline.KindCustom {
					usedBy[n.Uses]++
				}
			}
			f.Name = cmp.Or(g.Name, f.Name)
			f.Description = g.Description
			f.Called = g.Called
			for _, n := range g.Nodes {
				if n.Kind == pipeline.KindWorkflow && n.IsLocalCall() && pipeline.IsPipelinePath(n.Uses) && !slices.Contains(res.CalledBy[n.Uses], p) {
					res.CalledBy[n.Uses] = append(res.CalledBy[n.Uses], p)
				}
			}
		}
		if listed++; listed <= maxListedPipelineFiles {
			res.Files = append(res.Files, f)
		}
	}
	res.More = listed - len(res.Files) + max(len(paths)-maxParsedPipelineFiles, 0)
	res.CalledByPartial = len(paths) > maxParsedPipelineFiles
	slices.Sort(nodePaths)
	for _, p := range nodePaths[:min(len(nodePaths), maxReadNodeFiles)] {
		s := NodeFileSummary{Path: p, Name: fileStem(p), Title: fileStem(p), UsedBy: usedBy[p], Broken: true}
		if content, err := read(p); err == nil {
			if nf, err := pipeline.ParseNodeFile(p, content); err == nil {
				s.Title, s.Description, s.Kind = nf.Title, nf.Description, nf.Kind
				errs, _ := nf.Validate(pipeline.Options{})
				s.Broken = len(errs) > 0 || !slices.Contains(nodeKindOrder, nf.Kind)
			}
		}
		res.Nodes = append(res.Nodes, s)
	}
	slices.SortStableFunc(res.Nodes, func(a, b NodeFileSummary) int {
		return cmp.Or(compareBool(a.Broken, b.Broken), cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)), cmp.Compare(a.Name, b.Name))
	})
	return res, nil
}

func kindRank(k pipeline.Kind) int {
	if i := slices.Index(nodeKindOrder, k); i >= 0 {
		return i
	}
	return len(nodeKindOrder)
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// NodeKindCount is how many valid node files of a kind the list read.
type NodeKindCount struct {
	Kind  pipeline.Kind
	Count int
}

// NodeKindCounts counts the valid node files read by kind, in kind order, leaving out kinds with none.
func (f *PipelineFiles) NodeKindCounts() []NodeKindCount {
	var out []NodeKindCount
	for _, k := range nodeKindOrder {
		n := 0
		for _, s := range f.Nodes {
			if !s.Broken && s.Kind == k {
				n++
			}
		}
		if n > 0 {
			out = append(out, NodeKindCount{Kind: k, Count: n})
		}
	}
	return out
}

// BrokenNodeFiles counts the node files read that + Add node leaves out.
func (f *PipelineFiles) BrokenNodeFiles() int {
	n := 0
	for _, s := range f.Nodes {
		if s.Broken {
			n++
		}
	}
	return n
}

// PipelineFolder is one folder's run of files in a sorted file list.
type PipelineFolder struct {
	Folder string
	Files  []PipelineFile
}

// Folders groups ListPipelineFiles' files by folder, keeping their order.
func Folders(files []PipelineFile) []PipelineFolder {
	var out []PipelineFolder
	for _, f := range files {
		if len(out) == 0 || out[len(out)-1].Folder != f.Folder {
			out = append(out, PipelineFolder{Folder: f.Folder})
		}
		out[len(out)-1].Files = append(out[len(out)-1].Files, f)
	}
	return out
}

func folderOf(p string) string {
	if dir := path.Dir(p); dir != "." {
		return dir
	}
	return ""
}
