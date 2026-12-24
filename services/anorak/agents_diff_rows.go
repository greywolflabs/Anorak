// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"html/template"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/htmlutil"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	"gitea.dev/services/gitdiff"
)

// The task page reads a changed file as rows Gitea's own diff renders: coloured, escaped, with the changed words marked,
// and gaps that unfold more of the file.

// AgentDiffRow is one row of a changed file: a hunk header or gap (kind hunk), or a line (add, del, ctx).
type AgentDiffRow struct {
	Kind string `json:"kind"`
	Old  int    `json:"old,omitzero"`
	New  int    `json:"new,omitzero"`
	// HTML is the line's text, escaped and coloured, or a hunk's header, escaped
	HTML template.HTML `json:"html"`
	// Gap is the unchanged lines hidden before a hunk, or after the last one, which diff/lines unfolds
	Gap *AgentDiffGap `json:"gap,omitempty"`
}

// AgentDiffGap is Gitea's blob excerpt section: the last lines shown before it, the next shown after it, and the hunk
// it heads. Expand is up, down, updown or single.
type AgentDiffGap struct {
	LastLeft  int    `json:"last_left"`
	LastRight int    `json:"last_right"`
	Left      int    `json:"left"`
	Right     int    `json:"right"`
	LeftSize  int    `json:"left_size"`
	RightSize int    `json:"right_size"`
	Expand    string `json:"expand"`
}

// AgentTaskDiffRows is one changed file as the task page shows it.
type AgentTaskDiffRows struct {
	Path    string          `json:"path"`
	HeadSHA string          `json:"head_sha"`
	Rows    []*AgentDiffRow `json:"rows"`
	// Truncated says the file has more than the rows show: the full diff page has the rest
	Truncated bool `json:"truncated,omitempty"`
	Binary    bool `json:"binary,omitempty"`
}

// AgentTaskDiffFileRows is one changed file's rows at head sha, at most maxPatchLines of them, without whitespace-only
// changes when ignoreSpace.
func AgentTaskDiffFileRows(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha, path string, ignoreSpace bool, locale translation.Locale) (*AgentTaskDiffRows, error) {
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
	out := &AgentTaskDiffRows{Path: path, HeadSHA: r.head, Rows: []*AgentDiffRow{}, Binary: file.Binary || file.Submodule}
	if out.Binary {
		return out, nil
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	paths := []string{":(literal)" + path} // a name is never a pattern
	if file.OldPath != "" {
		paths = append(paths, ":(literal)"+file.OldPath)
	}
	opts := &gitdiff.DiffOptions{
		DiffCommonOptions: gitdiff.DiffCommonOptions{BeforeCommitID: from, AfterCommitID: r.head},
		MaxLines:          maxPatchLines, MaxLineCharacters: setting.Git.MaxGitDiffLineCharacters, MaxFiles: 1,
	}
	if ignoreSpace {
		opts.WhitespaceBehavior = gitdiff.GetWhitespaceFlag("ignore-all")
	}
	diff, err := gitdiff.GetDiffForRender(ctx, repo.Link(), gitRepo, opts, paths...)
	if err != nil {
		return nil, err
	}
	if len(diff.Files) == 0 { // only whitespace changed, and that's hidden
		return out, nil
	}
	out.Rows, out.Truncated = diffFileRows(diff.Files[0], locale)
	return out, nil
}

// diffFileRows are a parsed file's rows; a cut file unfolds no gaps, as what follows the cut isn't known.
func diffFileRows(file *gitdiff.DiffFile, locale translation.Locale) ([]*AgentDiffRow, bool) {
	rows := []*AgentDiffRow{}
	for _, section := range file.Sections {
		rows = append(rows, sectionRows(section, !file.IsIncomplete, locale)...)
	}
	return rows, file.IsIncomplete
}

func sectionRows(section *gitdiff.DiffSection, gaps bool, locale translation.Locale) []*AgentDiffRow {
	rows := make([]*AgentDiffRow, 0, len(section.Lines))
	for _, line := range section.Lines {
		row := &AgentDiffRow{}
		switch line.Type {
		case gitdiff.DiffLineSection:
			row.Kind = "hunk"
			row.HTML = htmlutil.EscapeString(strings.TrimSuffix(line.Content, "\n"))
			if expand := line.GetExpandDirection(); gaps && expand != "" {
				s := line.SectionInfo
				row.Gap = &AgentDiffGap{
					LastLeft: s.LastLeftIdx, LastRight: s.LastRightIdx, Left: s.LeftIdx, Right: s.RightIdx,
					LeftSize: s.LeftHunkSize, RightSize: s.RightHunkSize, Expand: expand,
				}
			} else if row.HTML == "" {
				continue // a tail with nothing left to unfold
			}
			rows = append(rows, row)
			continue
		case gitdiff.DiffLineAdd:
			row.Kind, row.New = "add", line.RightIdx
		case gitdiff.DiffLineDel:
			row.Kind, row.Old = "del", line.LeftIdx
		default:
			row.Kind, row.Old, row.New = "ctx", line.LeftIdx, line.RightIdx
		}
		row.HTML = template.HTML(strings.TrimSuffix(string(section.GetComputedInlineDiffFor(line, locale).Content), "\n"))
		rows = append(rows, row)
	}
	return rows
}

var errDiffGap = agentErr(http.StatusBadRequest, "invalid", "the lines asked for aren't a gap in the file's changes")

// AgentTaskDiffLines unfolds up to gitdiff.BlobExcerptChunkSize unchanged lines of a gap in a file changed in place,
// read from head sha, and the gap still left.
func AgentTaskDiffLines(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha, path string, gap gitdiff.BlobExcerptOptions, locale translation.Locale) ([]*AgentDiffRow, error) {
	if !validDiffGap(gap) {
		return nil, errDiffGap
	}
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
	if file.Binary || file.Submodule || (file.Status != "modified" && file.Status != "renamed") { // only these have both sides
		return nil, errDiffGap
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	commit, err := gitRepo.GetCommit(ctx, r.head)
	if err != nil {
		return nil, err
	}
	blob, err := commit.GetBlobByPath(ctx, gitRepo, path)
	if err != nil {
		return nil, err
	}
	reader, err := blob.DataAsync(ctx)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	section, err := gitdiff.BuildBlobExcerptDiffSection(path, reader, gap)
	if err != nil {
		return nil, err
	}
	return sectionRows(section, true, locale), nil
}

// validDiffGap is a gap as a hunk row gave it: unchanged lines hide the same count on both sides.
func validDiffGap(g gitdiff.BlobExcerptOptions) bool {
	switch g.Direction {
	case "up", "down", "single":
	default:
		return false
	}
	return g.LastLeft >= 0 && g.LastRight >= 0 && g.LeftHunkSize >= 0 && g.RightHunkSize >= 0 &&
		g.LeftIndex > g.LastLeft && g.RightIndex > g.LastRight && g.LeftIndex-g.LastLeft == g.RightIndex-g.LastRight
}
