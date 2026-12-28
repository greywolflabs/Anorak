// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"

	"go.yaml.in/yaml/v4"
)

const (
	// MaxChangesetFiles and MaxChangesetSize bound the unsaved changes the Pipelines tab holds for one branch.
	MaxChangesetFiles = 20
	MaxChangesetSize  = 4 * 1024 * 1024
	// MaxChangesetBody bounds a request carrying a changeset: JSON can double its text with escapes
	MaxChangesetBody = 2*MaxChangesetSize + 2*maxPipelineFileSize + 64*1024
	maxPipelinePath  = 255
)

// FileDraft is one pipeline file of the changeset a branch's pages share, keyed by its path: a file the person created,
// a change to one at the branch's commit, one renamed (keyed by its new path) or one deleted.
type FileDraft struct {
	Op       string `json:"op"`             // create, update, rename or delete
	From     string `json:"from,omitempty"` // a renamed file's path at the commit
	Content  string `json:"content"`
	Original string `json:"original,omitempty"` // the file at the commit, for a draft of a file there
	Blob     string `json:"blob,omitempty"`     // its blob at the commit
	// Node is a node file's kind, title and whether it validates, as the server read the draft; answers only
	Node *NodeFileMeta `json:"node,omitempty"`
	// Server is an MCP server file's description and problem, as the server read the draft; answers only
	Server *MCPServerMeta `json:"server,omitempty"`
}

// ChangesetError refuses a file operation or proposal for a reason the person can fix.
type ChangesetError struct{ Message string }

func (e *ChangesetError) Error() string { return e.Message }

