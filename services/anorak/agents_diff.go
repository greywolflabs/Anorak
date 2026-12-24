// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"

	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/sync/singleflight"
)

// The task's changes beside its chat: what its branch changed since
// it left its base, as its pull request shows it, at the head the side column read.

const (
	maxDiffFiles  = 200
	maxPatchLines = 400
	maxPatchBytes = 64 * 1024
)

// taskDiffRange is where the task's branch left its base and its head, which must be sha.
func taskDiffRange(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha string) (string, taskRange, error) {
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		return savedDiffRange(ctx, task, sha)
	}
	if task.Branch == "" {
		return "", taskRange{}, agentErr(http.StatusConflict, "no_branch", "the task has no branch yet")
	}
	var pr *issues_model.PullRequest
	hasPull := false
	if perm.CanRead(unit_model.TypePullRequests) {
		var err error
		if pr, hasPull, err = taskPull(ctx, repo, task); err != nil {
			log.Error("AgentTaskDiff: pull request of task %d in repo %d: %v", task.Index, repo.ID, err)
		}
	}
	r, err := resolveTaskRange(ctx, repo, task, pr, hasPull)
	if err != nil {
		return "", r, err
	}
	if r.head == "" || r.base == "" {
		return "", r, agentErr(http.StatusConflict, "unknown", "git has no head or base for the task")
	}
	if sha != r.head {
		e := agentErr(http.StatusConflict, "stale", "the task's head moved")
		e.Current = map[string]any{"head_sha": r.head}
		return "", r, e
	}
	if r.fromPull || r.base == task.BranchSHA { // already where the branch left its base
		return r.base, r, nil
	}
	if (r.state == "deleted" || r.state == "missing") && isAncestor(ctx, repo, task.BranchSHA, r.head) { // its base may hold it now
		return task.BranchSHA, r, nil
	}
	stdout, _, err := gitcmd.NewCommand("merge-base").AddDynamicArguments(r.base, r.head).WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", r, agentErr(http.StatusConflict, "unknown", "the task's branch shares no history with its base")
	} else if err != nil {
		return "", r, err
	}
	return strings.TrimSpace(stdout), r, nil
}

// savedDiffRange is a same-files chat's changes: its latest save, or the older save sha names, from that save's parent.
func savedDiffRange(ctx context.Context, task *anorak_model.AgentTask, sha string) (string, taskRange, error) {
	if task.Saved == nil {
		return "", taskRange{}, agentErr(http.StatusConflict, "no_branch", "the chat hasn't saved anything to the project yet")
	}
	r := taskRange{base: task.Saved.Parent, head: task.Saved.Commit, state: "ok"}
	if sha != r.head && sha != "" { // an older save of the chat, which its line in the chat lists
		if op, err := anorak_model.TaskSaveOf(ctx, task.ID, sha); err != nil {
			return "", r, err
		} else if op != nil {
			return op.Parent, taskRange{base: op.Parent, head: op.Commit, state: "ok"}, nil
		}
	}
	if sha != r.head {
		e := agentErr(http.StatusConflict, "stale", "the chat saved again")
		e.Current = map[string]any{"head_sha": r.head}
		return "", r, e
	}
	return r.base, r, nil
}

// AgentTaskDiff is the files the task's branch changed since it left its base, at head sha, counted without
// whitespace-only changes when ignoreSpace.
func AgentTaskDiff(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha string, ignoreSpace bool) (*api.AgentTaskDiff, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	from, r, err := taskDiffRange(ctx, perm, repo, task, sha)
	if err != nil {
		return nil, err
	}
	list, err := diffFiles(ctx, repo, from, r.head, ignoreSpace)
	if err != nil {
		return nil, err
	}
	compare := repo.Link() + "/compare/" + from + "..." + r.head
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil {
		return nil, err
	} else if project { // a project's comparison is the chat's own page
		compare = ProjectCompareLink(repo, task.Index)
	}
	return &api.AgentTaskDiff{
		BaseSHA: from, HeadSHA: r.head, BaseUpstream: r.baseUpstream, CompareURL: compare,
		Files: append(make([]*api.AgentDiffFile, 0, len(list.files)), list.files...),
		More:  list.total - len(list.files), Additions: list.additions, Deletions: list.deletions,
	}, nil
}

// AgentTaskDiffFile is one changed file's patch at head sha, cut at maxPatchLines lines and maxPatchBytes bytes.
func AgentTaskDiffFile(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha, path string) (*api.AgentTaskDiffFile, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	from, r, err := taskDiffRange(ctx, perm, repo, task, sha)
	if err != nil {
		return nil, err
	}
	file, err := diffFile(ctx, repo, from, r.head, path)
	if err != nil {
		return nil, err
	}
	out := &api.AgentTaskDiffFile{Path: path, HeadSHA: r.head, Binary: file.Binary}
	if file.Binary {
		return out, nil
	}
	paths := []string{":(literal)" + path} // a name is never a pattern
	if file.OldPath != "" {
		paths = append(paths, ":(literal)"+file.OldPath)
	}
	patch := &capWriter{limit: maxPatchBytes}
	cmd := gitcmd.NewCommand("diff", "--no-color", "--no-ext-diff").AddOptionFormat("--find-renames=%s", setting.Git.DiffRenameSimilarityThreshold).
		AddDynamicArguments(from, r.head).AddDashesAndList(paths...)
	if err := cmd.WithRepo(repo).WithStdoutCopy(patch).Run(ctx); err != nil && !patch.cut { // a cut patch is all it shows anyway
		return nil, err
	}
	out.Patch, out.Truncated = cutPatch(patch.buf.Bytes(), patch.cut)
	return out, nil
}

