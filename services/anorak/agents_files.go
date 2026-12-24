// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"path"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/base"
	"gitea.dev/modules/fileicon"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	files_service "gitea.dev/services/repository/files"
)

// The task's Files tab: every folder and file of one commit
// of the task's branch, read from git's tree at that commit.

var (
	filesFolderPage = 1000      // entries of one folder an answer gives
	filesBudget     = 20 * 1000 // entries of one answer, opened folders included
	filesListPage   = 50 * 1000 // paths of the file list an answer gives
)

const filesMaxOpen = 200 // as many folders as Changes lists files

// filesOf is the commit the Files tab shows of a task with a branch, where its work stands; nil when git has none.
func filesOf(task *anorak_model.AgentTask, r taskRange) *api.AgentGitFiles {
	if r.head == "" {
		return nil
	}
	out := &api.AgentGitFiles{Of: "branch", Name: task.Branch, SHA: r.head}
	if !r.pushed.IsZero() {
		out.PushedAt = &r.pushed
	}
	return out
}

// taskEditBase is the web editor on the task's branch, which the page ends with a file's path: only for a doer who
// may commit to the branch directly, and only while the task works on it, not once its pull request is merged or
// closed or the branch is gone. pr is the task's pull request as the doer's /git read it (hasPull), whatever the doer
// may see of pull requests.
func taskEditBase(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, r taskRange, pr *issues_model.PullRequest, hasPull bool) string {
	if doer == nil || task.Branch == "" || r.state != "ok" || !repo.CanContentChange() || !issues_model.CanMaintainerWriteToBranch(ctx, perm, task.Branch, doer) {
		return ""
	}
	if !perm.CanRead(unit_model.TypePullRequests) { // the doer's range left the pull request out: it still decides
		var err error
		if pr, hasPull, err = taskPull(ctx, repo, task); err != nil {
			log.Error("taskEditBase: pull request of task %d in repo %d: %v", task.Index, repo.ID, err)
			return ""
		}
		if hasPull && pr.Issue.IsClosed {
			if r, err = resolveTaskRange(ctx, repo, task, pr, true); err != nil || r.state != "ok" {
				return ""
			}
		}
	}
	if hasPull && pr.Issue.IsClosed && !pr.HasMerged { // a merged one with work since stays the task's branch
		return ""
	}
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repo.ID, task.Branch)
	if err != nil {
		log.Error("taskEditBase: protection of %q in repo %d: %v", task.Branch, repo.ID, err)
		return ""
	}
	if rule != nil {
		rule.Repo = repo
		if !rule.CanUserPush(ctx, doer, perm) { // the editor would only offer a new branch
			return ""
		}
	}
	return repo.Link() + "/_edit/" + util.PathEscapeSegments(task.Branch) + "/"
}

var errNoFiles = agentErr(http.StatusConflict, "unknown", "git has no commit to show for the task")

