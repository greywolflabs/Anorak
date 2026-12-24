// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"fmt"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
)

// An open file of the Files tab marks the lines the task added or changed
//: the lines Changes shows as added, read from the whole patch
// rather than Changes' first maxPatchLines, so a big change is never half marked.

// AgentTaskChangedLines is one changed file's added lines at head sha, as ranges of its new line numbers.
type AgentTaskChangedLines struct {
	Path    string `json:"path"`
	HeadSHA string `json:"head_sha"`
	// Lines are [first, last] ranges, ascending, up to line fileRowsLines, the most an open file shows
	Lines [][2]int `json:"lines"`
}

// AgentTaskDiffChanged is the lines of path the task's branch added since it left its base, at head sha, without
// whitespace-only changes when ignoreSpace: the same git diff Changes renders (gitdiff's getDiffBasic), read in full.
func AgentTaskDiffChanged(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha, path string, ignoreSpace bool) (*AgentTaskChangedLines, error) {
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
	out := &AgentTaskChangedLines{Path: path, HeadSHA: r.head, Lines: [][2]int{}}
	if file.Binary || file.Submodule {
		return out, nil
	}
	paths := []string{":(literal)" + path} // a name is never a pattern
	if file.OldPath != "" {
		paths = append(paths, ":(literal)"+file.OldPath)
	}
	cmd := gitcmd.NewCommand("diff", "--no-color", "--no-ext-diff")
	if ignoreSpace {
		cmd.AddArguments("-w")
	}
	lines := newAddedLines(fileRowsLines)
	cmd.AddOptionFormat("--find-renames=%s", setting.Git.DiffRenameSimilarityThreshold).AddDynamicArguments(from, r.head).AddDashesAndList(paths...)
	if err := cmd.WithRepo(repo).WithStdoutCopy(lines).Run(ctx); err != nil {
		return nil, err
	} else if lines.bad {
		return nil, fmt.Errorf("AgentTaskDiffChanged: a hunk header that doesn't parse: %q", lines.badAt)
	}
	out.Lines = lines.ranges
	return out, nil
}

// addedLines reads a patch as git writes it and keeps the new line numbers of its first file's added lines, up to
// until, as ranges: a type change prints the old file's patch and then the new one's for the same path, and Changes
// renders only the first (MaxFiles 1). A line is told by its first byte, so no line's text is kept but the start of a
// hunk's or a file's header.
type addedLines struct {
	until  int
	ranges [][2]int
	bad    bool   // a hunk header that doesn't parse: no ranges are better than wrong ones
	badAt  string // that header, for the error

	midLine bool   // within a line, past its first byte
	header  []byte // the start of a line that may be a header, nil otherwise
	inHunk  bool
	next    int // the new line number of the hunk's next line
	files   int // `diff --git` lines seen
}

// newAddedLines keeps added lines up to until; none is an empty list, never JSON's null.
func newAddedLines(until int) *addedLines {
	return &addedLines{until: until, ranges: [][2]int{}}
}

const hunkHeaderMax = 256 // `@@ -a,b +c,d @@` and some of the function line, or `diff --git `

func (a *addedLines) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if !a.midLine {
			a.lineStart(p[0])
			a.midLine = true
		}
		end := bytes.IndexByte(p, '\n')
		chunk := p
		if end >= 0 {
			chunk = p[:end]
		}
		if a.header != nil && len(a.header) < hunkHeaderMax {
			a.header = append(a.header, chunk[:min(len(chunk), hunkHeaderMax-len(a.header))]...)
		}
		if end < 0 {
			break
		}
		a.lineEnd()
		p = p[end+1:]
	}
	return n, nil
}

func (a *addedLines) lineStart(c byte) {
	if a.inHunk {
		switch c {
		case ' ':
			a.next++
			return
		case '+':
			a.add(a.next)
			a.next++
			return
		case '-', '\\': // a removed line, or "\ No newline at end of file"
			return
		}
		a.inHunk = false // a new hunk, or the next file
	}
	if c == '@' || c == 'd' {
		a.header = []byte{}
	}
}

func (a *addedLines) lineEnd() {
	a.midLine = false
	header := a.header
	a.header = nil
	switch {
	case header == nil || a.files > 1:
	case bytes.HasPrefix(header, []byte("diff --git ")):
		a.files++
	case header[0] == '@':
		start, ok := hunkNewStart(header)
		if !ok {
			a.bad, a.badAt = true, string(header)
			return
		}
		a.inHunk, a.next = a.files <= 1, start
	}
}

func (a *addedLines) add(n int) {
	if n > a.until {
		return
	}
	if last := len(a.ranges) - 1; last >= 0 && a.ranges[last][1] == n-1 {
		a.ranges[last][1] = n
		return
	}
	a.ranges = append(a.ranges, [2]int{n, n})
}

// hunkNewStart is the new side's first line of a hunk header `@@ -a[,b] +c[,d] @@`.
func hunkNewStart(header []byte) (int, bool) {
	rest, ok := bytes.CutPrefix(header, []byte("@@ -"))
	if !ok {
		return 0, false
	}
	_, rest, ok = bytes.Cut(rest, []byte(" +"))
	if !ok {
		return 0, false
	}
	end := bytes.IndexAny(rest, ", ")
	if end < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(string(rest[:end]))
	return n, err == nil
}