// diffFile is one of the files changed between the commits.
func diffFile(ctx context.Context, repo *repo_model.Repository, from, head, path string) (*api.AgentDiffFile, error) {
	list, err := diffFiles(ctx, repo, from, head, false)
	if err != nil {
		return nil, err
	}
	for _, f := range list.files {
		if f.Path == path {
			return f, nil
		}
	}
	return nil, agentErr(http.StatusNotFound, "not_found", "the task's changes have no such file")
}

// diffList is what changed between two commits: the first maxDiffFiles files, and the count and lines of all of them.
type diffList struct {
	files                []*api.AgentDiffFile
	total                int
	additions, deletions int
}

// What git says changed between two commits never changes, so each process keeps it, computes it once for every
// reader asking at the same time, and lets a reader that leaves not cut it short for the others.
var (
	diffFilesCache = func() *lru.Cache[string, *diffList] {
		c, _ := lru.New[string, *diffList](256)
		return c
	}()
	diffFilesGroup singleflight.Group
)

// diffFiles are the files changed between the commits, in git's order, with their line counts, which leave out
// whitespace-only changes when ignoreSpace.
func diffFiles(ctx context.Context, repo *repo_model.Repository, from, head string, ignoreSpace bool) (*diffList, error) {
	key := fmt.Sprintf("%d:%s:%s:%t", repo.ID, from, head, ignoreSpace)
	if list, ok := diffFilesCache.Get(key); ok {
		return list, nil
	}
	v, err, _ := diffFilesGroup.Do(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitContextTimeout)
		defer cancel()
		cmd := gitcmd.NewCommand("diff", "-z", "--raw", "--numstat", "--no-color", "--no-ext-diff")
		if ignoreSpace {
			cmd.AddArguments("-w")
		}
		stdout, _, err := cmd.AddOptionFormat("--find-renames=%s", setting.Git.DiffRenameSimilarityThreshold).AddDynamicArguments(from, head).
			WithRepo(repo).RunStdString(ctx)
		if err != nil {
			return nil, err
		}
		files := parseRawNumstat(stdout)
		list := &diffList{files: slices.Clone(files[:min(len(files), maxDiffFiles)]), total: len(files)} // a copy, so the rest goes
		for _, f := range files {
			list.additions += f.Additions
			list.deletions += f.Deletions
		}
		diffFilesCache.Add(key, list)
		return list, nil
	})
	list, _ := v.(*diffList)
	return list, err
}

var diffStatuses = map[byte]string{'A': "added", 'D': "deleted", 'M': "modified", 'R': "renamed", 'C': "copied", 'T': "typechanged"}

// parseRawNumstat reads `git diff -z --raw --numstat`: every file's raw record, then every file's numstat record.
func parseRawNumstat(out string) []*api.AgentDiffFile {
	tokens := strings.Split(out, "\x00")
	var files []*api.AgentDiffFile
	byPath := map[string]*api.AgentDiffFile{}
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if raw, ok := strings.CutPrefix(t, ":"); ok { // :<old mode> <new mode> <old object> <new object> <status><score>
			fields := strings.Fields(raw)
			if len(fields) < 5 || fields[4] == "" || i+1 >= len(tokens) {
				continue
			}
			f := &api.AgentDiffFile{Status: diffStatuses[fields[4][0]], Submodule: fields[0] == "160000" || fields[1] == "160000", Link: fields[1] == "120000"}
			if f.Status == "" {
				f.Status = "unknown"
			}
			if (fields[4][0] == 'R' || fields[4][0] == 'C') && i+2 < len(tokens) {
				f.OldPath, f.Path = tokens[i+1], tokens[i+2]
				i += 2
			} else {
				f.Path = tokens[i+1]
				i++
			}
			files = append(files, f)
			byPath[f.Path] = f
			continue
		}
		counts := strings.SplitN(t, "\t", 3) // <added>\t<deleted>\t<path>, or \t then the old and new paths
		if len(counts) != 3 {
			continue
		}
		path := counts[2]
		if path == "" && i+2 < len(tokens) {
			path = tokens[i+2]
			i += 2
		}
		if f := byPath[path]; f != nil {
			f.Binary = counts[0] == "-"
			f.Additions, _ = strconv.Atoi(counts[0])
			f.Deletions, _ = strconv.Atoi(counts[1])
		}
	}
	return files
}

// capWriter keeps the first limit bytes and drains the rest, so git never blocks on a full pipe.
type capWriter struct {
	buf   bytes.Buffer
	limit int
	cut   bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.limit - w.buf.Len(); room < len(p) {
		w.cut = true
		w.buf.Write(p[:max(room, 0)])
	} else {
		w.buf.Write(p)
	}
	return len(p), nil
}

// cutPatch keeps whole lines of patch, at most maxPatchLines of them; cut says the bytes were cut already.
func cutPatch(patch []byte, cut bool) (string, bool) {
	if cut { // the last line is likely partial
		if i := bytes.LastIndexByte(patch, '\n'); i >= 0 {
			patch = patch[:i+1]
		}
	}
	lines := 0
	for i, c := range patch {
		if c == '\n' {
			if lines++; lines == maxPatchLines {
				return string(patch[:i+1]), cut || i+1 < len(patch)
			}
		}
	}
	return string(patch), cut
}
