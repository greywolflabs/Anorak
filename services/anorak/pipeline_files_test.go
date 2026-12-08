// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanonicalPipelinePath(t *testing.T) {
	for _, p := range []string{"a.yaml", "team-a/dev flow.yml", "x/y/z.yaml"} {
		assert.True(t, CanonicalPipelinePath(p), p)
	}
	for _, p := range []string{"", "a.txt", "/a.yaml", "./a.yaml", "a//b.yaml", "a/../b.yaml", "../a.yaml", `a\b.yaml`, "nodes/a.yaml", ".gitea/workflows/a.yaml", "a/.yaml/", strings.Repeat("a", 251) + ".yaml", "\xff.yaml"} {
		assert.False(t, CanonicalPipelinePath(p), p)
	}
}

func TestBlankPipelineFile(t *testing.T) {
	blank := BlankPipelineFile("team-a/deploy: staging.yaml")
	assert.True(t, strings.HasSuffix(string(blank), "\n\njobs:\n"))
	g, err := pipeline.ParseGraph("a.yaml", blank)
	require.NoError(t, err, "a blank file's jobs: has no nodes yet")
	assert.Empty(t, g.Nodes)
	assert.Equal(t, "deploy: staging", g.Name)
	assert.Equal(t, "name: deploy\n\njobs:\n", string(BlankPipelineFile("deploy.yml")))

	content, added, err := ApplyFileEdits("a.yaml", blank, []FileEditOp{{Op: "add_node", Kind: "job"}}, NewNodeDefaults{Label: "x"})
	require.NoError(t, err)
	content, _, err = ApplyFileEdits("a.yaml", content, []FileEditOp{{Op: "add_node", Kind: "job", After: []string{added}}}, NewNodeDefaults{Label: "x"})
	require.NoError(t, err)
	g, err = pipeline.ParseGraph("a.yaml", content)
	require.NoError(t, err)
	require.Len(t, g.Nodes, 2)
	assert.Equal(t, []string{"job"}, g.Nodes[1].Needs)
	errs, _ := g.Validate(pipeline.Options{Labels: pipeline.Labels{Known: true, Names: []string{"x"}}, CallsAbove: 1})
	assert.Empty(t, errs)
}

func TestCheckChangeset(t *testing.T) {
	assert.NoError(t, CheckChangeset(map[string]FileDraft{"a.yaml": {Op: "create"}, "b/c.yml": {Op: "update"}}))
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"a//b.yaml": {Op: "create"}}), "isn't a pipeline, node, MCP server or workflow file's path")
	assert.NoError(t, CheckChangeset(map[string]FileDraft{"nodes/lint.yaml": {Op: "create"}, "nodes/b.yml": {Op: "rename", From: "nodes/a.yml"}}))
	for _, p := range []string{"nodes/a/b.yaml", "nodes/1x.yaml", "nodes/../a.yaml", "nodes/a.txt"} {
		assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{p: {Op: "create"}}), "isn't a pipeline, node, MCP server or workflow file's path", p)
	}
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"nodes/a.yaml": {Op: "rename", From: "a.yaml"}}), "can't be renamed into each other")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"a.yaml": {Op: "rename", From: "nodes/a.yaml"}}), "can't be renamed into each other")
	assert.NoError(t, CheckChangeset(map[string]FileDraft{"mcp/slack.yaml": {Op: "create"}, "nodes/a.yaml": {Op: "update"}, "a.yaml": {Op: "update"}}), "all three kinds")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"mcp/Slack.yaml": {Op: "create"}}), "isn't a pipeline, node, MCP server or workflow file's path")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"mcp/b.yaml": {Op: "rename", From: "nodes/b.yaml"}}), "can't be renamed into each other")
	assert.NoError(t, CheckChangeset(map[string]FileDraft{".gitea/workflows/ci.yml": {Op: "update"}, ".gitea/workflows/sub/b.yaml": {Op: "create"}, "a.yaml": {Op: "update"}}))
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"ci.yml": {Op: "rename", From: ".gitea/workflows/ci.yml"}}), "can't be renamed into each other")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{".gitea/workflows/ci.txt": {Op: "create"}}), "isn't a pipeline")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"a.yaml": {Op: "move"}}), "unknown change")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"a.yaml": {Op: "create"}, "a.yaml/b.yaml": {Op: "create"}}), "is inside a.yaml")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"a.yaml": {Op: "update", Content: strings.Repeat("#", maxPipelineFileSize+1)}}), "over 1 MiB")
	many := map[string]FileDraft{}
	for i := range MaxChangesetFiles + 1 {
		many[strings.Repeat("a", i+1)+".yaml"] = FileDraft{Op: "create"}
	}
	assert.ErrorContains(t, CheckChangeset(many), "at most 20 files")
	big := map[string]FileDraft{}
	for i := range 5 {
		big[strings.Repeat("a", i+1)+".yaml"] = FileDraft{Op: "update", Content: strings.Repeat("#", maxPipelineFileSize)}
	}
	assert.ErrorContains(t, CheckChangeset(big), "over 4 MiB")
}

