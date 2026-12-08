// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package renderhelper

import (
	"context"
	"net/url"
	"strconv"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/modules/util"
)

// RepoDocs renders a doc on a repo's Docs tab: relative links resolve among its docs from the doc's folder, never
// above the tab, and media links ask for the file inline.
type RepoDocs struct {
	*markup.SimpleRenderHelper
	ctx    *markup.RenderContext
	base   string
	folder string
}

func (r *RepoDocs) ResolveLink(link, preferLinkType string) string {
	linkType, link := markup.ParseRenderedLink(link, preferLinkType)
	if linkType == markup.LinkTypeRoot {
		return r.ctx.ResolveLinkRoot(link)
	}
	resolved := r.ctx.ResolveLinkRelative(r.base, util.PathEscapeSegments(r.folder), link)
	if linkType != markup.LinkTypeMedia && linkType != markup.LinkTypeRaw {
		return resolved
	}
	if u, err := url.Parse(link); err != nil || u.Scheme != "" || u.Host != "" {
		return resolved
	}
	u, err := url.Parse(resolved)
	if err != nil {
		return resolved
	}
	q := u.Query()
	q.Set("inline", "1")
	u.RawQuery = q.Encode()
	return u.String()
}

var _ markup.RenderHelper = (*RepoDocs)(nil)

// NewRenderContextRepoDocs renders a doc of repo's Docs tab kept in folder ("" at the top).
func NewRenderContextRepoDocs(ctx context.Context, repo *repo_model.Repository, folder string) *markup.RenderContext {
	return newRenderContextDocs(ctx, repo, repo.Link()+"/drive", folder)
}

// NewRenderContextRepoArtifact renders an artifact of the task with this index, kept in folder: its links resolve among
// the task's artifacts.
func NewRenderContextRepoArtifact(ctx context.Context, repo *repo_model.Repository, taskIndex int64, folder string) *markup.RenderContext {
	return newRenderContextDocs(ctx, repo, repo.Link()+"/drive/-/artifacts/"+strconv.FormatInt(taskIndex, 10), folder)
}

// NewRenderContextPersonalDocs renders a doc of a person's own Drive, whose pages are at base, kept in folder: its
// links resolve among the person's own files, and with no repo nothing links to issues.
func NewRenderContextPersonalDocs(ctx context.Context, base, folder string) *markup.RenderContext {
	return newRenderContextDocs(ctx, nil, base, folder)
}

func newRenderContextDocs(ctx context.Context, repo *repo_model.Repository, base, folder string) *markup.RenderContext {
	helper := &RepoDocs{base: base, folder: folder}
	rctx := markup.NewRenderContext(ctx).WithMarkupType(markdown.MarkupName).WithHelper(helper).WithEnableHeadingIDGeneration(true)
	if repo != nil {
		rctx = rctx.WithMetas(repo.ComposeRepoFileMetas(ctx))
	}
	helper.ctx = rctx
	return rctx
}
