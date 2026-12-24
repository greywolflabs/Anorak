// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"html/template"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/renderhelper"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/charset"
	"gitea.dev/modules/git"
	"gitea.dev/modules/htmlutil"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/translation"
)

// The project's Files page reads (docs/anorak/agents.md, "The project's page"): the task's Files tab's answers for a
// state of the project, with when each entry last changed and Markdown rendered.

const filesTimesBudget = 5 * time.Second // as long as the times of one answer's folders may take

// ProjectHead is where a state of the project's files stands: its commit and its last change, and for a chat's files
// where the chat's work stands.
type ProjectHead struct {
	SHA  string             `json:"sha"`
	Live bool               `json:"live"`
	At   string             `json:"at,omitempty"`
	Chat *ProjectHeadChat   `json:"chat,omitempty"`
	Last *api.ProjectChange `json:"last,omitempty"`
}

// ProjectHeadChat is the own-branch chat whose files a state shows.
type ProjectHeadChat struct {
	Index int64  `json:"index"`
	Title string `json:"title"`
	URL   string `json:"url"`
	// Work is where its work stands against the project, as its git answer's project part says
	Work       string `json:"work"`
	CompareURL string `json:"compare_url"`
}

// ProjectStateHead is ProjectHead of a state.
func ProjectStateHead(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, s *ProjectState) (*ProjectHead, error) {
	last, err := ProjectLastChange(ctx, perm, repo, s.SHA, "")
	if err != nil {
		return nil, err
	}
	out := &ProjectHead{SHA: s.SHA, Live: s.Live(), At: s.At, Last: last}
	if t := s.Chat; t != nil {
		out.Chat = &ProjectHeadChat{Index: t.Index, Title: t.Title, URL: taskPath(repo, t.Index), Work: "unknown", CompareURL: ProjectCompareLink(repo, t.Index)}
		head, err := taskBranchHead(ctx, repo, t.Branch)
		if err != nil {
			return nil, err
		}
		base, err := taskBranchHead(ctx, repo, repo.DefaultBranch)
		if err != nil {
			return nil, err
		}
		if head != "" && base != "" {
			switch facts, err := loadProjectFacts(ctx, repo, base, head); {
			case err != nil: // the page shows the files, and asks again with the next head
			case facts.holds && (t.Added != nil || head != t.BranchSHA):
				out.Chat.Work = "added"
			case facts.holds || facts.same:
				out.Chat.Work = "nothing"
			default:
				out.Chat.Work = "not_added"
			}
		}
	}
	return out, nil
}

// ProjectCompareLink is the Compare page of a chat of a project.
func ProjectCompareLink(repo *repo_model.Repository, index int64) string {
	return taskPath(repo, index) + "/compare"
}

// taskPath is a task's page, relative to the site.
func taskPath(repo *repo_model.Repository, index int64) string {
	return repo.Link() + "/agents/" + strconv.FormatInt(index, 10)
}

