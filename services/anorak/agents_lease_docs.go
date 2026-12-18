// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/docs/text"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/json"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/util"
)

// The repo's Drive as an attempt's docs tools read it: as the
// turn's driver, the latest revision. What they answer goes into the task's conversation, which every reader of the
// code reads, as every reader of the code reads the Drive (CanReadDocs). Search and reads by task also take people's
// tasks' artifacts, whose readers are those of the conversation
// (CanReadAgents); never node tasks' artifacts, which need Actions read too, as no node turn gets these tools. With
// scope=mine, list, text and search read the own Drive of the turn's credential owner, who must be its driver, in a
// person's task; the journal keeps those calls hidden from
// everyone but that person (memory_private.go).

const drivePartBatch = 32

var (
	driveListPage   = 100                  // entries a list page holds at most
	driveSkippedMax = 20                   // names on the share a list page says it doesn't show, the rest counted
	driveAnswerMax  = agent.DriveAnswerMax // tests lower it
)

var (
	errNoSuchDriveFile = agentErr(http.StatusNotFound, "not_found", "no such file in the repository's Drive")
	errNoSuchMineFile  = agentErr(http.StatusNotFound, "not_found", "no such file in your own Drive")
	errDriveScope      = agentErr(http.StatusUnprocessableEntity, "invalid", "give scope repo, mine or nothing")
	errDriveMineTask   = agentErr(http.StatusUnprocessableEntity, "invalid", "your own Drive holds no artifacts: leave task out with scope mine")
	errDriveMineOff    = agentErr(http.StatusForbidden, "refused", "only a person's own task, run on their own account, reads their own Drive")
	errNoSuchArtifact  = agentErr(http.StatusNotFound, "not_found", "no such artifact of that task: give the task and path a docs_search answer gave")
	errDriveCursor     = agentErr(http.StatusUnprocessableEntity, "invalid", "give a next value an earlier answer gave")
	errDrivePages      = agentErr(http.StatusUnprocessableEntity, "invalid", "give pages as a page number or a range such as 3-5")
	errDriveNotReady   = agentErr(http.StatusServiceUnavailable, "search_not_ready", "Drive search is getting ready; list and read files meanwhile")
)

// leaseDriveReader is the attempt's turn's driver, as leaseTurnDriver, in a planning or build turn, while they may read
// the repo's Drive, with the Drive scope names: the repo's ("" or "repo"), or "mine", the driver's own when
// leaseDriveMine allows it.
func leaseDriveReader(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string) (*leaseDriver, Drive, error) {
	if scope != "" && scope != "repo" && scope != agent.DriveScopeMine {
		return nil, Drive{}, errDriveScope
	}
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, Drive{}, err
	}
	if d.turn.Mode != agent.PhasePlan && d.turn.Mode != agent.PhaseBuild {
		return nil, Drive{}, agentErr(http.StatusForbidden, "refused", "only planning and build turns read the Drive")
	}
	if !CanReadDocs(d.perm) {
		return nil, Drive{}, agentErr(http.StatusForbidden, "refused", "%s can't read this repository's Drive", d.driver.Name)
	}
	if scope != agent.DriveScopeMine {
		return d, RepoDrive(d.repo), nil
	}
	if !leaseDriveMine(d.task, d.turn, d.driver) {
		return nil, Drive{}, errDriveMineOff
	}
	return d, PersonalDrive(d.driver), nil
}

// leaseDriveMine reports whether a turn reads its person's own Drive: a person's task (never a pipeline node's, which
// other people's pushes start), whose turn runs on the account of its driver, who may have a Drive of their own.
func leaseDriveMine(task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, driver *user_model.User) bool {
	return task.NodeRunID == 0 && turn.Identity.CredentialOwnerID == driver.ID && turn.Identity.DriverID == driver.ID &&
		task.DriverID == driver.ID && PersonalDriveOn(driver)
}