func TestOverlayEditorInput(t *testing.T) {
	read := func(p string) ([]byte, error) { return []byte("committed " + p), nil }
	drafts := map[string]FileDraft{
		"new.yaml": {Op: "create", Content: "on: workflow_call\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n"},
		"b.yaml":   {Op: "update", Content: "draft b"},
	}
	r, files := OverlayEditorInput(read, []string{"a.yaml", "b.yaml"}, drafts, "x.yaml")
	assert.Equal(t, []string{"a.yaml", "b.yaml", "new.yaml"}, files)
	got, _ := r("b.yaml")
	assert.Equal(t, "draft b", string(got))
	got, _ = r("a.yaml")
	assert.Equal(t, "committed a.yaml", string(got))
	assert.Equal(t, []string{"./new.yaml"}, CallableDrafts(drafts, "x.yaml"))
}

func TestWorkflowFileKind(t *testing.T) {
	assert.True(t, OnlyWorkflowFiles(map[string]FileDraft{".gitea/workflows/ci.yml": {}, ".github/workflows/a/b.yaml": {}}))
	assert.False(t, OnlyWorkflowFiles(map[string]FileDraft{".gitea/workflows/ci.yml": {}, "a.yaml": {}}), "a pipeline file")
	assert.False(t, OnlyWorkflowFiles(map[string]FileDraft{".gitea/workflows/ci.yml": {Op: "rename", From: "a.yaml"}}), "renamed from a pipeline file")
	for _, p := range []string{".gitea/workflows/../a.yml", ".gitea/workflows//a.yml", ".gitea/workflows/a.json", "nodes/a.yaml"} {
		assert.False(t, IsWorkflowFilePath(p), p)
	}
	drafts := map[string]FileDraft{
		".gitea/workflows/lib.yml": {Op: "create", Content: "on: workflow_call\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n"},
		"lib.yaml":                 {Op: "create", Content: "on: workflow_call\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n"},
	}
	assert.Equal(t, []string{"./.gitea/workflows/lib.yml"}, CallableDrafts(drafts, ".gitea/workflows/ci.yml"), "workflow files call workflow files")
	assert.Equal(t, []string{"./lib.yaml"}, CallableDrafts(drafts, "x.yaml"))
	assert.Equal(t, "workflow/", branchPrefix([]ProposalFile{{Path: ".gitea/workflows/ci.yml"}}))
	assert.Equal(t, "pipeline/", branchPrefix([]ProposalFile{{Path: ".gitea/workflows/ci.yml"}, {Path: "a.yaml"}}))
}

