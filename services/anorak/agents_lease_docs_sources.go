// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Outside sources as an attempt's docs tools read them: in the
// repo's Drive the sources linked to it and live (DocSourceLinkLive), with scope=mine the person's own, each call
// checking the source again, as the Drive tab's search and fetched-text page do.

const leaseSourcesMax = 50 // sources a lease names for the tool descriptions

var (
	errNoSuchSource     = agentErr(http.StatusNotFound, "not_found", "no such source")
	errNoSuchSourcePage = agentErr(http.StatusNotFound, "not_found", "no such page in that source: give the path docs_search or docs_list gave with it")
	errSourceInvalid    = agentErr(http.StatusUnprocessableEntity, "invalid", "give source as an outside source's number a docs answer or the tool description gave")
	errSourceTask       = agentErr(http.StatusUnprocessableEntity, "invalid", "give either task or source, not both")
	errSourceFolder     = agentErr(http.StatusUnprocessableEntity, "invalid", "an outside source has no folders: leave folder out with source")
	errSourceChanging   = agentErr(http.StatusConflict, "changed", "the page is being fetched again right now: read it again")
)

// sourceUnavailable refuses a call a library didn't answer, naming it, so no agent takes it for an empty answer.
func sourceUnavailable(e *DocSourceLiveError) error {
	return agentErr(http.StatusBadGateway, agent.DriveSourceUnavailable, "%s", cutDocSourceError(e.Error()))
}

// leaseLiveErr is a live call's error as an agent gets it.
func leaseLiveErr(err error) error {
	if e, ok := errors.AsType[*DocSourceLiveError](err); ok {
		return sourceUnavailable(e)
	}
	switch {
	case errors.Is(err, ErrDocSourceNotExist):
		return errNoSuchSource
	case errors.Is(err, errDocSourceLivePage):
		return errNoSuchSourcePage
	}
	return err
}

// leaseDocsSources is the lease's DocsSources and DocsSourceList: a planning or build turn whose driver reads the
// repo's Drive, while outside sources are on, with the repo's live linked sources.
func leaseDocsSources(ctx context.Context, repo *repo_model.Repository, turn *anorak_model.AgentTurn) (bool, []agent.DriveSourceRef, error) {
	if turn.Mode != agent.PhasePlan && turn.Mode != agent.PhaseBuild || !setting.AnorakDocs.OutsideSourcesOn() {
		return false, nil, nil
	}
	driver, err := user_model.GetUserByID(ctx, turn.Identity.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil, nil
	} else if err != nil {
		return false, nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return false, nil, err
	} else if !CanReadDocs(perm) {
		return false, nil, nil
	}
	list, err := DriveSources(ctx, RepoDrive(repo))
	if err != nil {
		return false, nil, err
	}
	var refs []agent.DriveSourceRef
	for _, s := range list[:min(len(list), leaseSourcesMax)] {
		refs = append(refs, agent.DriveSourceRef{ID: s.ID, Name: s.Name, Kind: s.Kind})
	}
	return true, refs, nil
}

// leaseLiveSources are the libraries the Drive covers, which a search of everything leaves to a search of their own.
func leaseLiveSources(ctx context.Context, drive Drive) ([]agent.DriveSourceRef, error) {
	list, err := DriveSources(ctx, drive)
	if err != nil {
		return nil, err
	}
	var refs []agent.DriveSourceRef
	for _, s := range list {
		if s.IsLive() && len(refs) < leaseSourcesMax {
			refs = append(refs, agent.DriveSourceRef{ID: s.ID, Name: s.Name, Kind: s.Kind})
		}
	}
	return refs, nil
}

// leaseDriveSource is the source id of those the Drive's search covers, errNoSuchSource for any other.
func leaseDriveSource(ctx context.Context, drive Drive, id int64) (*anorak_model.DocSource, error) {
	if id <= 0 {
		return nil, errSourceInvalid
	}
	s, err := driveSource(ctx, drive, id)
	if errors.Is(err, ErrDocSourceNotExist) {
		return nil, errNoSuchSource
	}
	return s, err
}

