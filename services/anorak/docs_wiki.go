// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/renderhelper"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
	repo_service "gitea.dev/services/repository"
	wiki_service "gitea.dev/services/wiki"
)

// The Drive replaces the wiki (issue 603, docs/anorak/design.md "Docs and
// artifacts"): new repos get no Wiki unit, and ConvertWikis copies a wiki's pages and files into the repo's Drive.

// dropWikiFromDefaultUnits takes the Wiki unit out of the new-repo, mirror and template defaults, unless the admin chose
// that kind's units. Forks never had it.
func dropWikiFromDefaultUnits() {
	for units, chosen := range map[*[]unit_model.Type][]string{
		&unit_model.DefaultRepoUnits:         setting.Repository.DefaultRepoUnits,
		&unit_model.DefaultMirrorRepoUnits:   setting.Repository.DefaultMirrorRepoUnits,
		&unit_model.DefaultTemplateRepoUnits: setting.Repository.DefaultTemplateRepoUnits,
	} {
		if !adminChoseUnits(chosen) {
			*units = slices.DeleteFunc(*units, func(t unit_model.Type) bool { return t == unit_model.TypeWiki })
		}
	}
}

// adminChoseUnits tells whether an admin's DEFAULT_*_REPO_UNITS replaces the built-in list, as LoadUnitConfig decides:
// only when it names a unit.
func adminChoseUnits(chosen []string) bool {
	types, _ := unit_model.FindUnitTypes(chosen...)
	return len(types) > 0
}

// WikiConvertMode is what ConvertWikis does.
type WikiConvertMode int

const (
	WikiDryRun WikiConvertMode = iota // report what a write would do
	WikiWrite
	WikiCheck // compare the Drive with what a write gives, writing nothing
)

type WikiConvertOptions struct {
	Doer  *user_model.User         // who the Drive files are written as; needs Code write on each repo
	Repos []*repo_model.Repository // nil: every repo with a wiki
	Mode  WikiConvertMode
}

// WikiConvertTotals counts every wiki tree entry once, in the state it ended in.
type WikiConvertTotals struct {
	Repos, Pages, Files, Already, Renamed, Skipped, Conflicts, Failed, Review, Unresolved, Missing int
}

// ExitCode is 1 when a write failed or the check found a file missing or changed, 2 when something was skipped, is in
// conflict or needs review, and 0 when everything is in the Drive as it should be.
func (t WikiConvertTotals) ExitCode() int {
	switch {
	case t.Failed > 0 || t.Missing > 0:
		return 1
	case t.Skipped > 0 || t.Conflicts > 0 || t.Review > 0:
		return 2
	}
	return 0
}

type wikiItemState int

const (
	wikiLands    wikiItemState = iota // written, to write, or already in the Drive
	wikiSkipped                       // can't go into the Drive
	wikiConflict                      // the Drive has something else at its path
	wikiFailed                        // its write failed
)

type wikiItem struct {
	gitPath string
	docPath string // where it goes in the Drive, "" when skipped before it got a name
	lower   string
	entry   *git.TreeEntry
	page    bool
	size    int64
	sha256  string // a file's content
	renamed string // why it has another name than the wiki's

	src, content string // a page's Markdown, before and after its links were rewritten
	edits        []linkEdit
	notes        []string
	review       []string

	state  wikiItemState
	reason string
	doc    *anorak_model.Doc // what the Drive has at docPath
	stored string            // the SHA-256 of the Drive's latest revision there
	docID  int64             // the Drive file there, and the revision stored read
	revID  int64
	update bool // the Drive has this page as a run wrote it, and nobody changed it since
	wrote  bool
	stale  bool // its last write failed, so the Drive keeps the version before
}

func (it *wikiItem) contentSHA() string {
	if !it.page {
		return it.sha256
	}
	sum := sha256.Sum256([]byte(it.content))
	return hex.EncodeToString(sum[:])
}

func (it *wikiItem) folder() string {
	if f := path.Dir(it.docPath); f != "." {
		return f
	}
	return ""
}

type wikiRepo struct {
	repo     *repo_model.Repository
	gitRepo  *git.Repository
	branch   string
	others   []string // branches the wiki never shows
	items    []*wikiItem
	byGit    map[string]*wikiItem
	byLower  map[string]*wikiItem
	wikiRC   *markup.RenderContext
	checked  []string // what the check found wrong
	existing []string // the lowercase paths of the Drive's files before the run
	record   wikiConvertRecord
	safe     bool // convert with every link to the wiki, as a page is first written
	limits   *DriveLimits
}

// driveLimits are the Drive's limits, read once per run.
func (w *wikiRepo) driveLimits(ctx context.Context) (DriveLimits, error) {
	if w.limits == nil {
		l, err := GetDriveLimits(ctx, RepoDrive(w.repo), docs.KindDoc)
		if err != nil {
			return l, err
		}
		w.limits = &l
	}
	return *w.limits, nil
}

