// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"html/template"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/charset"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/attribute"
	"gitea.dev/modules/highlight"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
)

// The Files tab opens one file of the commit it shows, read-only and coloured as the code view's file page does
//.

var (
	fileRowsLines = 5000       // lines of a text file an answer gives
	fileRowsBytes = 512 * 1024 // and bytes, whichever comes first
)

const fileLinkMax = 4 * 1024 // a link's target is a path

// AgentTaskFile is one file of the commit the task's Files tab shows. Kind is text, image, binary, too_large, lfs or
// link; only text has rows.
type AgentTaskFile struct {
	SHA  string `json:"sha"`
	Path string `json:"path"`
	Kind string `json:"kind"`
	// Size is the file's size in bytes, an LFS file's object's
	Size int64 `json:"size"`
	// Lines is how many lines a text file has, all of them, as an editor numbers them
	Lines int `json:"lines,omitempty"`
	// Rows are a text file's first lines, escaped and coloured
	Rows []template.HTML `json:"rows,omitempty"`
	// Truncated says the rows stop before the file does: the code view has the rest
	Truncated bool `json:"truncated,omitempty"`
	// Target is where a link points
	Target string `json:"target,omitempty"`
	RawURL string `json:"raw_url"`
}

var errNoFile = agentErr(http.StatusNotFound, "not_found", "no such file")

// AgentTaskFileRows is the file p of the commit the task's Files tab shows, which must be sha; a folder, a submodule
// or a path through a link is no file.
func AgentTaskFileRows(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, sha, p string, locale translation.Locale) (*AgentTaskFile, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	gitRepo, commit, err := taskFilesAt(ctx, perm, repo, task, sha)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	return fileOf(ctx, repo, gitRepo, commit, p, locale)
}

// fileOf is the file p of the commit, as AgentTaskFileRows answers it.
func fileOf(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, commit *git.Commit, p string, locale translation.Locale) (*AgentTaskFile, error) {
	sha := commit.ID.String()
	if p == "" || !cleanTreePath(p) {
		return nil, errNoFile
	}
	dir, name := path.Split(p)
	tree, ok, err := folderAt(ctx, gitRepo, commit, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return nil, err
	} else if !ok {
		return nil, errNoFile
	}
	entries, err := tree.ListEntries(ctx, gitRepo)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(entries, func(e *git.TreeEntry) bool { return e.Name() == name })
	if i < 0 || entries[i].IsDir() || entries[i].IsSubModule() {
		return nil, errNoFile
	}
	entry := entries[i]
	escaped := util.PathEscapeSegments(p)
	out := &AgentTaskFile{SHA: sha, Path: p, RawURL: repo.Link() + "/raw/commit/" + sha + "/" + escaped}
	blob := entry.Blob(gitRepo)
	out.Size = blob.Size(ctx)
	if entry.IsLink() {
		target, err := blob.GetBlobBytes(ctx, fileLinkMax)
		if err != nil {
			return nil, err
		}
		out.Kind, out.Target = "link", string(target)
		return out, nil
	}
	rc, err := blob.DataAsync(ctx)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	head := make([]byte, lfs.MetaFileMaxSize)
	n, err := util.ReadAtMost(rc, head)
	if err != nil {
		return nil, err
	}
	head = head[:n]
	sniffed := typesniffer.DetectContentType(head)
	if pointer, _ := lfs.ReadPointerFromBuffer(head); setting.LFS.StartServer && sniffed.IsText() && pointer.IsValid() {
		if meta, err := git_model.GetLFSMetaObjectByOid(ctx, repo.ID, pointer.Oid); err == nil && meta != nil {
			out.Kind, out.Size, out.RawURL = "lfs", meta.Size, repo.Link()+"/media/commit/"+sha+"/"+escaped
			return out, nil
		}
	}
	svgImage := sniffed.IsSvgImage() && setting.UI.SVG.Enabled // the code view shows it as the image
	switch {
	case out.Size >= setting.UI.MaxDisplayFileSize:
		out.Kind = "too_large"
		return out, nil
	case svgImage || sniffed.IsImage() && !sniffed.IsSvgImage():
		out.Kind = "image"
		return out, nil
	case !sniffed.IsRepresentableAsText():
		out.Kind = "binary"
		return out, nil
	}
	shown, lines, truncated, err := readLines(charset.ToUTF8WithFallbackReader(io.MultiReader(bytes.NewReader(head), rc), charset.ConvertOpts{}))
	if err != nil {
		return nil, err
	}
	out.Kind, out.Lines, out.Truncated = "text", lines, truncated
	language := ""
	if attrs, err := attribute.CheckAttributes(ctx, gitRepo, sha, attribute.CheckAttributeOpts{
		Filenames: []string{p}, Attributes: []string{attribute.LinguistLanguage, attribute.GitlabLanguage},
	}); err == nil && attrs[p] != nil {
		language = attrs[p].GetLanguage().Value()
	}
	rows, _ := highlight.RenderFullFile(p, language, shown)
	for i, row := range rows {
		_, rows[i] = charset.EscapeControlHTML(row, locale)
	}
	out.Rows = rows
	return out, nil
}

// readLines keeps the first lines of r that an answer gives (cutLines) and counts the rest without keeping it: how many
// lines an editor numbers (none when empty, a last one only when something follows the last line break).
func readLines(r io.Reader) (shown []byte, lines int, truncated bool, err error) {
	kept, err := io.ReadAll(io.LimitReader(r, int64(fileRowsBytes)+1)) // one byte past the limit says whether a line goes on
	if err != nil {
		return nil, 0, false, err
	}
	shown = cutLines(kept, fileRowsLines, fileRowsBytes)
	lines = bytes.Count(kept, []byte{'\n'})
	size, last := len(kept), byte('\n')
	if size > 0 {
		last = kept[size-1]
	}
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if chunk := buf[:n]; len(chunk) > 0 {
			lines += bytes.Count(chunk, []byte{'\n'})
			size, last = size+n, chunk[len(chunk)-1]
		}
		if err == io.EOF {
			break
		} else if err != nil {
			return nil, 0, false, err
		}
	}
	if last != '\n' {
		lines++
	}
	return shown, lines, len(shown) < size, nil
}

// cutLines is text's first maxLines lines, at most maxBytes of them: whole lines, or the first line cut at a character
// when it alone is longer.
func cutLines(text []byte, maxLines, maxBytes int) []byte {
	end := 0
	for range maxLines {
		if end >= len(text) {
			return text
		}
		next := bytes.IndexByte(text[end:], '\n')
		lineEnd := len(text)
		if next >= 0 {
			lineEnd = end + next + 1
		}
		if lineEnd > maxBytes {
			if end == 0 {
				cut := maxBytes
				for cut > 0 && !utf8.RuneStart(text[cut]) {
					cut--
				}
				return text[:cut]
			}
			return text[:end]
		}
		end = lineEnd
	}
	return text[:end]
}