// leaseDocsMine is the lease's DocsMine: a planning or build turn that leaseDriveMine allows.
func leaseDocsMine(ctx context.Context, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) (bool, error) {
	if turn.Mode != agent.PhasePlan && turn.Mode != agent.PhaseBuild || task.NodeRunID != 0 {
		return false, nil
	}
	driver, err := user_model.GetUserByID(ctx, turn.Identity.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return leaseDriveMine(task, turn, driver), nil
}

// leaseArtifactTask is the repo's task with this index whose artifacts the attempt's tools may read: a person's task,
// with a driver who reads tasks. Any other answers as a missing artifact.
func leaseArtifactTask(ctx context.Context, d *leaseDriver, index int64) (*anorak_model.AgentTask, error) {
	if !CanReadAgents(ctx, d.perm) {
		return nil, errNoSuchArtifact
	}
	task, has, err := anorak_model.GetAgentTask(ctx, d.repo.ID, index)
	if err != nil {
		return nil, err
	} else if !has || task.NodeRunID != 0 {
		return nil, errNoSuchArtifact
	}
	return task, nil
}

// leaseDriveDoc is the Drive file at filePath, or with task (an index) that task's artifact; a person's own Drive holds
// no artifacts.
func leaseDriveDoc(ctx context.Context, d *leaseDriver, drive Drive, task int64, filePath string) (*anorak_model.Doc, error) {
	kind, taskID, missing := docs.KindDoc, int64(0), errNoSuchDriveFile
	if drive.Person != nil {
		if task != 0 {
			return nil, errDriveMineTask
		}
		missing = errNoSuchMineFile
	} else if task != 0 {
		t, err := leaseArtifactTask(ctx, d, task)
		if err != nil {
			return nil, err
		}
		kind, taskID, missing = docs.KindArtifact, t.ID, errNoSuchArtifact
	}
	var doc *anorak_model.Doc
	var err error
	if kind == docs.KindDoc {
		doc, err = GetDriveFile(ctx, drive, filePath)
	} else {
		doc, err = GetDocByPath(ctx, drive, kind, taskID, filePath)
	}
	if errors.Is(err, ErrDocNotExist) {
		return nil, missing
	} else if errors.Is(err, docs.ErrPath) {
		return nil, driveInvalid(err)
	}
	return doc, agentShareErr(err)
}

// agentShareErr is what an agent reading the Drive is told when its share can't be read; other errors pass.
func agentShareErr(err error) error {
	if shareErr, ok := errors.AsType[*ShareError](err); ok {
		return agentErr(http.StatusServiceUnavailable, "share_unreachable", "%s", shareErr.AgentMessage())
	}
	switch {
	case errors.Is(err, ErrDocShareChanged), errors.Is(err, ErrDocNoContent):
		return agentErr(http.StatusConflict, "share_changed", "%s", err.Error())
	}
	return err
}

// docOutsideName says how a share file's latest version came: added or changed on the share, and nobody opened it
// since; "" otherwise.
func docOutsideName(doc *anorak_model.Doc) string {
	switch doc.Outside {
	case anorak_model.DocOutsideAdded:
		return "added"
	case anorak_model.DocOutsideChanged:
		return "changed"
	}
	return ""
}

func driveInvalid(err error) error {
	return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
}

// driveTextState is how a file's text stands, as DriveFile.Text says it.
func driveTextState(doc *anorak_model.Doc, t *anorak_model.DocText) (state, reason string, cut bool) {
	switch {
	case !text.Has(doc.MediaType):
		return "no_text", "", false
	case t == nil:
		return "pending", "", false
	}
	return string(t.State), t.Error, t.Cut
}

func driveFile(doc *anorak_model.Doc, t *anorak_model.DocText) agent.DriveFile {
	f := agent.DriveFile{Path: doc.Path().String(), MediaType: doc.MediaType, Size: doc.Size, Updated: doc.UpdatedUnix.AsTime().UTC().Format(time.RFC3339)}
	f.Text, f.Reason, f.Cut = driveTextState(doc, t)
	return f
}

func jsonLen(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}

// AgentLeaseDriveList lists a page of one of the Drive's folders, "" for the top: subfolders, then files, each by
// lowercase path, from after on, a cursor an earlier page gave; the top's first page names the outside sources the
// search covers when the runner asks (sources). With source it lists that source's pages instead.
func AgentLeaseDriveList(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string, task, source int64, sources bool, folder, after string) (*agent.DriveList, error) {
	d, drive, err := leaseDriveReader(ctx, runner, attemptID, gen, scope)
	if err != nil {
		return nil, err
	} else if task != 0 && (source != 0 || drive.Person != nil) {
		return nil, errDriveMineTask
	} else if source != 0 && !sources {
		return nil, errSourceInvalid // a runner that didn't ask for sources never gets their pages
	} else if source != 0 {
		return leaseSourceList(ctx, drive, source, folder, after)
	}
	folderPath, lower := "", ""
	if strings.Trim(folder, "/") != "" {
		p, err := docs.NormalizePath(folder)
		if err != nil {
			return nil, driveInvalid(err)
		}
		folderPath, lower = p.String(), p.Lower()
	}
	afterFolder, afterKey, ok := parseDriveListCursor(after)
	if !ok {
		return nil, errDriveCursor
	}
	var list []*anorak_model.Doc
	var listed *DriveFolderList
	if task != 0 { // a task's artifacts, by their own folders
		t, err := leaseArtifactTask(ctx, d, task)
		if err != nil {
			return nil, err
		}
		all, err := ListDocs(ctx, drive, anorak_model.ListDocsOptions{Kind: docs.KindArtifact, TaskID: t.ID})
		if err != nil {
			return nil, err
		}
		for _, doc := range all {
			if lower == "" || strings.HasPrefix(doc.LowerPath, lower+"/") {
				list = append(list, doc)
			}
		}
	} else if listed, err = ListDriveFolder(ctx, drive, folderPath); err != nil {
		return nil, agentShareErr(err)
	} else {
		list = listed.Docs
	}
	depth := util.Iif(folderPath == "", 0, strings.Count(folderPath, "/")+1)
	if len(list) > 0 && depth > 0 { // as stored, whatever case the agent asked in
		folderPath = strings.Join(strings.Split(list[0].Path().String(), "/")[:depth], "/")
	}
	folders := map[string]*agent.DriveFolder{}
	var files []*anorak_model.Doc
	for _, doc := range list {
		segments := strings.Split(doc.Path().String(), "/")[depth:]
		if len(segments) == 1 {
			files = append(files, doc)
			continue
		}
		key := strings.ToLower(segments[0])
		if folders[key] == nil {
			folders[key] = &agent.DriveFolder{Path: path.Join(folderPath, segments[0])}
		}
		folders[key].Files++
	}
	if listed != nil {
		for _, p := range listed.Folders { // the share's, empty ones too
			if name := path.Base(p); folders[strings.ToLower(name)] == nil {
				folders[strings.ToLower(name)] = &agent.DriveFolder{Path: path.Join(folderPath, name)}
			}
		}
	}
	folderKeys := slices.Sorted(maps.Keys(folders))
	slices.SortFunc(files, func(a, b *anorak_model.Doc) int { return strings.Compare(a.LowerPath, b.LowerPath) })

	page := &agent.DriveList{Folder: folderPath, Task: task, Folders: []agent.DriveFolder{}, Files: []agent.DriveFile{}, OnShare: listed != nil && listed.Share}
	if listed != nil && after == "" {
		for _, s := range listed.Skipped[:min(len(listed.Skipped), driveSkippedMax)] {
			page.Skipped = append(page.Skipped, agent.DriveSkipped{Path: s.Path, Reason: s.Reason})
		}
		page.SkippedMore = len(listed.Skipped) - len(page.Skipped)
	}
	if sources && folderPath == "" && after == "" {
		if page.Sources, err = leaseSourceEntries(ctx, drive); err != nil {
			return nil, err
		}
	}
	size, n := jsonLen(page), 0
	full := func(entry any, cursor string) bool { // room for the cursor of the entry, which may end the page
		add := jsonLen(entry) + 1
		if n >= driveListPage || n > 0 && size+add+jsonLen(cursor)+16 > driveAnswerMax {
			return true
		}
		size, n = size+add, n+1
		return false
	}
	last := ""
	for _, k := range folderKeys {
		if afterFolder && k <= afterKey || !afterFolder && afterKey != "" {
			continue
		}
		if full(folders[k], "d"+k) {
			page.Next = "d" + last
			return page, nil
		}
		page.Folders, last = append(page.Folders, *folders[k]), k
	}
	pending := files
	if !afterFolder && afterKey != "" {
		i, _ := slices.BinarySearchFunc(files, afterKey, func(doc *anorak_model.Doc, k string) int { return strings.Compare(doc.LowerPath, k) })
		for i < len(files) && files[i].LowerPath <= afterKey {
			i++
		}
		pending = files[i:]
	}
	nextFile := func() string {
		if len(page.Files) == 0 {
			return "d" + last
		}
		return "f" + strings.ToLower(page.Files[len(page.Files)-1].Path)
	}
	for start := 0; start < len(pending); start += driveListPage {
		batch := pending[start:min(start+driveListPage, len(pending))]
		ids := make([]int64, len(batch))
		for i, doc := range batch {
			ids[i] = doc.LatestRevisionID
		}
		texts, err := anorak_model.GetDocTextsByRevisionIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, doc := range batch {
			f := driveFile(doc, texts[doc.LatestRevisionID])
			if full(f, "f"+doc.LowerPath) {
				page.Next = nextFile()
				return page, nil
			}
			page.Files = append(page.Files, f)
		}
	}
	return page, nil
}

// parseDriveListCursor reads a list cursor: d<folder key> after a folder, f<lowercase path> after a file, "" at the
// start.
func parseDriveListCursor(s string) (folder bool, key string, ok bool) {
	if s == "" {
		return true, "", true
	}
	kind, key := s[0], s[1:]
	return kind == 'd', key, (kind == 'd' || kind == 'f') && utf8.ValidString(key)
}

// parseDrivePages reads N or N-M, pages counted from 1.
func parseDrivePages(s string) (from, to int, err error) {
	if s == "" {
		return 0, 0, nil
	}
	a, b, isRange := strings.Cut(s, "-")
	from, err1 := strconv.Atoi(strings.TrimSpace(a))
	to = from
	var err2 error
	if isRange {
		to, err2 = strconv.Atoi(strings.TrimSpace(b))
	}
	if err1 != nil || err2 != nil || from < 1 || to < from {
		return 0, 0, errDrivePages
	}
	return from, to, nil
}

// driveCursor is where a read goes on: a revision, a part and a byte of its text.
type driveCursor struct {
	revision   int64
	part, byte int
}

func (c driveCursor) String() string {
	return fmt.Sprintf("%d.%d.%d", c.revision, c.part, c.byte)
}

func parseDriveCursor(s string) (driveCursor, bool) {
	var c driveCursor
	if s == "" {
		return c, true
	}
	fields := strings.Split(s, ".")
	if len(fields) != 3 {
		return c, false
	}
	var err [3]error
	c.revision, err[0] = strconv.ParseInt(fields[0], 10, 64)
	c.part, err[1] = strconv.Atoi(fields[1])
	c.byte, err[2] = strconv.Atoi(fields[2])
	return c, errors.Join(err[:]...) == nil && c.revision > 0 && c.part >= 0 && c.byte >= 0
}

// AgentLeaseDriveText reads a stretch of one of the repo's Drive files' stored text, as much as fits
// agent.DriveAnswerMax, from the cursor next on, only the parts on pages when given (N or N-M). A part that doesn't fit
// is split at a character, so the next stretch goes on where this one ends, and nothing stored is skipped. A Markdown or
// text file whose text hasn't been read yet is read now. With source it reads that source's page at filePath, for a runner
// that asks for sources; for a runner that asks for past work (history), with task and no path that task's conversation
// and with issue that issue or pull request, each page a turn or a post.
func AgentLeaseDriveText(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string, task, source, issue int64, sources, history bool, filePath, pages, next string) (*agent.DriveText, error) {
	d, drive, err := leaseDriveReader(ctx, runner, attemptID, gen, scope)
	if err != nil {
		return nil, err
	} else if issue != 0 || task != 0 && filePath == "" {
		if err := leaseHistoryReadable(drive, task, source, issue, history, filePath); err != nil {
			return nil, err
		}
		return leaseHistoryText(ctx, d.repo, d.perm, task, issue, pages, next)
	} else if source != 0 && task != 0 {
		return nil, errSourceTask
	} else if source != 0 && !sources {
		return nil, errSourceInvalid
	} else if source != 0 {
		return leaseSourceText(ctx, drive, source, filePath, pages, next)
	}
	pageFrom, pageTo, err := parseDrivePages(pages)
	if err != nil {
		return nil, err
	}
	cursor, ok := parseDriveCursor(next)
	if !ok {
		return nil, errDriveCursor
	}
	doc, err := leaseDriveDoc(ctx, d, drive, task, filePath)
	if err != nil {
		return nil, err
	}
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil {
		return nil, err
	} else if rev == nil {
		return nil, errNoSuchDriveFile // deleted meanwhile
	}
	answer := &agent.DriveText{
		Path: doc.Path().String(), Task: task, MediaType: doc.MediaType, Revision: rev.ID, Parts: []agent.DriveTextPart{},
		OnShare: doc.OnShare(), Outside: docOutsideName(doc), ShareVersion: ShareVersion(doc),
	}
	if cursor.revision != 0 && cursor.revision != rev.ID {
		answer.Changed, cursor = true, driveCursor{}
	}
	t, err := anorak_model.GetDocText(ctx, rev.ID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		if t, err = readDriveTextNow(ctx, doc); errors.Is(err, errDocTextLater) {
			t = nil
		} else if err != nil {
			return nil, agentShareErr(err)
		}
	}
	answer.Text, answer.Reason, answer.Cut = driveTextState(doc, t)
	if t == nil || t.State != anorak_model.DocTextFound {
		return answer, nil
	}
	answer.Pages = t.Pages
	return answer, fillDriveText(ctx, answer, rev.ID, cursor, pageFrom, pageTo)
}

// fillDriveText adds parts from the cursor on while the answer fits agent.DriveAnswerMax, always some of the first.
func fillDriveText(ctx context.Context, answer *agent.DriveText, revisionID int64, cursor driveCursor, pageFrom, pageTo int) error {
	return fillTextParts(answer, revisionID, cursor, func(from int) ([]snippetText, error) {
		parts, err := anorak_model.ListDocTextParts(ctx, revisionID, from, pageFrom, pageTo, drivePartBatch)
		texts := make([]snippetText, len(parts))
		for i, p := range parts {
			texts[i] = snippetText{Part: p.Part, Page: p.Page, Text: p.Text}
		}
		return texts, err
	})
}

// fillTextParts is fillDriveText of the parts list gives, drivePartBatch at a time from a part on.
func fillTextParts(answer *agent.DriveText, revisionID int64, cursor driveCursor, list func(from int) ([]snippetText, error)) error {
	size := jsonLen(answer) + 64 // 64 for next
	from, first := cursor.part, true
	for {
		parts, err := list(from)
		if err != nil {
			return err
		}
		for _, p := range parts {
			s := p.Text
			if first && p.Part == cursor.part {
				if cursor.byte > len(s) || cursor.byte < len(s) && !utf8.RuneStart(s[cursor.byte]) {
					return errDriveCursor
				}
				s = s[cursor.byte:]
			}
			start := len(p.Text) - len(s)
			entry := agent.DriveTextPart{Part: p.Part, Page: p.Page, Seq: p.Seq, Text: s}
			if add := jsonLen(entry) + 1; size+add <= driveAnswerMax {
				answer.Parts, size, first = append(answer.Parts, entry), size+add, false
				continue
			}
			room := driveAnswerMax - size - 1
			k := fitDriveText(entry, room)
			if k == 0 && !first {
				answer.Next = driveCursor{revisionID, p.Part, start}.String()
				return nil
			}
			k = max(k, firstRune(s)) // the first piece always holds a character, so a read always goes on
			entry.Text, entry.Continued = s[:k], true
			answer.Parts = append(answer.Parts, entry)
			answer.Next = driveCursor{revisionID, p.Part, start + k}.String()
			return nil
		}
		if len(parts) < drivePartBatch {
			return nil
		}
		from = parts[len(parts)-1].Part + 1
	}
}

// fitDriveText is the most bytes of entry's text, ending at a character, with which entry fits room as JSON.
func fitDriveText(entry agent.DriveTextPart, room int) int {
	s := entry.Text
	lo, hi := 0, min(len(s), room) // JSON is never shorter than the text
	for lo < hi {
		mid := (lo + hi + 1) / 2
		k := mid
		for k > 0 && k < len(s) && !utf8.RuneStart(s[k]) {
			k--
		}
		entry.Text = s[:k]
		if k > lo && jsonLen(entry) <= room {
			lo = k
		} else {
			hi = mid - 1
		}
	}
	return lo
}

func firstRune(s string) int {
	_, n := utf8.DecodeRuneInString(s)
	return n
}

// OpenAgentLeaseDriveFile opens the latest revision of one of the repo's Drive files, or with task (an index) of that
// task's artifact, for the docs_fetch tool, as AgentLeaseDriveText finds it. The caller closes the object.
func OpenAgentLeaseDriveFile(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, task int64, filePath string) (*anorak_model.Doc, *anorak_model.DocRevision, storage.Object, error) {
	d, drive, err := leaseDriveReader(ctx, runner, attemptID, gen, "") // never a person's own Drive: a fetched file's later reads would show in the chat
	if err != nil {
		return nil, nil, nil, err
	}
	doc, err := leaseDriveDoc(ctx, d, drive, task, filePath)
	if err != nil {
		return nil, nil, nil, err
	}
	rev, f, err := OpenDocRevision(ctx, doc, doc.LatestRevisionID)
	if errors.Is(err, ErrDocNotExist) || errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, errNoSuchDriveFile // deleted meanwhile
	} else if err != nil {
		return nil, nil, nil, agentShareErr(err)
	}
	return doc, rev, f, nil
}