// lands tells whether links to it go to the Drive.
func (w *wikiRepo) lands(it *wikiItem) bool {
	return !w.safe && it.state == wikiLands
}

// wikiConvertRecord is kept in app_state per repo, so a run again changes only what a run wrote.
type wikiConvertRecord struct {
	Docs map[int64]int64 `json:"docs"` // doc ID: the revision a run wrote last
}

func wikiConvertRecordKey(repoID int64) string {
	return fmt.Sprintf("anorak-wiki-convert-%d", repoID)
}

func (w *wikiRepo) loadRecord(ctx context.Context) error {
	content, err := system_model.GetAppStateContent(ctx, wikiConvertRecordKey(w.repo.ID))
	if err == nil && content != "" {
		err = json.Unmarshal([]byte(content), &w.record)
	}
	if w.record.Docs == nil {
		w.record.Docs = map[int64]int64{}
	}
	return err
}

// ours tells whether the Drive's latest revision at its path is one a run wrote.
func (w *wikiRepo) ours(it *wikiItem) bool {
	return it.docID != 0 && w.record.Docs[it.docID] == it.revID
}

// ConvertWikis copies wikis into their repos' Drives: every page as a Markdown file named by its title, with its links
// pointed at the Drive, and every other file at its own path. It never changes the wiki, or a Drive file a run didn't write,
// and prints a report per repo. Writes need no other writer in the repos' Drives: see the command's --server-stopped.
func ConvertWikis(ctx context.Context, opts WikiConvertOptions, out io.Writer) (WikiConvertTotals, error) {
	var totals WikiConvertTotals
	repos := opts.Repos
	if repos == nil {
		var err error
		if repos, err = listWikiRepos(ctx); err != nil {
			return totals, err
		}
	}
	slices.SortFunc(repos, func(a, b *repo_model.Repository) int {
		return strings.Compare(strings.ToLower(a.FullName()), strings.ToLower(b.FullName()))
	})
	var convert []*repo_model.Repository
	excluded := false
	exclude := func(repo *repo_model.Repository, why string, skip bool) {
		if !excluded {
			_, _ = fmt.Fprintln(out, "Not converted:")
			excluded = true
		}
		_, _ = fmt.Fprintf(out, "  %-24s %s\n", repo.FullName(), why)
		if skip {
			totals.Skipped++
		}
	}
	for _, repo := range repos {
		switch {
		case !repo_service.HasWiki(ctx, repo):
			exclude(repo, "no wiki pages", false)
		case repo.IsMirror:
			exclude(repo, "mirror: its wiki keeps syncing from the remote, so it stays in the wiki", true)
		case repo.IsArchived && opts.Mode != WikiCheck:
			exclude(repo, "archived: unarchive it and run again", true)
		case opts.Mode != WikiCheck:
			perm, err := access_model.GetDoerRepoPermission(ctx, repo, opts.Doer)
			if err != nil {
				return totals, err
			}
			if !CanWriteDocs(perm, repo) {
				exclude(repo, opts.Doer.Name+" can't write this repository's Drive (needs Code write)", true)
				continue
			}
			convert = append(convert, repo)
		default:
			convert = append(convert, repo)
		}
	}
	for _, repo := range convert {
		totals.Repos++
		if err := convertWikiRepo(ctx, repo, opts, out, &totals); err != nil {
			if ctx.Err() != nil {
				return totals, err
			}
			_, _ = fmt.Fprintf(out, "%s  failed: %v\n", repo.FullName(), err)
			totals.Failed++
		}
	}
	verb := map[WikiConvertMode]string{WikiDryRun: "to convert", WikiWrite: "converted", WikiCheck: "checked"}[opts.Mode]
	_, _ = fmt.Fprintf(out, "totals: %d repos, %d pages %s, %d files, %d already there, %d renamed, %d skipped, %d conflicts, %d failed, %d need review, %d unresolved links",
		totals.Repos, totals.Pages, verb, totals.Files, totals.Already, totals.Renamed, totals.Skipped, totals.Conflicts, totals.Failed, totals.Review, totals.Unresolved)
	if opts.Mode == WikiCheck {
		_, _ = fmt.Fprintf(out, ", %d missing or changed", totals.Missing)
	}
	_, _ = fmt.Fprintln(out)
	if opts.Mode == WikiDryRun {
		_, _ = fmt.Fprintln(out, "Dry run: nothing was written. Run again with --write to convert.")
	}
	return totals, nil
}

// listWikiRepos lists every repo with a wiki repository or the Wiki unit.
func listWikiRepos(ctx context.Context) ([]*repo_model.Repository, error) {
	var repos []*repo_model.Repository
	err := db.Iterate(ctx, nil, func(ctx context.Context, repo *repo_model.Repository) error {
		if repo_service.HasWiki(ctx, repo) || repo.UnitEnabled(ctx, unit_model.TypeWiki) {
			repos = append(repos, repo)
		}
		return nil
	})
	return repos, err
}