// leaseSourceEntries are the sources the Drive's search covers, as the top of a list names them.
func leaseSourceEntries(ctx context.Context, drive Drive) ([]agent.DriveSourceEntry, error) {
	list, err := DriveSources(ctx, drive)
	if err != nil {
		return nil, err
	}
	var entries []agent.DriveSourceEntry
	for _, s := range list[:min(len(list), leaseSourcesMax)] {
		entry := agent.DriveSourceEntry{Source: s.ID, Name: s.Name, Kind: s.Kind, Pages: s.Pages, Fetched: agentTime(s.LastFetchedUnix)}
		if s.IsLive() {
			chosen, _ := chosenKiwixBooks(DocSourceCatalog(s), DocSourceBookNames(s))
			entry.Pages, entry.Books, entry.Live = 0, len(chosen), true
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// leaseSourceList lists a page of a source's pages in the order they were found, from after on, p<page ID> as an
// earlier page gave it.
func leaseSourceList(ctx context.Context, drive Drive, id int64, folder, after string) (*agent.DriveList, error) {
	if folder != "" {
		return nil, errSourceFolder
	}
	var afterID int64
	if after != "" {
		n, err := strconv.ParseInt(after[1:], 10, 64)
		if after[0] != 'p' || err != nil || n < 0 {
			return nil, errDriveCursor
		}
		afterID = n
	}
	s, err := leaseDriveSource(ctx, drive, id)
	if err != nil {
		return nil, err
	}
	if s.IsLive() {
		return nil, liveListRefusal(s)
	}
	pages, err := anorak_model.ListDocSourcePagesAfter(ctx, s.ID, afterID, driveListPage+1)
	if err != nil {
		return nil, err
	}
	list := &agent.DriveList{Source: s.ID, SourceName: s.Name, Folders: []agent.DriveFolder{}, Files: []agent.DriveFile{}, Pages: []agent.DriveSourcePage{}}
	size := jsonLen(list) + 32 // 32 for next
	for i, p := range pages {
		entry := agent.DriveSourcePage{Path: p.Path, Title: p.Title, URL: p.URL, Fetched: agentTime(p.FetchedUnix), Text: string(p.State), Reason: p.Error, Cut: p.Cut}
		if i == driveListPage || i > 0 && size+jsonLen(entry)+1 > driveAnswerMax {
			list.Next = "p" + strconv.FormatInt(pages[i-1].ID, 10)
			break
		}
		list.Pages, size = append(list.Pages, entry), size+jsonLen(entry)+1
	}
	if _, err := leaseDriveSource(ctx, drive, id); err != nil { // unlinked or deleted meanwhile
		return nil, err
	}
	return list, nil
}

// liveListRefusal answers a list of a library, which has no page list: search it, in the books it names.
func liveListRefusal(s *anorak_model.DocSource) error {
	chosen, _ := chosenKiwixBooks(DocSourceCatalog(s), DocSourceBookNames(s))
	titles := make([]string, 0, len(chosen))
	for _, b := range chosen {
		titles = append(titles, b.Title)
	}
	msg := fmt.Sprintf("source %d (%s) is a Kiwix library, searched live with no page list: pass source %d to docs_search, then docs_read with the source and a result's path", s.ID, s.Name, s.ID)
	if len(titles) > 0 {
		msg += ". Its books: " + strings.Join(titles, ", ")
	}
	return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", cutDocSourceError(msg))
}

// leaseLiveText reads a stretch of a library's page, read live, as leaseSourceText reads a stored one: the cursor's
// revision stands for the book's content ID, so a read after the library was updated starts over, Changed.
func leaseLiveText(ctx context.Context, drive Drive, s *anorak_model.DocSource, pagePath string, pageFrom, pageTo int, cursor driveCursor) (*agent.DriveText, error) {
	t, err := ReadDriveLive(ctx, drive, s.ID, pagePath)
	if err != nil {
		return nil, leaseLiveErr(err)
	}
	answer := &agent.DriveText{Path: t.Path, Source: s.ID, SourceName: s.Name, Title: t.Title, URL: t.URL, MediaType: t.MediaType, Revision: t.Revision, Text: string(t.State), Reason: t.Reason, Cut: t.Cut, Parts: []agent.DriveTextPart{}}
	if cursor.revision != 0 && cursor.revision != t.Revision {
		answer.Changed, cursor = true, driveCursor{}
	}
	if t.State != anorak_model.DocTextFound {
		return answer, nil
	}
	return answer, fillTextParts(answer, t.Revision, cursor, func(from int) ([]snippetText, error) {
		var parts []snippetText
		for _, p := range t.Parts {
			if p.Part >= from && (pageFrom == 0 || p.Page >= pageFrom && p.Page <= pageTo) && len(parts) < drivePartBatch {
				parts = append(parts, p)
			}
		}
		return parts, nil
	})
}

// leaseSourceText reads a stretch of a source page's stored text, as AgentLeaseDriveText reads a file's: the cursor's
// revision is the page's generation, so a page fetched anew since starts over, Changed.
func leaseSourceText(ctx context.Context, drive Drive, id int64, pagePath, pages, next string) (*agent.DriveText, error) {
	pageFrom, pageTo, err := parseDrivePages(pages)
	if err != nil {
		return nil, err
	}
	cursor, ok := parseDriveCursor(next)
	if !ok || !utf8.ValidString(pagePath) {
		return nil, errDriveCursor
	}
	s, err := leaseDriveSource(ctx, drive, id)
	if err != nil {
		return nil, err
	}
	if s.IsLive() {
		return leaseLiveText(ctx, drive, s, pagePath, pageFrom, pageTo, cursor)
	}
	for range 2 { // once more when the crawler saved the page while it was read
		found, err := anorak_model.GetDocSourcePagesByPaths(ctx, s.ID, []string{pagePath})
		if err != nil {
			return nil, err
		}
		p := found[pagePath]
		if p == nil {
			return nil, errNoSuchSourcePage
		}
		answer := &agent.DriveText{Path: p.Path, Source: s.ID, SourceName: s.Name, Title: p.Title, URL: p.URL, MediaType: p.MediaType, Revision: p.Gen, Text: string(p.State), Reason: p.Error, Cut: p.Cut, Parts: []agent.DriveTextPart{}}
		at := cursor
		if at.revision != 0 && at.revision != p.Gen {
			answer.Changed, at = true, driveCursor{}
		}
		if p.State == anorak_model.DocTextFound {
			if err := fillTextParts(answer, p.Gen, at, func(from int) ([]snippetText, error) {
				parts, err := anorak_model.ListDocSourcePartsFrom(ctx, p.ID, from, pageFrom, pageTo, drivePartBatch)
				texts := make([]snippetText, len(parts))
				for i, part := range parts {
					texts[i] = snippetText{Part: part.Part, Page: part.Page, Text: part.Text}
				}
				return texts, err
			}); err != nil {
				return nil, err
			}
		}
		now, err := anorak_model.GetDocSourcePage(ctx, s.ID, p.ID)
		if err != nil {
			return nil, err
		} else if now == nil {
			return nil, errNoSuchSourcePage
		} else if now.Gen != p.Gen {
			continue
		}
		if _, err := leaseDriveSource(ctx, drive, id); err != nil { // unlinked or deleted while it was read
			return nil, err
		}
		return answer, nil
	}
	return nil, errSourceChanging
}

// agentSearchFile is a search hit as the docs tools answer it.
func hitTime(t timeutil.TimeStamp) string {
	if t == 0 {
		return ""
	}
	return t.AsTime().UTC().Format(time.RFC3339)
}

func agentSearchFile(f *DriveSearchFile) agent.DriveSearchFile {
	switch {
	case f.History != nil && f.Issue != nil:
		return agent.DriveSearchFile{
			Kind: util.Iif(f.Issue.IsPull, agent.HitPull, agent.HitIssue), Issue: f.Issue.Index, Title: f.Issue.Title, State: string(f.Issue.State()),
			Updated: hitTime(f.Issue.UpdatedUnix), NameMatch: f.NameMatch, More: f.More,
		}
	case f.History != nil:
		t := f.Task
		repo := ""
		if f.Repo != nil {
			repo = f.Repo.FullName()
		}
		return agent.DriveSearchFile{
			Kind: agent.HitTask, Repo: repo, Task: t.Index, TaskTitle: t.Title, Status: util.Iif(t.Archived, "archived", string(t.Status)), Headline: t.Headline,
			Pull: t.PRIndex, Updated: hitTime(t.UpdatedUnix), NameMatch: f.NameMatch, More: f.More,
		}
	}
	if f.Live != nil {
		return agent.DriveSearchFile{Kind: agent.HitPage, Path: f.Live.Path, Source: f.Source.ID, SourceName: f.Source.Name, Title: f.Live.Title, Book: f.Live.BookTitle, URL: f.Live.URL, MediaType: "text/html"}
	}
	if f.Page != nil {
		return agent.DriveSearchFile{Kind: agent.HitPage, Updated: hitTime(f.Page.FetchedUnix), Path: f.Page.Path, Source: f.Source.ID, SourceName: f.Source.Name, Title: f.Page.Title, URL: f.Page.URL, MediaType: f.Page.MediaType, NameMatch: f.NameMatch, More: f.More}
	}
	file := agent.DriveSearchFile{Kind: agent.HitFile, Path: f.Doc.Path().String(), MediaType: f.Doc.MediaType, Updated: hitTime(f.Doc.UpdatedUnix), NameMatch: f.NameMatch, More: f.More}
	if f.Task != nil {
		file.Kind, file.Task, file.TaskTitle = agent.HitArtifact, f.Task.Index, f.Task.Title
	}
	return file
}