func TestChangesetSuggestion(t *testing.T) {
	title, branch := changesetSuggestion([]ProposalFile{{Path: "team-a/deploy.yaml", Op: "create"}}, nil)
	assert.Equal(t, "ci(deploy): add deploy.yaml", title)
	assert.Equal(t, "add-deploy", branch)
	old := map[string][]byte{"a.yaml": []byte(proposeBase)}
	title, branch = changesetSuggestion([]ProposalFile{{Path: "a.yaml", Op: "update", Content: []byte(strings.Replace(proposeBase, "effort: high", "effort: xhigh", 1))}}, old)
	assert.Equal(t, proposalTitle("a.yaml", changedNodes("a.yaml", []byte(proposeBase), []byte(strings.Replace(proposeBase, "effort: high", "effort: xhigh", 1)))), title, "one change keeps its own rules")
	assert.NotEmpty(t, branch)
	two := []ProposalFile{{Path: "x/a.yaml", Op: "create"}, {Path: "b.yaml", Op: "update"}}
	title, branch = changesetSuggestion(two, nil)
	assert.Equal(t, "ci(pipelines): update a.yaml and b.yaml", title)
	assert.Equal(t, "update-2-files", branch)
	title, _ = changesetSuggestion(append(two, ProposalFile{Path: "c.yaml"}, ProposalFile{Path: "d.yaml"}), nil)
	assert.Equal(t, "ci(pipelines): update 4 files", title)
	assert.Equal(t, "Proposed from the Pipelines tab: adds `x/a.yaml`; changes `b.yaml`.", proposalBody(two, map[string][]byte{"b.yaml": nil}))
}

func TestCallersOf(t *testing.T) {
	files := map[string][]byte{
		"deploy.yaml": []byte("on: workflow_call\njobs:\n  d:\n    runs-on: x\n    steps:\n      - run: d\n"),
		"build.yaml":  []byte("jobs:\n  ship:\n    uses: ./deploy.yaml\n  again:\n    uses: ./deploy.yaml\n"),
		"other.yaml":  []byte("jobs:\n  o:\n    uses: ./elsewhere.yaml\n"),
	}
	none := func(string) bool { return false }
	callers, err := callersOf(files, "deploy.yaml", none)
	require.NoError(t, err)
	assert.Equal(t, []FileCaller{{File: "build.yaml", Node: "ship"}, {File: "build.yaml", Node: "again"}}, callers)
	callers, err = callersOf(files, "deploy.yaml", func(p string) bool { return p == "build.yaml" })
	require.NoError(t, err)
	assert.Empty(t, callers)
	files["broken.yaml"] = []byte("jobs: [\n  uses: ./deploy.yaml")
	_, err = callersOf(files, "deploy.yaml", none)
	assert.ErrorContains(t, err, "broken.yaml can't be read as a pipeline file and may call deploy.yaml")
	_, err = callersOf(files, "other.yaml", none)
	assert.NoError(t, err, "a broken file that doesn't name it is fine")
}