func convertWikiRepo(ctx context.Context, repo *repo_model.Repository, opts WikiConvertOptions, out io.Writer, totals *WikiConvertTotals) error {
	w, err := loadWikiRepo(ctx, repo)
	if err != nil {
		return err
	}
	defer w.gitRepo.Close()
	if err := w.place(ctx); err != nil {
		return err
	}
	w.settle(ctx)
	if opts.Mode == WikiWrite {
		if err := w.write(ctx, opts.Doer); err != nil {
			return err
		}
	}
	for _, it := range w.items {
		if it.page && it.state == wikiLands && !it.stale {
			w.verify(ctx, it)
		}
	}
	if opts.Mode != WikiDryRun {
		if err := w.check(ctx, opts.Mode); err != nil {
			return err
		}
	}
	w.report(ctx, out, opts.Mode, totals)
	return nil
}

// loadWikiRepo reads the tree of the wiki's default branch, as the wiki shows it, and never changes the repo.
func loadWikiRepo(ctx context.Context, repo *repo_model.Repository) (*wikiRepo, error) {
	gitRepo, err := git.OpenRepository(ctx, repo.WikiStorageRepo())
	if err != nil {
		return nil, err
	}
	w := &wikiRepo{repo: repo, gitRepo: gitRepo, branch: repo.DefaultWikiBranch, byGit: map[string]*wikiItem{}, byLower: map[string]*wikiItem{}}
	commit, err := gitRepo.GetBranchCommit(ctx, w.branch)
	if git.IsErrNotExist(err) {
		if w.branch, err = git.GetDefaultBranch(ctx, repo.WikiStorageRepo()); err == nil {
			commit, err = gitRepo.GetBranchCommit(ctx, w.branch)
		}
	}
	if err == nil {
		var branches []string
		branches, _, err = gitRepo.GetBranchNames(ctx, 0, 0)
		w.others = slices.DeleteFunc(branches, func(b string) bool { return b == w.branch })
	}
	var entries git.Entries
	if err == nil {
		entries, err = commit.Tree().ListEntriesRecursiveWithSize(ctx, gitRepo)
	}
	if err != nil {
		gitRepo.Close()
		return nil, fmt.Errorf("read the wiki: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		it := &wikiItem{gitPath: e.Name(), entry: e, page: strings.HasSuffix(e.Name(), ".md")}
		if !e.IsSubModule() {
			it.size = e.GetSize(ctx, gitRepo)
		}
		switch {
		case e.IsLink():
			it.state, it.reason = wikiSkipped, "a symlink"
		case e.IsSubModule():
			it.state, it.reason = wikiSkipped, "a submodule"
		}
		w.items = append(w.items, it)
		w.byGit[it.gitPath] = it
	}
	slices.SortFunc(w.items, func(a, b *wikiItem) int { return strings.Compare(a.gitPath, b.gitPath) })
	w.wikiRC = renderhelper.NewRenderContextRepoWiki(ctx, repo)
	return w, nil
}

// place names every entry in the Drive, so a run again gives the same names, and decides what can go there: the type, size and text rules of the Drive, the files already there, and the room left.
func (w *wikiRepo) place(ctx context.Context) error {
	if err := w.loadRecord(ctx); err != nil {
		return err
	}
	w.name()
	for _, it := range w.items {
		if it.state == wikiLands {
			if err := w.readItem(ctx, it); err != nil {
				return err
			}
		}
	}

	existing, err := ListDocs(ctx, RepoDrive(w.repo), anorak_model.ListDocsOptions{Kind: docs.KindDoc})
	if err != nil {
		return err
	}
	byLower := make(map[string]*anorak_model.Doc, len(existing))
	for _, d := range existing {
		byLower[d.LowerPath] = d
		w.existing = append(w.existing, d.LowerPath)
	}
	existingFolders := wikiFolders(slices.Collect(maps.Keys(byLower)))
	for _, it := range w.items {
		if it.state != wikiLands {
			continue
		}
		if it.doc = byLower[it.lower]; it.doc != nil {
			it.docID, it.revID = it.doc.ID, it.doc.LatestRevisionID
			rev, err := anorak_model.GetDocRevision(ctx, it.doc.ID, it.doc.LatestRevisionID)
			if err != nil {
				return err
			}
			if rev != nil {
				it.stored = rev.SHA256
			}
			continue
		}
		if existingFolders.Contains(it.lower) {
			it.state, it.reason = wikiConflict, "the Drive has a folder "+it.docPath
			continue
		}
		for i := range len(it.lower) {
			if it.lower[i] == '/' && byLower[it.lower[:i]] != nil {
				it.state, it.reason = wikiConflict, "the Drive has a file "+byLower[it.lower[:i]].Path().String()
				break
			}
		}
	}

	limits, err := w.driveLimits(ctx)
	if err != nil {
		return err
	}
	limit := limits.Space
	if limit < 0 {
		return nil
	}
	used, err := anorak_model.SumDocRevisionSizes(ctx, anorak_model.RepoDocScope(w.repo.ID), docs.KindDoc)
	if err != nil {
		return err
	}
	order := slices.Clone(w.items)
	slices.SortStableFunc(order, func(a, b *wikiItem) int { // pages first, the content that matters, then the smallest files
		if a.page != b.page {
			return util.Iif(a.page, -1, 1)
		}
		return cmp.Compare(util.Iif(a.page, 0, a.size), util.Iif(b.page, 0, b.size))
	})
	for _, it := range order {
		if it.state != wikiLands || it.doc != nil {
			continue
		}
		if used+it.size > limit {
			it.state, it.reason = wikiSkipped, "no room left in the repository's Drive, which holds "+util.FormatByteSize(limit)
			continue
		}
		used += it.size
	}
	return nil
}

// name gives every entry its Drive path from the wiki tree alone: the first in git's order keeps a name, whatever its
// case, the others get a number, and an entry whose path is another's folder is skipped.
func (w *wikiRepo) name() {
	for _, it := range w.items {
		if it.state != wikiLands {
			continue
		}
		name := it.gitPath
		if it.page {
			name = wikiDocPath(it.gitPath)
		}
		p, err := docs.NormalizePath(name)
		if err != nil {
			it.state, it.reason = wikiSkipped, err.Error()
			continue
		}
		it.docPath = p.String()
		if first := w.byLower[p.Lower()]; first != nil { // the first in git's order keeps the name
			it.renamed = "the same name as " + first.docPath + ", whatever the case"
			for n := 2; w.byLower[strings.ToLower(it.docPath)] != nil; n++ {
				it.docPath = numberedPath(p.String(), n)
			}
		}
		it.lower = strings.ToLower(it.docPath)
		w.byLower[it.lower] = it
	}
	folders := wikiFolders(slices.Collect(maps.Keys(w.byLower)))
	for _, it := range w.items {
		if it.state == wikiLands && folders.Contains(it.lower) {
			it.state, it.reason = wikiSkipped, "a folder has the same name"
		}
	}
}

// wikiFolders are the folders of lowercase paths.
func wikiFolders(paths []string) container.Set[string] {
	folders := container.Set[string]{}
	for _, p := range paths {
		for i := range len(p) {
			if p[i] == '/' {
				folders.Add(p[:i])
			}
		}
	}
	return folders
}

// wikiMaxPageSize bounds a page, whose whole text the import keeps until it lands.
const wikiMaxPageSize = 100 * 1024 * 1024

// readItem reads a page, or hashes a file, and checks it with the Drive's own rules.
func (w *wikiRepo) readItem(ctx context.Context, it *wikiItem) error {
	limits, err := w.driveLimits(ctx)
	if err != nil {
		return err
	}
	if it.size > limits.File {
		it.state, it.reason = wikiSkipped, "larger than "+util.FormatByteSize(limits.File)+", the Drive's limit per file"
		return nil
	} else if it.page && it.size > wikiMaxPageSize {
		it.state, it.reason = wikiSkipped, "a page larger than 100 MiB"
		return nil
	}
	r, err := it.entry.Blob(w.gitRepo).DataAsync(ctx)
	if err != nil {
		return err
	}
	defer r.Close()
	var content bytes.Buffer
	head := make([]byte, typesniffer.SniffContentSize)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	head = head[:n]
	detector, err := docs.NewDetector(docs.KindDoc, path.Base(it.docPath), head, setting.AnorakDocs.AllowedTypes)
	if err != nil {
		it.state, it.reason = wikiSkipped, err.Error()
		return nil
	}
	hash := sha256.New()
	sinks := []io.Writer{hash, detector}
	if it.page {
		sinks = append(sinks, &content)
	}
	if _, err := io.Copy(io.MultiWriter(sinks...), io.MultiReader(bytes.NewReader(head), r)); err != nil {
		return err
	}
	it.sha256 = hex.EncodeToString(hash.Sum(nil))
	it.src = content.String()
	if _, err := detector.Result(); err != nil {
		it.state, it.reason = wikiSkipped, err.Error()
	}
	return nil
}

// settle converts the pages against what will be in the Drive, until that stops changing: a path the Drive holds with
// other content is a conflict, unless it's a page a run wrote and nobody changed since, which is updated. A conflict
// takes the item out and turns the links to it to the wiki. Items only ever leave, so it ends.
func (w *wikiRepo) settle(ctx context.Context) {
	for {
		w.convertPages(ctx)
		changed := false
		for _, it := range w.items {
			it.update = false
			if it.state != wikiLands || it.doc == nil || it.stored == it.contentSHA() {
				continue
			}
			if it.update = it.page && w.ours(it); !it.update {
				it.state, it.reason = wikiConflict, "the Drive has a different "+it.doc.Path().String()+"; left as it is"
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

func (w *wikiRepo) convertPages(ctx context.Context) {
	for _, it := range w.items {
		if it.page && it.state == wikiLands {
			it.content, it.edits, it.notes = w.convertPage(ctx, it)
		}
	}
}

func (w *wikiRepo) convertPage(ctx context.Context, it *wikiItem) (content string, edits []linkEdit, notes []string) {
	for _, ref := range scanWikiLinks(it.src) {
		old := it.src[ref.start:ref.end]
		replacement, note, repair := w.rewriteLink(ctx, ref, it.folder())
		if note != "" {
			notes = append(notes, note)
		}
		if replacement != "" && replacement != old {
			edits = append(edits, linkEdit{start: ref.start, end: ref.end, old: old, new: replacement, repair: repair})
		}
	}
	return applyEdits(it.src, edits), edits, notes
}

// rewriteLink answers what a link becomes in the Drive, "" to leave it, a note for the report, and for a link broken in
// the wiki that it repairs, the entry it opens now.
func (w *wikiRepo) rewriteLink(ctx context.Context, ref wikiLinkRef, folder string) (string, string, string) {
	if ref.kind != wikiShortLink {
		dest := markdownDestination(ref.dest)
		media := ref.kind == wikiInlineImage
		target, frag, inWiki := w.wikiItemAt(w.wikiHref(dest, media))
		switch {
		case !inWiki:
			return "", "", ""
		case target == nil:
			return "", "unresolved: " + ref.dest, ""
		case w.driveOpens(ctx, folder, dest, media, target, frag):
			return "", "", ""
		}
		dest, note := w.destFor(target, frag, folder)
		return dest, note, ""
	}
	raw := ref.content
	p, ok := parseWikiShortLink(ref.content, ref.tail)
	if !ok || p.hasScheme {
		return "", "", "" // the Drive renders these as the wiki did
	}
	href := wikiShortLinkHref(p.link, p.image)
	target, frag, _ := w.wikiItemAt(w.wikiHref(href, p.image))
	note := ""
	if target == nil && !p.image {
		if len(p.plain) == 2 && !strings.Contains(p.plain[0], "/") { // [[Page|text]], MediaWiki's order
			if t, f, _ := w.wikiItemAt(w.wikiHref(wikiShortLinkHref(strings.TrimSpace(p.plain[0]), false), false)); t != nil {
				target, frag, note = t, f, "repaired: [["+raw+"]] in MediaWiki's order, linked to "+t.docPath
			}
		}
		if page, anchor, ok := strings.Cut(p.link, "#"); target == nil && ok && !strings.Contains(p.link, "/") {
			if t, _, _ := w.wikiItemAt(w.wikiHref(wikiShortLinkHref(page, false), false)); t != nil {
				target, frag, note = t, anchor, "repaired: [["+raw+"]] as a link to a section of "+t.docPath
			}
		}
	}
	if target == nil {
		return "", "unresolved: [[" + raw + "]]", ""
	}
	if note == "" && w.driveOpens(ctx, folder, href, p.image, target, frag) {
		return "", "", ""
	}
	dest, destNote := w.destFor(target, frag, folder)
	return shortLinkMarkdown(p, dest), cmp.Or(note, destNote), util.Iif(note != "", wikiEntryKey(target, frag), "")
}

func wikiEntryKey(target *wikiItem, frag string) string {
	return target.gitPath + util.Iif(frag != "", "#"+frag, "")
}

// destFor is a link to target from a doc in folder: the Drive file, or the wiki while the item isn't in the Drive.
func (w *wikiRepo) destFor(target *wikiItem, frag, folder string) (string, string) {
	dest, note := driveRelLink(folder, target.docPath), ""
	if !w.lands(target) {
		dest, note = w.wikiURL(target), "points at the wiki: "+target.gitPath
	}
	if frag != "" {
		dest += "#" + frag
	}
	return dest, note
}

// wikiURL opens it in the wiki: a page on its page, when the wiki finds it by that, else the raw file.
func (w *wikiRepo) wikiURL(it *wikiItem) string {
	if wp, err := wiki_service.GitPathToWebPath(it.gitPath); err == nil && it.page {
		u := w.repo.HTMLURL() + "/wiki/" + wiki_service.WebPathToURLPath(wp)
		if found, _, _ := w.wikiItemAt(u); found == it {
			return u
		}
	}
	return w.repo.HTMLURL() + "/wiki/raw/" + util.PathEscapeSegments(it.gitPath)
}

func (w *wikiRepo) wikiHref(dest string, media bool) string {
	if dest == "" || strings.HasPrefix(dest, "#") {
		return dest // an anchor on the page itself
	}
	return w.wikiRC.RenderHelper.ResolveLink(dest, util.Iif(media, markup.LinkTypeMedia, markup.LinkTypeDefault))
}

// driveOpens tells whether dest, as written, opens target in the Drive already, from a doc in folder.
func (w *wikiRepo) driveOpens(ctx context.Context, folder, dest string, media bool, target *wikiItem, frag string) bool {
	if !w.lands(target) {
		return false
	}
	rc := renderhelper.NewRenderContextRepoDocs(ctx, w.repo, folder)
	got, gotFrag, _ := w.driveItemAt(rc.RenderHelper.ResolveLink(dest, util.Iif(media, markup.LinkTypeMedia, markup.LinkTypeDefault)))
	return got == target && gotFrag == frag
}

// splitRepoHref cuts href, a link as rendered, into the path after this repo's area ("wiki" or "drive") and the
// fragment, or answers false when it leads elsewhere.
func (w *wikiRepo) splitRepoHref(href, area string) (rest, frag string, ok bool) {
	if after, isApp := strings.CutPrefix(href, setting.AppURL); isApp {
		href = setting.AppSubURL + "/" + after
	}
	href, ok = strings.CutPrefix(href, setting.AppSubURL+"/")
	if !ok {
		return "", "", false
	}
	href, frag, _ = strings.Cut(href, "#")
	href, _, _ = strings.Cut(href, "?")
	prefix := w.repo.OwnerName + "/" + w.repo.Name + "/" + area
	if len(href) < len(prefix) || !strings.EqualFold(href[:len(prefix)], prefix) || len(href) > len(prefix) && href[len(prefix)] != '/' {
		return "", "", false
	}
	if f, err := url.PathUnescape(frag); err == nil {
		frag = f
	}
	return strings.TrimPrefix(href[len(prefix):], "/"), frag, true
}

// wikiItemAt is the wiki entry a rendered link opens, found as the wiki's page and raw views do; inWiki is false for a
// link out of this repo's wiki.
func (w *wikiRepo) wikiItemAt(href string) (it *wikiItem, frag string, inWiki bool) {
	rest, frag, ok := w.splitRepoHref(href, "wiki")
	if !ok {
		return nil, "", false
	}
	if after, isRaw := strings.CutPrefix(rest, "raw/"); isRaw {
		rest = after
	} else if rest == "" {
		rest = "Home"
	}
	gitPath := wiki_service.WebPathToGitPath(wiki_service.WebPathFromRequest(rest))
	for _, target := range []string{gitPath, strings.TrimSuffix(gitPath, ".md")} {
		if it = w.byGit[target]; it != nil {
			return it, frag, true
		}
		if unescaped, err := url.QueryUnescape(target); err == nil {
			if it = w.byGit[unescaped]; it != nil {
				return it, frag, true
			}
		}
	}
	return nil, frag, true
}

// driveAt is the lowercase Drive path a rendered link opens, "" for one it can't name; inDrive is false for a link out
// of this repo's Drive.
func (w *wikiRepo) driveAt(href string) (lower, frag string, inDrive bool) {
	rest, frag, ok := w.splitRepoHref(href, "drive")
	if !ok {
		return "", "", false
	}
	if unescaped, err := url.PathUnescape(rest); err == nil {
		rest = unescaped
	}
	if p, err := docs.NormalizePath(rest); err == nil {
		lower = p.Lower()
	}
	return lower, frag, true
}

// driveItemAt is the entry whose Drive file a rendered link opens; inDrive is false for a link out of this repo's Drive.
func (w *wikiRepo) driveItemAt(href string) (it *wikiItem, frag string, inDrive bool) {
	lower, frag, inDrive := w.driveAt(href)
	return w.byLower[lower], frag, inDrive
}

// driveHolds is every lowercase path the Drive will open something at: its files and folders.
func (w *wikiRepo) driveHolds() container.Set[string] {
	paths := slices.Clone(w.existing)
	for _, it := range w.items {
		if it.state == wikiLands {
			paths = append(paths, it.lower)
		}
	}
	holds := wikiFolders(paths)
	holds.AddMultiple(paths...)
	return holds
}

// verify renders the page as the wiki does and as the Drive will, and compares what a reader gets: the same text, and
// every link and image, in order, opening the same: the same entry, in the Drive or in the wiki for an entry that isn't,
// the same address for a link out of the wiki, and nothing in the Drive for a link the wiki couldn't open. A page that
// differs is still written, and named for review.
func (w *wikiRepo) verify(ctx context.Context, it *wikiItem) {
	it.review = nil
	wiki := readRendered(renderWikiMarkdown(renderhelper.NewRenderContextRepoWiki(ctx, w.repo), it.src))
	drive := readRendered(renderWikiMarkdown(renderhelper.NewRenderContextRepoDocs(ctx, w.repo, it.folder()), it.content))
	if wiki.text != drive.text {
		it.review = append(it.review, "its text reads differently in the Drive")
	}
	if len(wiki.links) != len(drive.links) {
		it.review = append(it.review, fmt.Sprintf("the wiki shows %d links, the Drive %d", len(wiki.links), len(drive.links)))
		return
	}
	holds := w.driveHolds()
	entry := func(area string, target *wikiItem, frag string) string {
		return area + " " + wikiEntryKey(target, frag)
	}
	repairs := map[string]int{}
	for _, e := range it.edits {
		if e.repair != "" {
			repairs[e.repair]++
		}
	}
	for i, want := range wiki.links {
		if target, frag, inWiki := w.wikiItemAt(want); inWiki {
			want = "nothing"
			if target != nil {
				want = entry(util.Iif(target.state == wikiLands, "the Drive's", "the wiki's"), target, frag)
			}
		}
		got, repaired := drive.links[i], ""
		if lower, frag, inDrive := w.driveAt(got); inDrive {
			switch target := w.byLower[lower]; {
			case target != nil && target.state == wikiLands:
				got, repaired = entry("the Drive's", target, frag), wikiEntryKey(target, frag)
			case lower == "" || holds.Contains(lower):
				got = "something else in the Drive (" + got + ")"
			default:
				got = "nothing"
			}
		} else if target, frag, inWiki := w.wikiItemAt(got); inWiki {
			got = "nothing"
			if target != nil {
				got, repaired = entry("the wiki's", target, frag), wikiEntryKey(target, frag)
			}
		}
		if want == "nothing" && repairs[repaired] > 0 { // broken in the wiki, and the report names the repair
			repairs[repaired]--
			continue
		}
		if got != want {
			it.review = append(it.review, fmt.Sprintf("link %d opens %s instead of %s", i+1, got, want))
		}
	}
}

func renderWikiMarkdown(rc *markup.RenderContext, src string) string {
	var b strings.Builder
	if err := markdown.Render(rc, strings.NewReader(src), &b); err != nil {
		return ""
	}
	return b.String()
}

// write puts the files in the Drive first, then every new page with its links to the wiki, and only then turns the
// pages' links to what landed into links to the Drive, so a page never links to a Drive file that isn't there. Each
// write goes into the run's record right after it, so a run again knows what it may update.
func (w *wikiRepo) write(ctx context.Context, doer *user_model.User) error {
	writer := DocWriter{Doer: doer}
	// put answers false with the reason in it.reason when the write failed, and an error to stop the run
	put := func(it *wikiItem, content io.Reader, size int64) (bool, error) {
		// a file there changes only from the revision this run read or wrote
		opts := PutDocOptions{Path: it.docPath, Content: content, Size: size, CreateOnly: it.docID == 0, DocID: it.docID, BaseRevisionID: it.revID}
		_, rev, err := putWikiDoc(ctx, RepoDrive(w.repo), writer, opts)
		if ctx.Err() != nil {
			return false, ctx.Err()
		} else if err != nil {
			it.reason = err.Error()
			return false, nil
		}
		it.wrote, it.stored, it.docID, it.revID = true, rev.SHA256, rev.DocID, rev.ID
		w.record.Docs[rev.DocID] = rev.ID
		record, err := json.Marshal(w.record)
		if err == nil {
			err = system_model.SaveAppStateContent(ctx, wikiConvertRecordKey(w.repo.ID), string(record))
		}
		return true, err
	}

	files := slices.DeleteFunc(slices.Clone(w.items), func(it *wikiItem) bool { return it.page || it.state != wikiLands || it.doc != nil })
	slices.SortStableFunc(files, func(a, b *wikiItem) int { return cmp.Compare(a.size, b.size) })
	for _, it := range files {
		r, err := it.entry.Blob(w.gitRepo).DataAsync(ctx)
		if err != nil {
			return err
		}
		ok, err := put(it, r, it.size)
		r.Close()
		if err != nil {
			return err
		} else if !ok {
			it.state = wikiFailed
		}
	}

	first := map[*wikiItem]string{}
	w.safe = true
	for _, it := range w.items {
		if it.page && it.state == wikiLands && it.doc == nil {
			first[it], _, _ = w.convertPage(ctx, it)
		}
	}
	w.safe = false
	for _, it := range w.items {
		content, isNew := first[it]
		if !isNew {
			continue
		}
		if ok, err := put(it, strings.NewReader(content), int64(len(content))); err != nil {
			return err
		} else if !ok {
			it.state = wikiFailed
		}
	}

	w.convertPages(ctx)
	for _, it := range w.items {
		if !it.page || it.state != wikiLands || !w.ours(it) || it.stored == it.contentSHA() {
			continue
		}
		if ok, err := put(it, strings.NewReader(it.content), int64(len(it.content))); err != nil {
			return err
		} else if !ok {
			it.stale, it.reason = true, util.Iif(it.wrote, "its links still open the wiki: ", "not updated: ")+it.reason
		}
	}
	return nil
}

var putWikiDoc = PutDoc

// check reads back what the Drive holds for every entry that should be there: the same bytes, and for a page bytes that
// differ from the wiki's only by the recorded link edits. In a check, a conflict is a difference too.
func (w *wikiRepo) check(ctx context.Context, mode WikiConvertMode) error {
	for _, it := range w.items {
		if it.state == wikiConflict && mode == WikiCheck {
			w.checked = append(w.checked, it.docPath+" isn't the wiki's: "+it.reason)
		}
		if it.state != wikiLands || it.stale {
			continue
		}
		doc, err := GetDocByPath(ctx, RepoDrive(w.repo), docs.KindDoc, 0, it.docPath)
		if errors.Is(err, ErrDocNotExist) {
			w.checked = append(w.checked, it.docPath+" is missing")
			continue
		} else if err != nil {
			return err
		}
		rev, f, err := OpenDocRevision(ctx, doc, doc.LatestRevisionID)
		if err != nil {
			return err
		}
		if rev.SHA256 != it.contentSHA() { // before reading: a file put there since may be far larger than a page
			f.Close()
			w.checked = append(w.checked, doc.Path().String()+" differs from the wiki's")
			continue
		}
		hash, content := sha256.New(), &bytes.Buffer{}
		_, err = io.Copy(io.MultiWriter(hash, util.Iif[io.Writer](it.page, content, io.Discard)), f)
		f.Close()
		if err != nil {
			return err
		}
		if sum := hex.EncodeToString(hash.Sum(nil)); sum != rev.SHA256 || sum != it.contentSHA() {
			w.checked = append(w.checked, doc.Path().String()+" differs from the wiki's")
			continue
		}
		if it.page {
			if src, ok := undoEdits(content.String(), it.edits); !ok || src != it.src {
				w.checked = append(w.checked, doc.Path().String()+" differs from the wiki's by more than its links")
			}
		}
	}
	return nil
}

func (w *wikiRepo) report(ctx context.Context, out io.Writer, mode WikiConvertMode, totals *WikiConvertTotals) {
	pages, files := 0, 0
	for _, it := range w.items {
		pages, files = pages+util.Iif(it.page, 1, 0), files+util.Iif(it.page, 0, 1)
	}
	_, _ = fmt.Fprintf(out, "%s  wiki %s, branch %s: %d pages, %d files\n", w.repo.FullName(),
		util.Iif(w.repo.UnitEnabled(ctx, unit_model.TypeWiki), "on", "off"), w.branch, pages, files)
	if len(w.others) > 0 {
		_, _ = fmt.Fprintf(out, "  other branches, not converted: %s\n", strings.Join(w.others, ", "))
	}
	items := slices.Clone(w.items)
	slices.SortStableFunc(items, func(a, b *wikiItem) int {
		return strings.Compare(cmp.Or(a.docPath, a.gitPath), cmp.Or(b.docPath, b.gitPath))
	})
	line := func(status, p, detail string) {
		_, _ = fmt.Fprintf(out, "  %-14s %s%s\n", status, p, detail)
	}
	for _, it := range items {
		var detail []string
		if it.docPath != "" && it.docPath != it.gitPath {
			detail = append(detail, "from "+it.gitPath)
		}
		if it.renamed != "" {
			detail = append(detail, "renamed: "+it.renamed)
			totals.Renamed++
		}
		var status string
		switch {
		case it.state == wikiSkipped:
			status, detail = "skipped", append(detail, it.reason, w.wikiURL(it))
			totals.Skipped++
		case it.state == wikiConflict:
			status, detail = "conflict", append(detail, it.reason)
			totals.Conflicts++
		case it.state == wikiFailed || it.stale:
			status, detail = "failed", append(detail, it.reason)
			totals.Failed++
		case it.doc != nil && !it.wrote && !it.update:
			status = util.Iif(mode == WikiCheck, "ok", "already there")
			totals.Already++
		case it.update && !it.wrote:
			status = util.Iif(mode == WikiCheck, "outdated", "would update") // the check below counts it in a check
			totals.Pages++
		case it.update:
			status = "updated"
			totals.Pages++
		case mode == WikiCheck:
			status = "missing" // the check below counts it
		case it.page:
			status = util.Iif(mode == WikiDryRun, "would convert", "converted")
			totals.Pages++
		default:
			status = util.Iif(mode == WikiDryRun, "would copy", "copied")
			totals.Files++
		}
		if n := len(it.edits); n > 0 {
			detail = append(detail, fmt.Sprintf("links: %d rewritten", n))
		}
		line(status, cmp.Or(it.docPath, it.gitPath), util.Iif(len(detail) > 0, "  "+strings.Join(detail, "; "), ""))
		for _, note := range it.notes {
			line("", "  "+note, "")
			if strings.HasPrefix(note, "unresolved") {
				totals.Unresolved++
			}
		}
		if len(it.review) > 0 {
			line("needs review", it.docPath, "  "+strings.Join(it.review, "; "))
			totals.Review++
		}
	}
	if mode == WikiDryRun {
		return
	}
	if len(w.checked) == 0 {
		line("check", "ok:", fmt.Sprintf(" every file the wiki gave matches the Drive (%d)", countLanding(w.items)))
		return
	}
	for _, c := range w.checked {
		line("check failed", c, "")
		totals.Missing++
	}
}

func countLanding(items []*wikiItem) int {
	n := 0
	for _, it := range items {
		n += util.Iif(it.state == wikiLands, 1, 0)
	}
	return n
}