// AgentLeaseDriveStillReadable checks again, after a Drive file's bytes, that the attempt may still read the Drive, and
// with task (an index) that task's artifacts.
func AgentLeaseDriveStillReadable(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, task int64) error {
	d, _, err := leaseDriveReader(ctx, runner, attemptID, gen, "")
	if err == nil && task != 0 {
		_, err = leaseArtifactTask(ctx, d, task)
	}
	return err
}

// AgentLeaseDriveSearch searches the Drive as the Drive tab's search does, in a repo's with artifacts (a runner that
// reads them by task asks) people's tasks' artifacts too when the driver reads tasks, and with sources (a runner that
// reads them by source asks) the outside sources the search covers, or with source that one alone, from the after-th
// hit on, a cursor an earlier page gave. A library is searched live only with its source, and named as not searched
// otherwise; its cursor is the merged hits already given, from which each book's offset follows. A file that doesn't
// fit a page's answer starts the next one.
func AgentLeaseDriveSearch(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string, source int64, inKind, query string, after int, artifacts, sources, history bool) (*agent.DriveSearch, error) {
	d, drive, err := leaseDriveReader(ctx, runner, attemptID, gen, scope)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(query) == "" || len(query) > 256 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give a query of at most 256 bytes")
	}
	reader := DriveReader{Artifacts: artifacts && CanReadAgents(ctx, d.perm), Sources: sources}
	if history && drive.Person == nil {
		reader.Tasks, reader.Issues, reader.Pulls = leaseHistoryReader(ctx, d)
	}
	in := DriveIn{}
	if inKind != "" {
		if in, err = leaseDriveIn(d, drive, reader, inKind, source, history); err != nil {
			return nil, err
		}
	} else if source != 0 {
		if !sources {
			return nil, errSourceInvalid
		}
		if _, err := leaseDriveSource(ctx, drive, source); err != nil {
			return nil, err
		}
		in = DriveIn{Kind: DriveInSource, SourceID: source}
	}
	after = max(after, 0)
	res, err := searchDriveFrom(ctx, drive, reader, in, query, after)
	if errors.Is(err, ErrDocsSearchNotReady) {
		return nil, errDriveNotReady
	} else if err != nil { // a source unlinked meanwhile, or a library that didn't answer
		return nil, leaseLiveErr(err)
	}
	answer := &agent.DriveSearch{Total: res.Total, About: res.About, Files: make([]agent.DriveSearchFile, 0, len(res.Files))}
	if in.Kind == "" && sources {
		if answer.NotSearched, err = leaseLiveSources(ctx, drive); err != nil {
			return nil, err
		}
	}
	fillDriveSearch(answer, res, after)
	return answer, nil
}