func TestNodeFileUsers(t *testing.T) {
	use := func(node, file string) string {
		return "  " + node + ":\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/" + file + "\n"
	}
	files := map[string][]byte{
		"a.yaml": []byte("jobs:\n" + use("sec", "security-review.yaml") + use("notes", "release-notes.yaml")),
		"b.yaml": []byte("jobs:\n" + use("again", "security-review.yaml")),
	}
	none := func(string) bool { return false }
	users, err := nodeFileUsers(files, nil, "nodes/security-review.yaml", none)
	require.NoError(t, err)
	assert.Equal(t, []FileCaller{{File: "a.yaml", Node: "sec"}, {File: "b.yaml", Node: "again"}}, users)

	content, err := pipeline.SetNodeFileUses(files["a.yaml"], "sec", "nodes/sec.yaml")
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(string(files["a.yaml"]), "security-review.yaml", "sec.yaml", 1), string(content))
	_, err = pipeline.SetNodeFileUses(files["a.yaml"], "sec", "sec.yaml")
	assert.Error(t, err, "only a node file")

	_, err = nodeFileUsers(files, []string{"huge.yaml"}, "nodes/release-notes.yaml", none)
	assert.ErrorContains(t, err, "huge.yaml is too large to check whether it uses nodes/release-notes.yaml")
	files["lint.yaml"] = []byte("rules:\n  line-length: 120\n")
	files["spelled.yaml"] = []byte("jobs:\n  odd:\n    runs-on: anorak\n    steps:\n      - uses: $/nodes/../nodes/release-notes.yaml\n")
	users, err = nodeFileUsers(files, nil, "nodes/release-notes.yaml", none)
	require.NoError(t, err, "a config file without jobs: is no workflow")
	assert.Equal(t, []FileCaller{{File: "a.yaml", Node: "notes"}, {File: "spelled.yaml", Node: "odd"}}, users, "another spelling of the path")
	content, err = pipeline.SetNodeFileUses(files["spelled.yaml"], "odd", "nodes/notes.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(content), "- uses: $/nodes/notes.yaml\n", "the path written clean, the root as the step names it")

	files["broken.yaml"] = []byte("jobs: [\n  x: y")
	_, err = nodeFileUsers(files, nil, "nodes/release-notes.yaml", none)
	assert.ErrorContains(t, err, "broken.yaml can't be read whole as a pipeline file, so it may use nodes/release-notes.yaml", "even without naming it")
	delete(files, "broken.yaml")
	files["partial.yaml"] = []byte("jobs:\n" + use("sec", "security-review.yaml") + "  bad: 3\n")
	_, err = nodeFileUsers(files, nil, "nodes/security-review.yaml", none)
	assert.ErrorContains(t, err, "partial.yaml can't be read whole", "a partial graph may hide another use")
	delete(files, "partial.yaml")
	files["steps.yaml"] = []byte("jobs:\n  job:\n    runs-on: x\n    steps:\n      - run: a\n      - uses: ./nodes/security-review.yaml\n")
	_, err = nodeFileUsers(files, nil, "nodes/security-review.yaml", none)
	assert.ErrorContains(t, err, "steps.yaml names nodes/security-review.yaml in node job")
	users, err = nodeFileUsers(files, nil, "nodes/security-review.yaml", func(p string) bool { return p == "steps.yaml" })
	require.NoError(t, err)
	assert.Len(t, users, 2)

	for op, want := range map[string][2]string{
		"update": {"ci(nodes): update security-review", "security-review"},
		"create": {"ci(nodes): add security-review", "add-security-review"},
		"delete": {"ci(nodes): delete security-review", "delete-security-review"},
	} {
		title, branch := changesetSuggestion([]ProposalFile{{Path: "nodes/security-review.yaml", Op: op}}, nil)
		assert.Equal(t, want, [2]string{title, branch}, op)
	}
	title, _ := changesetSuggestion([]ProposalFile{{Path: "nodes/sec.yaml", From: "nodes/security-review.yaml", Op: "rename"}}, nil)
	assert.Equal(t, "ci(nodes): rename security-review to sec", title)
}

func TestAddCustomNode(t *testing.T) {
	nodeFile := "runs:\n  using: anorak/prompt@v1\n  with:\n    engine: claude\n    prompt: hi\n"
	read := func(p string) ([]byte, error) {
		switch p {
		case "nodes/notes.yaml":
			return []byte(nodeFile), nil
		case "nodes/approve.yaml":
			return []byte("runs:\n  using: anorak/approval@v1\n"), nil
		}
		return nil, util.ErrNotExist
	}
	content := []byte("jobs:\n  notes:\n    runs-on: x\n    steps:\n      - run: a\n")
	d := NewNodeDefaults{Read: read}
	out, added, err := ApplyFileEdits("a.yaml", content, []FileEditOp{{Op: "add_node", Kind: "custom", Uses: "./nodes/notes.yaml", After: []string{"notes"}}}, d)
	require.NoError(t, err)
	assert.Equal(t, "notes-2", added, "the node file's name, made free")
	assert.Contains(t, string(out), "      - uses: ./nodes/notes.yaml\n")
	assert.NotContains(t, string(out), "with:")
	for uses, msg := range map[string]string{
		"./nodes/missing.yaml": "nodes/missing.yaml isn't in this branch",
		"./nodes/approve.yaml": "nodes/approve.yaml has problems",
		"./a.yaml":             "pick a node file of nodes/",
		"./nodes/x/notes.yaml": "pick a node file of nodes/",
	} {
		_, _, err := ApplyFileEdits("a.yaml", content, []FileEditOp{{Op: "add_node", Kind: "custom", Uses: uses}}, d)
		assert.ErrorContains(t, err, msg, uses)
	}
}

