// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
)

// UnsavedPageBudget bounds the unsaved text (changes and the files they start from) one editor page opens.
const UnsavedPageBudget = 8 * 1024 * 1024

// UnsavedPageFile is one file of an unsaved row as the editor opens it: with the text it started from and the meta the
// file list reads.
type UnsavedPageFile struct {
	UnsavedFile
	Original string         `json:"original"`
	Node     *NodeFileMeta  `json:"node,omitempty"`
	Server   *MCPServerMeta `json:"server,omitempty"`
}

// UnsavedPageRow is one of the person's rows as the editor opens it.
type UnsavedPageRow struct {
	Path    string            `json:"path"`
	Version int64             `json:"version"`
	Base    string            `json:"base"`
	Files   []UnsavedPageFile `json:"files"`
}

// UnsavedPage is a person's unsaved changes in a pipeline repository as an editor page opens them: the rows within
// UnsavedPageBudget with their text, the page's own file's first, and the rest without it.
type UnsavedPage struct {
	Rows []*UnsavedPageRow `json:"rows"`
	More []*Unsaved        `json:"more,omitempty"`
}

// LoadUnsavedPage reads doer's rows in repo for an editor page on file: each row's size and the sizes of the files it
// starts from (read from git, not their text) are counted against the budget before any text is read.
func LoadUnsavedPage(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, file string) (*UnsavedPage, error) {
	if err := unsavedAccess(ctx, doer, repo, false); err != nil {
		return nil, err
	}
	rows, err := anorak_model.ListPipelineUnsaved(ctx, repo.ID, doer.ID)
	if err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()

	type sized struct {
		row   *anorak_model.PipelineUnsaved
		files []UnsavedFile
		size  int64
		own   bool
	}
	all := make([]*sized, 0, len(rows))
	for _, row := range rows {
		s := &sized{row: row, size: row.Size}
		if err := json.Unmarshal([]byte(row.Files), &s.files); err != nil {
			return nil, err
		}
		for _, f := range s.files {
			s.own = s.own || f.Path == file || f.From == file
			if f.Blob != "" {
				if blob, err := gitRepo.GetBlob(f.Blob); err == nil {
					s.size += blob.Size(ctx)
				}
			}
		}
		all = append(all, s)
	}
	slices.SortStableFunc(all, func(a, b *sized) int { // the page's own file first, so it opens whenever it fits
		switch {
		case a.own == b.own:
			return 0
		case a.own:
			return -1
		}
		return 1
	})

	out := &UnsavedPage{Rows: []*UnsavedPageRow{}}
	var used int64
	for _, s := range all {
		if used+s.size > UnsavedPageBudget {
			u, err := unsavedOf(s.row, false)
			if err != nil {
				return nil, err
			}
			out.More = append(out.More, u)
			continue
		}
		used += s.size
		r := &UnsavedPageRow{Path: s.row.Path, Version: s.row.Version, Base: s.row.Base, Files: make([]UnsavedPageFile, 0, len(s.files))}
		for _, f := range s.files {
			pf := UnsavedPageFile{UnsavedFile: f}
			if f.Blob != "" {
				if blob, err := gitRepo.GetBlob(f.Blob); err == nil {
					if pf.Original, err = blob.GetBlobContent(ctx, maxPipelineFileSize); err != nil {
						return nil, err
					}
				}
			}
			if f.Op != "delete" {
				switch fileKind(f.Path) {
				case kindNode:
					pf.Node = NodeFileMetaOf(f.Path, []byte(f.Content))
				case kindMCP:
					pf.Server = MCPServerMetaOf(f.Path, []byte(f.Content))
				}
			}
			r.Files = append(r.Files, pf)
		}
		out.Rows = append(out.Rows, r)
	}
	return out, nil
}