// fillDriveSearch puts a search page's files in the answer, as many as fit; one that doesn't starts the next page.
func fillDriveSearch(answer *agent.DriveSearch, res *DriveSearchResult, after int) {
	if end := after + res.Hits; res.Hits > 0 && end < res.Total {
		answer.Next = end
	}
	size := jsonLen(answer) + 32 // 32 for next
	for _, f := range res.Files {
		file := agentSearchFile(f)
		for _, s := range f.Snippets {
			file.Snippets = append(file.Snippets, agent.DriveSearchSnippet{Page: s.Page, Text: driveSnippetText(s.Parts)})
		}
		for len(file.Snippets) > 0 && size+jsonLen(file)+1 > driveAnswerMax {
			file.Snippets, file.More = file.Snippets[:len(file.Snippets)-1], file.More+1
		}
		if len(answer.Files) > 0 && size+jsonLen(file)+1 > driveAnswerMax {
			answer.Next = f.Hit // the next page starts with it
			break
		}
		answer.Files, size = append(answer.Files, file), size+jsonLen(file)+1
	}
}

// driveSnippetText marks a snippet's matched words in ** for the model.
func driveSnippetText(parts []docs_indexer.SnippetPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Match {
			b.WriteString("**" + p.Text + "**")
		} else {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}