func TestChangesetRemovals(t *testing.T) {
	drafts := map[string]FileDraft{"new/b.yaml": {Op: "rename", From: "b.yaml", Content: "b"}, "c.yaml": {Op: "delete"}}
	require.NoError(t, CheckChangeset(drafts))
	read := overlayReader(func(p string) ([]byte, error) { return []byte("committed"), nil }, drafts)
	for _, p := range []string{"b.yaml", "c.yaml"} {
		_, err := read(p)
		assert.ErrorIs(t, err, util.ErrNotExist, p)
	}
	got, _ := read("new/b.yaml")
	assert.Equal(t, "b", string(got))
	_, files := OverlayEditorInput(read, []string{"a.yaml", "b.yaml", "c.yaml"}, drafts, "x.yaml")
	assert.Equal(t, []string{"a.yaml", "new/b.yaml"}, files)
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"x.yaml": {Op: "rename", From: "c.yaml"}, "c.yaml": {Op: "delete"}}), "isn't free")
	assert.ErrorContains(t, CheckChangeset(map[string]FileDraft{"x.yaml": {Op: "rename", From: "a.yaml"}, "y.yaml": {Op: "rename", From: "a.yaml"}}), "isn't free")

	title, branch := changesetSuggestion([]ProposalFile{{Path: "ci/deploy.yaml", From: "deploy.yaml", Op: "rename"}}, nil)
	assert.Equal(t, "ci(deploy): rename deploy.yaml to deploy.yaml", title)
	assert.Equal(t, "rename-deploy", branch)
	title, branch = changesetSuggestion([]ProposalFile{{Path: "old.yaml", Op: "delete"}}, nil)
	assert.Equal(t, "ci(old): remove old.yaml", title)
	assert.Equal(t, "remove-old", branch)
	assert.Equal(t, "Proposed from the Pipelines tab: renames `a.yaml` to `b.yaml`; removes `c.yaml`.",
		proposalBody([]ProposalFile{{Path: "b.yaml", From: "a.yaml", Op: "rename"}, {Path: "c.yaml", Op: "delete"}}, nil))
}

func TestNodeFileMetaOf(t *testing.T) {
	flow := "{name: Notes, runs: {using: anorak/prompt@v1, with: {engine: claude, prompt: hi}}}\n"
	assert.Equal(t, &NodeFileMeta{Kind: pipeline.KindPrompt, Title: "Notes", Valid: true}, NodeFileMetaOf("nodes/notes.yaml", []byte(flow)))
	comment := "runs:\n  using: anorak/agent@v1 # the agent\n  with:\n    engine: claude\n    prompt: hi\n"
	assert.Equal(t, &NodeFileMeta{Kind: pipeline.KindAgent, Title: "review", Valid: true}, NodeFileMetaOf("nodes/review.yaml", []byte(comment)))
	assert.Equal(t, &NodeFileMeta{Kind: pipeline.KindAgent, Title: "review"}, NodeFileMetaOf("nodes/review.yaml", []byte("runs:\n  using: anorak/agent@v1\n")), "no engine or prompt")
	assert.Equal(t, &NodeFileMeta{Title: "review"}, NodeFileMetaOf("nodes/review.yaml", []byte("runs: [")), "not YAML")
}