// canonicalPath says whether p is the one spelling git and the pages use: no empty, . or .. folder, no backslash, at
// most 255 bytes.
func canonicalPath(p string) bool {
	if p == "" || len(p) > maxPipelinePath || !utf8.ValidString(p) || strings.Contains(p, `\`) || path.Clean(p) != p || strings.HasPrefix(p, "/") {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// CanonicalPipelinePath says whether p names a pipeline file by its canonical path.
func CanonicalPipelinePath(p string) bool {
	return canonicalPath(p) && pipeline.IsPipelinePath(p)
}

// The kinds of file the changeset holds, each in its own place: a file never moves between them.
const (
	kindPipeline = "pipeline"
	kindNode     = "node"
	kindMCP      = "mcp"
	kindWorkflow = "workflow" // a file in a workflow folder, edited in the repo that holds it
)

// fileKind is the kind of file a path names, "" for none the changeset holds.
func fileKind(p string) string {
	switch {
	case pipeline.IsNodeFilePath(p):
		return kindNode
	case pipeline.IsMCPServerPath(p):
		return kindMCP
	case pipeline.IsPipelinePath(p):
		return kindPipeline
	case IsWorkflowFilePath(p):
		return kindWorkflow
	}
	return ""
}

// IsWorkflowFilePath reports whether a cleaned repo path is a workflow file: YAML in a workflow folder.
func IsWorkflowFilePath(p string) bool {
	return canonicalPath(p) && pipeline.InWorkflowDir(p) && (strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml"))
}

// OnlyWorkflowFiles reports whether every path of a changeset is a workflow file, which is all a repo that isn't a
// pipeline repo may change from the builder.
func OnlyWorkflowFiles(drafts map[string]FileDraft) bool {
	for p, d := range drafts {
		if !IsWorkflowFilePath(p) || d.From != "" && !IsWorkflowFilePath(d.From) {
			return false
		}
	}
	return true
}

// CanonicalChangesetPath says whether p names a file the changeset may hold by its canonical path: a pipeline file, a
// node file, an MCP server file or a workflow file.
func CanonicalChangesetPath(p string) bool {
	return canonicalPath(p) && fileKind(p) != ""
}

// BlankPipelineFile is a new file with no nodes: its name and an empty jobs: that + Add node fills. Without on:, it runs
// from a code repo's trigger, as pipelines.md says.
func BlankPipelineFile(p string) []byte {
	return blankPipelineFile(p, "")
}

// StartsOnChoices are the New pipeline dialog's answers to "What starts it?", in its order, and what each writes in on:,
// with %s the code repo's default branch.
var StartsOnChoices = []struct{ Key, On string }{
	{"push_pr", "on:\n  push:\n    branches: [%s]\n  pull_request:\n"},
	{"schedule", "on:\n  schedule:\n    - cron: '0 2 * * *'\n"},
	{"issue", "on:\n  issues:\n    types: [opened]\n"},
	{"manual", "on:\n  workflow_dispatch:\n"},
	{"before_publishing", "on:\n  before_publishing:\n"},
	{"none", ""},
}

// blankPipelineFile is BlankPipelineFile with on: written from a StartsOnChoices line.
func blankPipelineFile(p, on string) []byte {
	name, _ := yaml.Marshal(map[string]string{"name": fileStem(p)})
	return append(name, "\n"+on+"jobs:\n"...)
}

// startsOnText is the on: a StartsOnChoices key writes for a code repo whose default branch is branch.
func startsOnText(key, branch string) (string, error) {
	for _, c := range StartsOnChoices {
		if c.Key != key {
			continue
		}
		if !strings.Contains(c.On, "%s") {
			return c.On, nil
		}
		quoted, err := yaml.Marshal([]string{branch})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(c.On, strings.Trim(strings.TrimPrefix(strings.TrimSpace(string(quoted)), "- "), "\n")), nil
	}
	return "", &ChangesetError{Message: "pick what starts it"}
}

// CheckChangeset refuses a changeset the page couldn't have made: too many or too large files, paths that aren't
// canonical, unknown operations.
func CheckChangeset(drafts map[string]FileDraft) error {
	return checkChangesetWithin(drafts, proposalLimits)
}

var proposalLimits = changesetLimits{files: MaxChangesetFiles, size: MaxChangesetSize, what: "one proposal", tooLarge: "the changes are over 4 MiB: propose some of them first"}

// changesetLimits are how many files and how much text a changeset may hold, and how a refusal says so.
type changesetLimits struct {
	files, size    int
	what, tooLarge string
}

func checkChangesetWithin(drafts map[string]FileDraft, limits changesetLimits) error {
	if len(drafts) > limits.files {
		return &ChangesetError{Message: fmt.Sprintf("at most %d files can change in %s", limits.files, limits.what)}
	}
	size := 0
	froms := map[string]bool{}
	for p, d := range drafts {
		if !CanonicalChangesetPath(p) {
			return &ChangesetError{Message: p + " isn't a pipeline, node, MCP server or workflow file's path"}
		}
		switch d.Op {
		case "create", "update", "delete":
			if d.From != "" {
				return &ChangesetError{Message: p + ": only a renamed file has a from"}
			}
		case "rename":
			if _, taken := drafts[d.From]; !CanonicalChangesetPath(d.From) || taken || froms[d.From] || d.From == p {
				return &ChangesetError{Message: p + " is renamed from a path that isn't free"}
			}
			if fileKind(p) != fileKind(d.From) {
				return &ChangesetError{Message: p + ": pipeline, node, MCP server and workflow files can't be renamed into each other"}
			}
			froms[d.From] = true
		default:
			return &ChangesetError{Message: fmt.Sprintf("unknown change %q to %s", d.Op, p)}
		}
		if len(d.Content) > maxPipelineFileSize {
			return &ChangesetError{Message: p + ": " + ErrPipelineFileTooLarge.Error()}
		}
		size += len(d.Content)
		for q := range drafts {
			if strings.HasPrefix(q, p+"/") {
				return &ChangesetError{Message: q + " is inside " + p}
			}
		}
	}
	if size > limits.size {
		return &ChangesetError{Message: limits.tooLarge}
	}
	return nil
}

// goneFiles are the paths the changeset removes: deleted files and the old paths of renamed ones.
func goneFiles(drafts map[string]FileDraft) map[string]bool {
	gone := map[string]bool{}
	for p, d := range drafts {
		switch d.Op {
		case "delete":
			gone[p] = true
		case "rename":
			gone[d.From] = true
		}
	}
	return gone
}

// overlayReader reads the changeset's files as their drafts, the paths it removes as missing, and every other file as
// read does.
func overlayReader(read pipeline.Reader, drafts map[string]FileDraft) pipeline.Reader {
	gone := goneFiles(drafts)
	return func(p string) ([]byte, error) {
		if gone[p] {
			return nil, util.NewNotExistErrorf("%s is removed by the changes", p)
		}
		if d, ok := drafts[p]; ok {
			return []byte(d.Content), nil
		}
		return read(p)
	}
}

// NewFileInput is + New file's request: a path, the file it copies ("" for a blank one), the kind of a blank node file
// or + Add server's form, and the branch's changeset.
type NewFileInput struct {
	CIRepo *repo_model.Repository
	Commit string
	Path   string
	Source string
	Kind   pipeline.Kind    // agent, prompt or tool for a node file in nodes/
	MCP    *MCPServerFields // a server file in mcp/
	Drafts map[string]FileDraft
	// StartsOn is a blank pipeline file's answer to "What starts it?" a StartsOnChoices key
	// ("" asks nothing), and CodeBranch that repository's default branch
	StartsOn, CodeBranch string
}

// CheckNewFilePath refuses a new file's path that doesn't fit what it is: a pipeline file, a node file or an MCP server.
func CheckNewFilePath(in NewFileInput) error {
	nodeFile := in.Kind != ""
	switch {
	case in.MCP != nil && (nodeFile || in.Source != "" || !canonicalPath(in.Path) || !pipeline.IsMCPServerPath(in.Path)):
		return &ChangesetError{Message: "a server's name has lowercase letters, digits and -, like slack, and its file sits in mcp/"}
	case in.MCP == nil && pipeline.IsMCPServerPath(in.Path):
		return &ChangesetError{Message: "a file in mcp/ is an MCP server: add it with + Add server"}
	case in.MCP != nil:
	case nodeFile && (!canonicalPath(in.Path) || !pipeline.IsNodeFilePath(in.Path)):
		return &ChangesetError{Message: "a node file sits directly in nodes/, named like a job, ending in .yaml or .yml: nodes/security-review.yaml"}
	case !nodeFile && pipeline.IsNodeFilePath(in.Path):
		return &ChangesetError{Message: "a file in nodes/ is a node file: start it from a blank agent, prompt or tool node"}
	case !nodeFile && !CanonicalPipelinePath(in.Path):
		return &ChangesetError{Message: "the name must end in .yaml or .yml, outside nodes/, runners/, mcp/ and the workflow folders, with no empty, . or .. folder"}
	}
	return nil
}

// NewPipelineFile answers the draft of a new file, created at the branch's commit as a blank file, a blank node file or
// a copy of another file as it is in the changeset. Nothing is written.
func NewPipelineFile(ctx context.Context, in NewFileInput) (FileDraft, error) {
	if err := CheckChangeset(in.Drafts); err != nil {
		return FileDraft{}, err
	}
	if err := CheckNewFilePath(in); err != nil {
		return FileDraft{}, err
	}
	nodeFile := in.Kind != ""
	if len(in.Drafts) >= MaxChangesetFiles {
		return FileDraft{}, &ChangesetError{Message: fmt.Sprintf("at most %d files can change in one proposal: propose these first", MaxChangesetFiles)}
	}
	if err := pathFree(ctx, in.CIRepo, in.Commit, in.Path, in.Drafts); err != nil {
		return FileDraft{}, err
	}
	if in.MCP != nil {
		return newMCPServerDraft(in.Path, *in.MCP)
	}
	if nodeFile {
		content, err := pipeline.BlankNodeFile(in.Path, in.Kind)
		if err != nil {
			return FileDraft{}, &ChangesetError{Message: err.Error()}
		}
		return FileDraft{Op: "create", Content: string(content), Node: NodeFileMetaOf(in.Path, content)}, nil
	}
	if in.Source == "" {
		on := ""
		if in.StartsOn != "" {
			var err error
			if on, err = startsOnText(in.StartsOn, in.CodeBranch); err != nil {
				return FileDraft{}, err
			}
		}
		return FileDraft{Op: "create", Content: string(blankPipelineFile(in.Path, on))}, nil
	}
	if d, ok := in.Drafts[in.Source]; ok && d.Op == "delete" || goneFiles(in.Drafts)[in.Source] {
		return FileDraft{}, &ChangesetError{Message: in.Source + " is removed in your changes"}
	} else if ok {
		return FileDraft{Op: "create", Content: d.Content}, nil
	}
	content, err := ReadPipelineSource(ctx, in.CIRepo, in.Commit, in.Source)
	if errors.Is(err, util.ErrNotExist) {
		return FileDraft{}, &ChangesetError{Message: in.Source + " isn't a pipeline file on this branch"}
	} else if err != nil {
		return FileDraft{}, err
	}
	return FileDraft{Op: "create", Content: string(content)}, nil
}

// KeepCopyFile answers the draft of a second copy of a file, holding content, at a free path that fits the file's kind
// (a pipeline, node or MCP server file): how a browser's older edits are kept beside the file the page shows.
func KeepCopyFile(ctx context.Context, in NewFileInput, content string) (FileDraft, error) {
	if err := CheckChangeset(in.Drafts); err != nil {
		return FileDraft{}, err
	}
	node, server := pipeline.IsNodeFilePath(in.Path), pipeline.IsMCPServerPath(in.Path)
	if !canonicalPath(in.Path) || !node && !server && !CanonicalPipelinePath(in.Path) {
		return FileDraft{}, &ChangesetError{Message: in.Path + " isn't a pipeline, node or MCP server file's path"}
	}
	if len(in.Drafts) >= MaxChangesetFiles {
		return FileDraft{}, &ChangesetError{Message: fmt.Sprintf("at most %d files can change in one proposal: propose these first", MaxChangesetFiles)}
	}
	if err := pathFree(ctx, in.CIRepo, in.Commit, in.Path, in.Drafts); err != nil {
		return FileDraft{}, err
	}
	d := FileDraft{Op: "create", Content: content}
	if node {
		d.Node = NodeFileMetaOf(in.Path, []byte(content))
	} else if server {
		d.Server = MCPServerMetaOf(in.Path, []byte(content))
	}
	return d, CheckChangeset(map[string]FileDraft{in.Path: d}) // its size counts as any draft's
}

// pathFree refuses a new file's path when anything is at it, in the commit or the changeset, or when one of its folders
// is a file there; a file inside it is fine.
func pathFree(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, p string, drafts map[string]FileDraft) error {
	taken := func(q string) error { return &ChangesetError{Message: q + " exists: pick another name"} }
	if _, ok := drafts[p]; ok {
		return taken(p)
	}
	for q := range drafts {
		if strings.HasPrefix(q, p+"/") || strings.HasPrefix(p, q+"/") {
			return taken(q)
		}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return err
	}
	for q := p; q != "."; q = path.Dir(q) {
		entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, q)
		if git.IsErrNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if q == p || !entry.IsDir() {
			return taken(q)
		}
	}
	return nil
}

// PipelinePathFree says whether nothing is at p in the commit, so a draft-only file may take it.
func PipelinePathFree(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, p string) (bool, error) {
	err := pathFree(ctx, ciRepo, commitSHA, p, nil)
	if _, refused := errors.AsType[*ChangesetError](err); refused {
		return false, nil
	}
	return err == nil, err
}

// OverlayEditorInput puts the changeset's other files over what ReadNodeEditorInput read: the reader answers their
// drafts, and the files a workflow node may pick include the new ones.
func OverlayEditorInput(read pipeline.Reader, files []string, drafts map[string]FileDraft, file string) (pipeline.Reader, []string) {
	if len(drafts) == 0 {
		return read, files
	}
	gone := goneFiles(drafts)
	out := slices.DeleteFunc(slices.Clone(files), func(p string) bool { return gone[p] })
	for _, p := range slices.Sorted(maps.Keys(drafts)) {
		if op := drafts[p].Op; (op == "create" || op == "rename") && fileKind(p) == calleeKind(file) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return overlayReader(read, drafts), out
}

// calleeKind is the kind of file a workflow node of file is offered: workflow files call workflow files.
func calleeKind(file string) string {
	return util.Iif(fileKind(file) == kindWorkflow, kindWorkflow, kindPipeline)
}

// CallableDrafts are the changeset's files a workflow node of file may call (on: workflow_call), as ./<path>.
func CallableDrafts(drafts map[string]FileDraft, file string) []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(drafts)) {
		if drafts[p].Op == "delete" || fileKind(p) != calleeKind(file) || p == file {
			continue
		}
		if g, _ := pipeline.ParseGraph(p, []byte(drafts[p].Content)); g != nil && g.Called {
			out = append(out, "./"+p)
		}
	}
	return out
}

// FileCaller is a workflow node calling a pipeline file.
type FileCaller struct {
	File string `json:"file"`
	Node string `json:"node"`
}

// effectiveFiles reads every pipeline and node file of the commit with the changeset on top: the drafts' content, removed
// paths gone. A file too large to read can't run: it's left out and named in tooLarge, for the checks that must fail
// closed. Workflow files aren't read: the builder never renames or deletes them, and they call no pipeline file.
func effectiveFiles(ctx context.Context, ciRepo *repo_model.Repository, commitSHA string, drafts map[string]FileDraft) (files map[string][]byte, tooLarge []string, err error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, nil, err
	}
	entries, err := commit.Tree().ListEntriesRecursiveFast(ctx, gitRepo)
	if err != nil {
		return nil, nil, err
	}
	read := pipelineFileReader(ctx, gitRepo, commit)
	files = map[string][]byte{}
	gone := goneFiles(drafts)
	for _, e := range entries {
		if p := e.Name(); (e.IsRegular() || e.IsExecutable()) && isScannedFile(p) {
			if len(files)+len(tooLarge) == maxParsedPipelineFiles {
				return nil, nil, &ChangesetError{Message: fmt.Sprintf("over %d pipeline files: who calls or uses this file can't be checked", maxParsedPipelineFiles)}
			}
			if content, err := read(p); err == nil {
				files[p] = content
			} else if errors.Is(err, ErrPipelineFileTooLarge) {
				if _, drafted := drafts[p]; !drafted && !gone[p] {
					tooLarge = append(tooLarge, p)
				}
			} else if !errors.Is(err, util.ErrNotExist) {
				return nil, nil, err
			}
		}
	}
	for p := range gone {
		delete(files, p)
	}
	for p, d := range drafts {
		if d.Op != "delete" && isScannedFile(p) {
			files[p] = []byte(d.Content)
		}
	}
	return files, tooLarge, nil
}

// isScannedFile says whether a file may name another: pipeline files call files and use node files, and both use MCP
// servers.
func isScannedFile(p string) bool {
	return pipeline.IsPipelinePath(p) || pipeline.IsNodeFilePath(p)
}

// nodeFileUsers lists the custom nodes using the node file target among files, skipping the paths skip says. It fails
// closed: a file that may use target but can't be checked refuses.
func nodeFileUsers(files map[string][]byte, tooLarge []string, target string, skip func(string) bool) ([]FileCaller, error) {
	users, unknown := scanNodeFileUsers(files, tooLarge, target, skip)
	if len(unknown) > 0 {
		return nil, &ChangesetError{Message: unknown[0].Message}
	}
	return users, nil
}

// scanNodeFileUsers lists the custom nodes using target and, in unknown, each file that may use it but can't be checked:
// too large to read, not YAML a whole graph reads from, or naming target where no custom node of its own uses it. Every
// uses: is read as the graph does, so ./nodes/../nodes/x.yaml and $/nodes/x.yaml name nodes/x.yaml too.
func scanNodeFileUsers(files map[string][]byte, tooLarge []string, target string, skip func(string) bool) (users []FileCaller, unknown []ProposalFinding) {
	for _, p := range tooLarge {
		if !skip(p) && pipeline.IsPipelinePath(p) {
			unknown = append(unknown, ProposalFinding{File: p, Message: p + " is too large to check whether it uses " + target + ": fix it first"})
		}
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if skip(p) || !pipeline.IsPipelinePath(p) {
			continue
		}
		if jobs, err := pipeline.HasJobs(files[p]); err == nil && !jobs {
			continue // a config file, no workflow
		}
		g, err := pipeline.ParseGraph(p, files[p])
		if g == nil || err != nil {
			unknown = append(unknown, ProposalFinding{File: p, Message: p + " can't be read whole as a pipeline file, so it may use " + target + ": fix it first"})
			continue
		}
		for _, n := range g.Nodes {
			switch {
			case n.Kind == pipeline.KindCustom && n.Uses == target:
				users = append(users, FileCaller{File: p, Node: n.ID})
			case n.Kind == pipeline.KindWorkflow && n.Uses == target || slices.ContainsFunc(n.Steps, func(st pipeline.Step) bool { u, _ := pipeline.NodeFileUses(st.Uses); return u == target }):
				unknown = append(unknown, ProposalFinding{File: p, Node: n.ID, Message: fmt.Sprintf("%s names %s in node %s, which isn't a node of its own: fix it first", p, target, n.ID)})
			}
		}
	}
	return users, unknown
}

// callersOf lists the workflow nodes calling target among files, skipping the paths skip says. A file that can't be
// parsed but names target refuses: it may call it.
func callersOf(files map[string][]byte, target string, skip func(string) bool) ([]FileCaller, error) {
	var out []FileCaller
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if p == target || skip(p) || !pipeline.IsPipelinePath(p) {
			continue
		}
		g, _ := pipeline.ParseGraph(p, files[p])
		if g == nil {
			if mentionsPath(files[p], target) {
				return nil, &ChangesetError{Message: p + " can't be read as a pipeline file and may call " + target + ": fix it first"}
			}
			continue
		}
		for _, n := range g.Nodes {
			if n.Kind == pipeline.KindWorkflow && n.IsLocalCall() && n.Uses == target {
				out = append(out, FileCaller{File: p, Node: n.ID})
			}
		}
	}
	return out, nil
}

// FileOpInput is a rename or delete of a pipeline file as the branch's changeset has it.
type FileOpInput struct {
	CIRepo *repo_model.Repository
	Commit string
	Path   string
	To     string // a rename's new path
	Drafts map[string]FileDraft
}

// FileOpResult is the changeset's entries a rename or delete changes (nil removes one) and the callers it found.
type FileOpResult struct {
	Entries map[string]*FileDraft `json:"entries"`
	Callers []FileCaller          `json:"callers"`
}

// startedDraft is path's draft, or one starting from the file at the commit.
func startedDraft(ctx context.Context, in FileOpInput, p string, content []byte) (FileDraft, bool, error) {
	if d, ok := in.Drafts[p]; ok {
		return d, true, nil
	}
	blob, err := PipelineFileBlobID(ctx, in.CIRepo, in.Commit, p)
	return FileDraft{Op: "update", Content: string(content), Original: string(content), Blob: blob}, false, err
}

// fileOp is what a rename or delete works from: the pipeline and node files with the changeset on top, and the file's
// own content.
type fileOp struct {
	files    map[string][]byte
	tooLarge []string
	own      []byte
	kind     string
	mcpRefs  []mcpRef // the fields naming the server's tools, for a server file, as users last found them
}

func prepareFileOp(ctx context.Context, in FileOpInput) (*fileOp, error) {
	if err := CheckChangeset(in.Drafts); err != nil {
		return nil, err
	}
	if !CanonicalChangesetPath(in.Path) {
		return nil, &ChangesetError{Message: in.Path + " isn't a pipeline, node or MCP server file's path"}
	}
	files, tooLarge, err := effectiveFiles(ctx, in.CIRepo, in.Commit, in.Drafts)
	if err != nil {
		return nil, err
	}
	op := &fileOp{files: files, tooLarge: tooLarge, kind: fileKind(in.Path)}
	if op.kind == kindWorkflow {
		return nil, &ChangesetError{Message: "workflow files are renamed and deleted in the code view"}
	}
	if op.kind == kindPipeline {
		if op.own = files[in.Path]; op.own == nil {
			return nil, &ChangesetError{Message: in.Path + " isn't a pipeline file on this branch"}
		}
		return op, nil
	}
	if d, ok := in.Drafts[in.Path]; ok && d.Op != "delete" {
		op.own = []byte(d.Content)
	} else if !ok && !goneFiles(in.Drafts)[in.Path] {
		if op.own, err = ReadPipelineSource(ctx, in.CIRepo, in.Commit, in.Path); err != nil && !errors.Is(err, util.ErrNotExist) {
			return nil, err
		}
	}
	if op.own == nil {
		return nil, &ChangesetError{Message: in.Path + " isn't a " + map[string]string{kindNode: "node", kindMCP: "MCP server"}[op.kind] + " file on this branch"}
	}
	return op, nil
}

// users are the nodes calling a pipeline file, or using a node file or an MCP server file, at target.
func (op *fileOp) users(target string) ([]FileCaller, error) {
	never := func(string) bool { return false }
	switch op.kind {
	case kindNode:
		return nodeFileUsers(op.files, op.tooLarge, target, never)
	case kindMCP:
		users, refs, err := mcpServerUsers(op.files, op.tooLarge, target, never)
		op.mcpRefs = refs
		return users, err
	}
	return callersOf(op.files, target, never)
}

// RenamePipelineFile renames a pipeline or node file in the changeset and rewrites every caller's or user's uses: to the
// new path. Nothing is written.
func RenamePipelineFile(ctx context.Context, in FileOpInput) (*FileOpResult, error) {
	op, err := prepareFileOp(ctx, in)
	if err != nil {
		return nil, err
	}
	switch {
	case op.kind == kindNode && (in.To == in.Path || !CanonicalChangesetPath(in.To) || !pipeline.IsNodeFilePath(in.To)):
		return nil, &ChangesetError{Message: "a node file stays directly in nodes/, named like a job, ending in .yaml or .yml"}
	case op.kind == kindMCP && (in.To == in.Path || !CanonicalChangesetPath(in.To) || !pipeline.IsMCPServerPath(in.To)):
		return nil, &ChangesetError{Message: "a server's new name has lowercase letters, digits and -, like slack, and its file stays in mcp/"}
	case op.kind == kindPipeline && (in.To == in.Path || !CanonicalPipelinePath(in.To)):
		return nil, &ChangesetError{Message: "the new name must end in .yaml or .yml, outside nodes/, runners/, mcp/ and the workflow folders, with no empty, . or .. folder"}
	}
	if own := in.Drafts[in.Path]; own.Op != "rename" || own.From != in.To { // back to where it started is free
		if err := pathFree(ctx, in.CIRepo, in.Commit, in.To, in.Drafts); err != nil {
			return nil, err
		}
	}
	callers, err := op.users(in.Path)
	if err != nil {
		return nil, err
	}
	res := &FileOpResult{Entries: map[string]*FileDraft{in.Path: nil}, Callers: callers}
	d, had, err := startedDraft(ctx, in, in.Path, op.own)
	if err != nil {
		return nil, err
	}
	switch {
	case had && d.Op == "create":
		res.Entries[in.To] = &FileDraft{Op: "create", Content: d.Content}
	case had && d.Op == "rename" && d.From == in.To: // back to where it started
		res.Entries[in.To] = &FileDraft{Op: "update", Content: d.Content, Original: d.Original, Blob: d.Blob}
	case had && d.Op == "rename":
		res.Entries[in.To] = &FileDraft{Op: "rename", From: d.From, Content: d.Content, Original: d.Original, Blob: d.Blob}
	default:
		res.Entries[in.To] = &FileDraft{Op: "rename", From: in.Path, Content: d.Content, Original: d.Original, Blob: d.Blob}
	}
	if op.kind == kindMCP {
		callers = slices.CompactFunc(callers, func(a, b FileCaller) bool { return a.File == b.File }) // a file's uses are rewritten together
	}
	for _, c := range callers {
		e := res.Entries[c.File]
		if e == nil {
			started, _, err := startedDraft(ctx, in, c.File, op.files[c.File])
			if err != nil {
				return nil, err
			}
			e = &started
			res.Entries[c.File] = e
		}
		var content []byte
		switch op.kind {
		case kindNode:
			content, err = pipeline.SetNodeFileUses([]byte(e.Content), c.Node, in.To)
		case kindMCP:
			content, err = renameMCPServerRefs([]byte(e.Content), slices.DeleteFunc(slices.Clone(op.mcpRefs), func(r mcpRef) bool { return r.File != c.File }), fileStem(in.Path), fileStem(in.To))
		default:
			content, err = pipeline.SetField([]byte(e.Content), c.Node, "uses", "./"+in.To)
		}
		if refused, ok := errors.AsType[*ChangesetError](err); ok {
			return nil, refused
		} else if err != nil {
			return nil, &ChangesetError{Message: fmt.Sprintf("%s uses it from node %s, whose uses: can't be changed: %v", c.File, c.Node, err)}
		}
		e.Content = string(content)
	}
	switch op.kind {
	case kindNode:
		res.Entries[in.To].Node = NodeFileMetaOf(in.To, []byte(res.Entries[in.To].Content))
	case kindMCP:
		res.Entries[in.To].Server = MCPServerMetaOf(in.To, []byte(res.Entries[in.To].Content))
	}
	if n := len(changesetAfter(in.Drafts, res.Entries)); n > MaxChangesetFiles {
		return nil, &ChangesetError{Message: fmt.Sprintf("at most %d files can change in one proposal: propose some changes first", MaxChangesetFiles)}
	}
	return res, nil
}

// DeletePipelineFile deletes a pipeline or node file in the changeset, refused while another file calls or uses it.
// Nothing is written.
func DeletePipelineFile(ctx context.Context, in FileOpInput) (*FileOpResult, error) {
	op, err := prepareFileOp(ctx, in)
	if err != nil {
		return nil, err
	}
	callers, err := op.users(in.Path)
	if err != nil {
		return nil, err
	}
	if own := in.Drafts[in.Path]; own.Op == "rename" { // what the branch deletes is its old path, which files may still call
		old, err := op.users(own.From)
		if err != nil {
			return nil, err
		}
		callers = append(callers, old...)
	}
	if len(callers) > 0 {
		verb := "calls"
		if op.kind != kindPipeline {
			verb = "uses"
		}
		parts := make([]string, 0, len(callers))
		for _, c := range callers {
			if c.Node == "" { // a node file's own fields
				parts = append(parts, fmt.Sprintf("%s %s it", c.File, verb))
			} else {
				parts = append(parts, fmt.Sprintf("%s %s it (node %s)", c.File, verb, c.Node))
			}
		}
		return nil, &ChangesetError{Message: strings.Join(parts, "; ") + ": remove that node first"}
	}
	res := &FileOpResult{Entries: map[string]*FileDraft{in.Path: nil}}
	d, _, err := startedDraft(ctx, in, in.Path, op.own)
	if err != nil {
		return nil, err
	}
	switch d.Op {
	case "create":
	case "rename": // the file's page shows it as the branch has it, so the entry keeps that content
		res.Entries[d.From] = &FileDraft{Op: "delete", Content: d.Original, Original: d.Original, Blob: d.Blob}
	default:
		res.Entries[in.Path] = &FileDraft{Op: "delete", Content: d.Original, Original: d.Original, Blob: d.Blob}
	}
	return res, nil
}

func changesetAfter(drafts map[string]FileDraft, entries map[string]*FileDraft) map[string]FileDraft {
	out := maps.Clone(drafts)
	for p, e := range entries {
		if e == nil {
			delete(out, p)
		} else {
			out[p] = *e
		}
	}
	return out
}

// mentionsPath says whether text names p as a local uses: does, ./p or $/p followed by the end of the value.
func mentionsPath(text []byte, p string) bool {
	return regexp.MustCompile(`(?:\./|\$/)` + regexp.QuoteMeta(p) + `(?:["'\s]|$)`).Match(text)
}

// WithoutRemoved drops the ./<path> entries of callable that the changeset removes.
func WithoutRemoved(callable []string, drafts map[string]FileDraft) []string {
	gone := goneFiles(drafts)
	return slices.DeleteFunc(callable, func(c string) bool { return gone[strings.TrimPrefix(c, "./")] })
}