// startFiles is the commit the Files tab shows of a task without a branch: where its first build turn starts as the
// refs stand; errNoFiles when the base branch is gone.
func startFiles(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (*api.AgentGitFiles, error) {
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	sha, upstream, ok := taskStartCommit(ctx, repo, gitRepo, task.BaseBranch)
	if !ok {
		return nil, errNoFiles
	}
	out := &api.AgentGitFiles{Of: "base", Name: task.BaseBranch, SHA: sha, Upstream: upstream}
	if !upstream {
		branches, err := git_model.GetBranches(ctx, repo.ID, []string{task.BaseBranch}, false)
		if err != nil {
			return nil, err
		}
		if len(branches) > 0 {
			pushed := branches[0].UpdatedUnix.AsTime()
			out.PushedAt = &pushed
		}
	}
	return out, nil
}

// taskFilesCommit is the commit the Files tab shows the reader, as its /git answers it, or errNoFiles.
func taskFilesCommit(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (*api.AgentGitFiles, error) {
	if task.Branch == "" {
		return startFiles(ctx, repo, task)
	}
	var pr *issues_model.PullRequest
	hasPull := false
	if perm.CanRead(unit_model.TypePullRequests) {
		var err error
		if pr, hasPull, err = taskPull(ctx, repo, task); err != nil {
			log.Error("AgentTaskFiles: pull request of task %d in repo %d: %v", task.Index, repo.ID, err)
		}
	}
	r, err := resolveTaskRange(ctx, repo, task, pr, hasPull)
	if err != nil {
		return nil, err
	}
	if files := filesOf(task, r); files != nil {
		return files, nil
	}
	return nil, errNoFiles
}

// taskFilesAt opens the commit the Files tab shows, which must be sha.
func taskFilesAt(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha string) (*git.Repository, *git.Commit, error) {
	files, err := taskFilesCommit(ctx, perm, repo, task)
	if err != nil {
		return nil, nil, err
	}
	if sha != files.SHA {
		e := agentErr(http.StatusConflict, "stale", "the commit the task's files show moved")
		e.Current = map[string]any{"sha": files.SHA}
		return nil, nil, e
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		gitRepo.Close()
		return nil, nil, err
	}
	return gitRepo, commit, nil
}

// cleanTreePath reports whether p names a path in a tree as git spells it: relative, no empty, . or .. parts.
func cleanTreePath(p string) bool {
	return p == "" || path.Clean(p) == p && !strings.HasPrefix(p, "/") && p != "." && p != ".." && !strings.HasPrefix(p, "../")
}

// AgentFilesNode is a folder's entry as the code view's file tree shows it.
type AgentFilesNode struct {
	EntryName     string        `json:"entryName"`
	EntryMode     string        `json:"entryMode"` // tree, blob, exec, symlink or commit (a submodule)
	EntryIcon     template.HTML `json:"entryIcon"`
	EntryIconOpen template.HTML `json:"entryIconOpen,omitempty"`
	FullPath      string        `json:"fullPath"`
	SubmoduleURL  string        `json:"submoduleUrl,omitempty"`
	// Changed is when the last commit that changed it was made, unix seconds; a project's folders only, left out when
	// git took too long
	Changed int64 `json:"changed,omitzero"`
	// Children are an opened folder's first entries, and More how many come after them
	Children []*AgentFilesNode `json:"children,omitempty"`
	More     int               `json:"more,omitempty"`
}

// AgentTaskFolder is a folder of the commit the task's Files tab shows.
type AgentTaskFolder struct {
	SHA   string            `json:"sha"`
	Path  string            `json:"path"`
	Nodes []*AgentFilesNode `json:"fileTreeNodes"`
	// More is how many of the folder's entries come after these
	More int `json:"more"`
	// Incomplete says an opened folder was left without children, past what one answer gives
	Incomplete bool                     `json:"incomplete,omitempty"`
	Icons      map[string]template.HTML `json:"renderedIconPool"`
}

type filesWalk struct {
	repoLink   string
	icons      *fileicon.RenderedIconPool
	gitRepo    *git.Repository
	commit     *git.Commit
	left       int
	incomplete bool
}

// folder lists a page of the tree's entries from skip, in the code view's order, and the entries on the way to the
// open paths (relative to it) wherever they are, with those folders opened as far as the walk's budget goes. A
// folder past the budget (not the asked one) is left unopened: false.
func (w *filesWalk) folder(ctx context.Context, tree *git.Tree, dir string, skip int, open []string, asked bool) ([]*AgentFilesNode, int, bool, error) {
	listed, err := tree.ListEntries(ctx, w.gitRepo)
	if err != nil {
		return nil, 0, false, err
	}
	entries := slices.Clone(listed) // the tree keeps its own
	entries.CustomSort(base.NaturalSortCompare)
	next := map[string][]string{}
	for _, p := range open {
		name, rest, _ := strings.Cut(p, "/")
		next[name] = append(next[name], rest)
	}
	start := min(skip, len(entries))
	end := min(start+filesFolderPage, len(entries))
	picked := make([]*git.TreeEntry, 0, end-start)
	for i, e := range entries {
		if _, onWay := next[e.Name()]; i >= start && i < end || onWay && e.IsDir() {
			picked = append(picked, e)
		}
	}
	if !asked && len(picked) > w.left {
		w.incomplete = true
		return nil, 0, false, nil
	}
	w.left -= len(picked)
	nodes := make([]*AgentFilesNode, 0, len(picked))
	for _, e := range picked {
		n := files_service.NewTreeViewNode(ctx, w.repoLink, w.icons, w.gitRepo, w.commit, dir, e)
		node := &AgentFilesNode{EntryName: n.EntryName, EntryMode: n.EntryMode, EntryIcon: n.EntryIcon, EntryIconOpen: n.EntryIconOpen, FullPath: n.FullPath, SubmoduleURL: n.SubmoduleURL}
		nodes = append(nodes, node)
		rests, onWay := next[e.Name()]
		if !onWay || !e.IsDir() {
			continue
		}
		sub := e.Tree(ctx, w.gitRepo)
		if sub == nil {
			return nil, 0, false, errors.New("read the tree of " + node.FullPath)
		}
		var deeper []string
		for _, rest := range rests {
			if rest != "" {
				deeper = append(deeper, rest)
			}
		}
		children, more, opened, err := w.folder(ctx, sub, node.FullPath, 0, deeper, false)
		if err != nil {
			return nil, 0, false, err
		}
		if opened {
			node.Children, node.More = children, more
		}
	}
	return nodes, len(entries) - end, true, nil
}

// folderAt is the folder dir of the commit, walked one folder at a time in git's tree (a file, link or submodule on the
// way is no folder); false when dir isn't a clean path to one.
func folderAt(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, dir string) (*git.Tree, bool, error) {
	tree := commit.Tree()
	if !cleanTreePath(dir) {
		return nil, false, nil
	} else if dir == "" {
		return tree, true, nil
	}
	for name := range strings.SplitSeq(dir, "/") {
		entries, err := tree.ListEntries(ctx, gitRepo)
		if err != nil {
			return nil, false, err
		}
		i := slices.IndexFunc(entries, func(e *git.TreeEntry) bool { return e.Name() == name })
		if i < 0 || !entries[i].IsDir() {
			return nil, false, nil
		}
		if tree = entries[i].Tree(ctx, gitRepo); tree == nil {
			return nil, false, errors.New("read the tree of " + dir)
		}
	}
	return tree, true, nil
}

// AgentTaskFiles is a folder of the commit the task's Files tab shows, which must be sha: a page of its entries from
// skip, with the folders on the way to each of open (paths from the top, at most 200) opened.
func AgentTaskFiles(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha, dir string, skip int, open []string) (*AgentTaskFolder, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	gitRepo, commit, err := taskFilesAt(ctx, perm, repo, task, sha)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	return filesFolder(ctx, repo, gitRepo, commit, dir, skip, open)
}

// filesFolder is the folder dir of the commit: a page of its entries from skip, with the folders on the way to each
// of open opened.
func filesFolder(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, commit *git.Commit, dir string, skip int, open []string) (*AgentTaskFolder, error) {
	tree, ok, err := folderAt(ctx, gitRepo, commit, dir)
	if err != nil {
		return nil, err
	} else if !ok {
		return nil, agentErr(http.StatusNotFound, "not_found", "no such folder")
	}
	var rel []string
	for _, p := range open[:min(len(open), filesMaxOpen)] {
		if p == "" || dir != "" && !strings.HasPrefix(p, dir+"/") {
			continue
		}
		if _, ok, err := folderAt(ctx, gitRepo, commit, p); err != nil {
			return nil, err
		} else if ok {
			rel = append(rel, strings.TrimPrefix(p, dir+"/"))
		}
	}
	w := &filesWalk{repoLink: repo.Link(), icons: fileicon.NewRenderedIconPool(), gitRepo: gitRepo, commit: commit, left: filesBudget}
	nodes, more, _, err := w.folder(ctx, tree, dir, max(skip, 0), rel, true)
	if err != nil {
		return nil, err
	}
	return &AgentTaskFolder{SHA: commit.ID.String(), Path: dir, Nodes: nodes, More: more, Incomplete: w.incomplete, Icons: w.icons.IconSVGs}, nil
}

// AgentTaskFileList is the file paths of the commit the task's Files tab shows.
type AgentTaskFileList struct {
	SHA   string   `json:"sha"`
	Files []string `json:"files"`
	// Links are those of Files that are links, in their order
	Links []string `json:"links,omitempty"`
	// More is how many paths come after these
	More int `json:"more"`
}

// AgentTaskFileNames is every file's path at the commit the task's Files tab shows, which must be sha, vendored ones
// too, folders and submodules left out, in natural order: a page of 50,000 from skip.
func AgentTaskFileNames(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha string, skip int) (*AgentTaskFileList, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	gitRepo, commit, err := taskFilesAt(ctx, perm, repo, task, sha)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	return fileNamesOf(ctx, gitRepo, commit, skip)
}

// fileNamesOf is AgentTaskFileNames of a commit.
func fileNamesOf(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, skip int) (*AgentTaskFileList, error) {
	entries, err := commit.Tree().ListEntriesRecursiveFast(ctx, gitRepo)
	if err != nil {
		return nil, err
	}
	entries.CustomSort(base.NaturalSortCompare)
	var files []*git.TreeEntry
	for _, e := range entries {
		if !e.IsDir() && !e.IsSubModule() {
			files = append(files, e)
		}
	}
	start := min(max(skip, 0), len(files))
	end := min(start+filesListPage, len(files))
	list := &AgentTaskFileList{SHA: commit.ID.String(), Files: make([]string, 0, end-start), More: len(files) - end}
	for _, e := range files[start:end] {
		list.Files = append(list.Files, e.Name())
		if e.IsLink() {
			list.Links = append(list.Links, e.Name())
		}
	}
	return list, nil
}