// projectFilesAt opens the state's commit, which must be sha: a live state whose branch moved is stale.
func projectFilesAt(ctx context.Context, repo *repo_model.Repository, s *ProjectState, sha string) (*git.Repository, *git.Commit, error) {
	if sha != s.SHA {
		e := agentErr(http.StatusConflict, "stale", "the project's files moved on")
		e.Current = map[string]any{"sha": s.SHA}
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

// ProjectFolder is the task's Files answer for the state's commit, which must be sha, each listed entry with when it
// last changed, as far as the budget goes.
func ProjectFolder(ctx context.Context, repo *repo_model.Repository, s *ProjectState, sha, dir string, skip int, open []string) (*AgentTaskFolder, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	gitRepo, commit, err := projectFilesAt(ctx, repo, s, sha)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	folder, err := filesFolder(ctx, repo, gitRepo, commit, dir, skip, open)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(filesTimesBudget)
	var stamp func(dir string, nodes []*AgentFilesNode) error
	stamp = func(dir string, nodes []*AgentFilesNode) error {
		left := time.Until(deadline)
		if len(nodes) == 0 || left <= 0 {
			return nil
		}
		tree, ok, err := folderAt(ctx, gitRepo, commit, dir)
		if err != nil || !ok {
			return err
		}
		all, err := tree.ListEntries(ctx, gitRepo)
		if err != nil {
			return err
		}
		listed := make(map[string]*AgentFilesNode, len(nodes))
		for _, n := range nodes {
			listed[n.EntryName] = n
		}
		var entries git.Entries
		for _, e := range all {
			if listed[e.Name()] != nil {
				entries = append(entries, e)
			}
		}
		infos, _, err := entries.GetCommitsInfo(ctx, left, repo.Link(), gitRepo, commit, dir)
		if err != nil {
			return err
		}
		for _, info := range infos {
			if info.Commit != nil {
				listed[info.Entry.Name()].Changed = info.Commit.Committer.When.Unix()
			}
		}
		for _, n := range nodes {
			if err := stamp(n.FullPath, n.Children); err != nil {
				return err
			}
		}
		return nil
	}
	if err := stamp(dir, folder.Nodes); err != nil {
		return nil, err
	}
	return folder, nil
}

// ProjectFile is a file of a state of the project: the task's file answer, its last change and, for a file a markup
// renderer shows in place (Markdown), the file rendered.
type ProjectFile struct {
	*AgentTaskFile
	Last *api.ProjectChange `json:"last,omitempty"`
	HTML template.HTML      `json:"html,omitempty"`
}

// ProjectFileOf is the file p of the state's commit, which must be sha.
func ProjectFileOf(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, s *ProjectState, sha, p string, locale translation.Locale) (*ProjectFile, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	gitRepo, commit, err := projectFilesAt(ctx, repo, s, sha)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	file, err := fileOf(ctx, repo, gitRepo, commit, p, locale)
	if err != nil {
		return nil, err
	}
	out := &ProjectFile{AgentTaskFile: file}
	if out.Last, err = ProjectLastChange(ctx, perm, repo, sha, p); err != nil {
		return nil, err
	}
	if file.Kind == "text" {
		if out.HTML, err = renderProjectFile(ctx, repo, gitRepo, commit, p, locale); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// renderProjectFile is the file rendered by its markup renderer, links and pictures resolved at the commit (which the
// project's code addresses send to its own pages); "" when no renderer shows it in place.
func renderProjectFile(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, commit *git.Commit, p string, locale translation.Locale) (template.HTML, error) {
	ref := "commit/" + commit.ID.String()
	rctx := renderhelper.NewRenderContextRepoFile(ctx, repo, renderhelper.RepoFileOptions{CurrentRefSubURL: ref, CurrentTreePath: path.Dir(p)}).WithRelativePath(p)
	entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, p)
	if err != nil {
		return "", err
	}
	data, err := entry.Blob(gitRepo).GetBlobBytes(ctx, setting.UI.MaxDisplayFileSize)
	if err != nil {
		return "", err
	}
	renderer := rctx.DetectMarkupRenderer(data)
	if renderer == nil {
		return "", nil
	} else if opts, ok := markup.GetExternalRendererOptions(renderer); ok && opts.DisplayInIframe {
		return "", nil
	}
	sb := &htmlutil.HTMLBuilder{}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if markup.RendererNeedPostProcess(renderer) {
			_, _ = charset.EscapeControlReader(pr, sb, locale, charset.EscapeOptionsForView())
		} else {
			_, _ = io.Copy(sb.OriginWriter(), pr)
		}
	}()
	err = markup.RenderWithRenderer(rctx, renderer, charset.ToUTF8WithFallbackReader(strings.NewReader(string(data)), charset.ConvertOpts{}), pw)
	_ = pw.CloseWithError(err)
	<-done
	return sb.HTMLString(), err
}

// ProjectFileNames is the task's file list answer for the state's commit, which must be sha.
func ProjectFileNames(ctx context.Context, repo *repo_model.Repository, s *ProjectState, sha string, skip int) (*AgentTaskFileList, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	gitRepo, commit, err := projectFilesAt(ctx, repo, s, sha)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	return fileNamesOf(ctx, gitRepo, commit, skip)
}
