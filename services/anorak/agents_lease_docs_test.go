// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/docs/text"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentLeaseDrive: an attempt lists, reads and searches its repo's Drive as its turn's driver, and searches, reads
// and fetches people's tasks' artifacts by their task, never a node task's, every answer within agent.DriveAnswerMax as JSON; a read goes on where the last ended, also inside a part and with a
// pages filter, starts over on a newer revision, and reads a Markdown file's text once when nobody has yet; only
// planning and build turns on a live lease read it.
func TestAgentLeaseDrive(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	d := &docsFixture{t: t, ctx: f.ctx, repo: f.repo, owner: DocWriter{Doer: f.user}}
	put := func(path, content string) *anorak_model.Doc {
		doc, _, err := d.put(d.owner, path, content)
		require.NoError(t, err)
		return doc
	}
	var guide strings.Builder // five stored parts of about 32 KiB, each line ending in its number
	for i := 0; guide.Len() < 150*1024; i++ {
		guide.WriteString(strings.Repeat("rollback steps <b> ", 5) + string(rune('a'+i%26)) + "\n")
	}
	put("guides/release.md", guide.String())
	put("guides/old/notes.txt", "old notes")
	put("logo.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	pdf := put("manual.pdf", "%PDF-1.4\n%nothing here\n")
	require.Equal(t, "application/pdf", pdf.MediaType)
	bigPage := strings.Repeat("étape ", 20*1024) // 140 KiB, over an answer
	require.NoError(t, anorak_model.SaveDocText(f.ctx, &anorak_model.DocText{RevisionID: pdf.LatestRevisionID, RepoID: f.repo.ID, DocID: pdf.ID, State: anorak_model.DocTextFound, Pages: 3, Extractor: text.Version, MaxText: setting.AnorakDocs.MaxTextSize},
		[]*anorak_model.DocTextPart{{Page: 1, Text: "Contents"}, {Page: 2, Text: bigPage}, {Page: 3, Text: "Index"}}))
	published := d.task(f.repo.ID)
	_, _, err := d.put(published, "report.md", "an artifact")
	require.NoError(t, err)
	node := d.task(f.repo.ID)
	node.Task.NodeRunID = 7
	_, err = db.GetEngine(f.ctx).ID(node.Task.ID).Cols("node_run_id").Update(node.Task)
	require.NoError(t, err)
	_, _, err = d.put(node, "node.md", "an artifact of a pipeline")
	require.NoError(t, err)

	runner := fixtureRunner(t, f)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.True(t, lease.DocsTools)
	assert.True(t, lease.DocsArtifacts)
	fits := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(b), driveAnswerMax)
	}

	t.Run("list", func(t *testing.T) {
		top, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, "", "")
		require.NoError(t, err)
		assert.Equal(t, []agent.DriveFolder{{Path: "guides", Files: 2}}, top.Folders)
		require.Len(t, top.Files, 2, "the artifact isn't listed")
		assert.Equal(t, "logo.png", top.Files[0].Path)
		assert.Equal(t, "no_text", top.Files[0].Text)
		assert.Equal(t, "text", top.Files[1].Text)
		assert.Empty(t, top.Next)

		guides, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, "Guides/", "")
		require.NoError(t, err)
		assert.Equal(t, "guides", guides.Folder)
		assert.Equal(t, []agent.DriveFolder{{Path: "guides/old", Files: 1}}, guides.Folders)
		require.Len(t, guides.Files, 1)
		assert.Equal(t, "pending", guides.Files[0].Text)

		defer test.MockVariableValue(&driveListPage, 2)()
		var seen []string
		after := ""
		for {
			page, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, "", after)
			require.NoError(t, err)
			for _, folder := range page.Folders {
				seen = append(seen, folder.Path+"/")
			}
			for _, file := range page.Files {
				seen = append(seen, file.Path)
			}
			if after = page.Next; after == "" {
				break
			}
		}
		assert.Equal(t, []string{"guides/", "logo.png", "manual.pdf"}, seen)
		_, err = AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, "", "x")
		assert.ErrorIs(t, err, errDriveCursor)
	})

	readAll := func(path, pages string) (string, []*agent.DriveText) {
		var b strings.Builder
		var answers []*agent.DriveText
		next := ""
		for {
			got, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, path, pages, next)
			require.NoError(t, err)
			fits(got)
			answers = append(answers, got)
			for _, p := range got.Parts {
				b.WriteString(p.Text)
			}
			if next = got.Next; next == "" {
				return b.String(), answers
			}
		}
	}

	t.Run("read", func(t *testing.T) {
		var reads atomic.Int32
		defer test.MockVariableValue(&docTextReading, func(int64) { reads.Add(1) })()
		doc, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, "guides/release.md")
		require.NoError(t, err)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				got, err := readDriveTextNow(f.ctx, doc)
				assert.NoError(t, err)
				assert.Equal(t, anorak_model.DocTextFound, got.State)
			})
		}
		wg.Wait()
		assert.EqualValues(t, 1, reads.Load(), "a text nobody read is read once")

		all, answers := readAll("guides/release.md", "")
		assert.Equal(t, guide.String(), all, "nothing stored is skipped")
		assert.Greater(t, len(answers), 2)
		assert.True(t, answers[0].Parts[len(answers[0].Parts)-1].Continued, "a part that doesn't fit goes on in the next answer")

		page, answers := readAll("manual.pdf", "2-2")
		assert.Equal(t, bigPage, page)
		require.Len(t, answers, 3)
		assert.Equal(t, 3, answers[0].Pages)
		for _, a := range answers {
			require.Len(t, a.Parts, 1)
			assert.Equal(t, 2, a.Parts[0].Page)
		}
		all, _ = readAll("manual.pdf", "")
		assert.Equal(t, "Contents"+bigPage+"Index", all)

		first, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, "guides/release.md", "", "")
		require.NoError(t, err)
		put("guides/release.md", "# Release\n\nShorter now.")
		again, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, "guides/release.md", "", first.Next)
		require.NoError(t, err)
		assert.True(t, again.Changed)
		require.Len(t, again.Parts, 1)
		assert.Equal(t, "# Release\n\nShorter now.", again.Parts[0].Text)

		png, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, "logo.png", "", "")
		require.NoError(t, err)
		assert.Equal(t, "no_text", png.Text)
		assert.Empty(t, png.Parts)

		for _, c := range []struct{ path, pages, next string }{
			{"report.md", "", ""}, {"nothing.md", "", ""}, {"../x", "", ""}, {"manual.pdf", "3-1", ""}, {"manual.pdf", "", "1.2"}, {"manual.pdf", "", fmt.Sprintf("%d.1.1", pdf.LatestRevisionID)}, // inside a character
		} {
			_, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, c.path, c.pages, c.next)
			var ae *AgentError
			require.ErrorAs(t, err, &ae, c)
			assert.Contains(t, []string{"not_found", "invalid"}, ae.Code, c)
		}
	})

	t.Run("search", func(t *testing.T) {
		_, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "shorter", 0, true, false, false)
		assert.ErrorIs(t, err, errDriveNotReady)
		d.openIndex()
		d.index()
		res, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "shorter", 0, true, false, false)
		require.NoError(t, err)
		fits(res)
		require.Len(t, res.Files, 1)
		assert.Equal(t, "guides/release.md", res.Files[0].Path)
		require.Len(t, res.Files[0].Snippets, 1)
		assert.Contains(t, res.Files[0].Snippets[0].Text, "**Shorter**")
		res, err = AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "artifact", 0, true, false, false)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Total, "a node task's artifact isn't counted")
		older, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "artifact", 0, false, false, false)
		require.NoError(t, err)
		assert.Zero(t, older.Total, "a runner that doesn't ask, which can't read them by task, gets no artifacts")
		require.Len(t, res.Files, 1)
		assert.Equal(t, agent.DriveSearchFile{
			Kind: agent.HitArtifact, Path: "report.md", Task: published.Task.Index, TaskTitle: published.Task.Title, MediaType: "text/markdown", Updated: res.Files[0].Updated,
			Snippets: []agent.DriveSearchSnippet{{Text: "an **artifact**"}},
		}, res.Files[0])
		assert.NotEmpty(t, res.Files[0].Updated)
	})

	t.Run("artifacts", func(t *testing.T) {
		got, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", published.Task.Index, 0, 0, false, false, "report.md", "", "")
		require.NoError(t, err)
		assert.Equal(t, published.Task.Index, got.Task)
		require.Len(t, got.Parts, 1)
		assert.Equal(t, "an artifact", got.Parts[0].Text)
		_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, "report.md", "", "")
		assert.ErrorIs(t, err, errNoSuchDriveFile, "without its task an artifact's path is a Drive path")
		for _, c := range []struct {
			task int64
			path string
		}{{node.Task.Index, "node.md"}, {published.Task.Index, "node.md"}, {999, "report.md"}} {
			_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", c.task, 0, 0, false, false, c.path, "", "")
			assert.ErrorIs(t, err, errNoSuchArtifact, c.path)
			_, _, _, err = OpenAgentLeaseDriveFile(f.ctx, runner, lease.Attempt, lease.Gen, c.task, c.path)
			assert.ErrorIs(t, err, errNoSuchArtifact, c.path)
		}
		doc, _, obj, err := OpenAgentLeaseDriveFile(f.ctx, runner, lease.Attempt, lease.Gen, published.Task.Index, "report.md")
		require.NoError(t, err)
		content, err := io.ReadAll(obj)
		obj.Close()
		require.NoError(t, err)
		assert.Equal(t, "report.md", doc.Path().String())
		assert.Equal(t, "an artifact", string(content))
		require.NoError(t, AgentLeaseDriveStillReadable(f.ctx, runner, lease.Attempt, lease.Gen, published.Task.Index))
		assert.ErrorIs(t, AgentLeaseDriveStillReadable(f.ctx, runner, lease.Attempt, lease.Gen, node.Task.Index), errNoSuchArtifact, "the check after the bytes holds the artifact's rule too")
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", published.Task.Index, 0, 0, false, false, "report.md", "", "")
		assert.Error(t, err, "no artifacts while agents are off")
	})

	t.Run("long paths", func(t *testing.T) { // 20 files with long paths don't fit one smaller answer
		defer test.MockVariableValue(&driveAnswerMax, 6*1024)()
		folder := strings.Repeat("<", 250)
		var want []string
		for i := range 20 {
			want = append(want, put(fmt.Sprintf("%s/%s zebra %02d.txt", folder, strings.Repeat("<", 230), i), "a zebra").Path().String())
		}
		d.index()
		var listed []string
		after := ""
		for {
			page, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, folder, after)
			require.NoError(t, err)
			fits(page)
			for _, file := range page.Files {
				listed = append(listed, file.Path)
			}
			if after = page.Next; after == "" {
				break
			}
		}
		assert.Equal(t, want, listed)
		var found []string
		next, answers := 0, 0
		for {
			res, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "zebra", next, true, false, false)
			require.NoError(t, err)
			fits(res)
			answers++
			for _, file := range res.Files {
				found = append(found, file.Path)
			}
			if next = res.Next; next == 0 {
				break
			}
		}
		assert.ElementsMatch(t, want, found, "a file that doesn't fit starts the next answer")
		assert.Greater(t, answers, 1)
	})

	t.Run("cancel", func(t *testing.T) { // a waiter that gives up stops waiting; the read goes on for the others
		entered, release := make(chan struct{}, 1), make(chan struct{})
		defer test.MockVariableValue(&docTextReading, func(int64) {
			entered <- struct{}{}
			<-release
		})()
		doc := put("slow.md", "slow to read")
		ctx, cancel := context.WithCancel(f.ctx)
		done := make(chan error, 1)
		go func() {
			_, err := latestDocText(ctx, doc, true)
			done <- err
		}()
		<-entered
		cancel()
		assert.ErrorIs(t, <-done, context.Canceled)
		assert.Len(t, docTextNow, 1, "the read keeps its slot after its caller gave up")
		close(release)
		got, err := latestDocText(f.ctx, doc, false)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.DocTextFound, got.State)
		assert.Empty(t, docTextNow, "and gives it back when it ends")
	})

	t.Run("file", func(t *testing.T) {
		doc, rev, obj, err := OpenAgentLeaseDriveFile(f.ctx, runner, lease.Attempt, lease.Gen, 0, "MANUAL.pdf")
		require.NoError(t, err)
		content, err := io.ReadAll(obj)
		obj.Close()
		require.NoError(t, err)
		assert.Equal(t, "manual.pdf", doc.Path().String())
		assert.Equal(t, pdf.LatestRevisionID, rev.ID)
		assert.Equal(t, "%PDF-1.4\n%nothing here\n", string(content))
		for _, p := range []string{"report.md", "nothing.pdf"} {
			_, _, _, err := OpenAgentLeaseDriveFile(f.ctx, runner, lease.Attempt, lease.Gen, 0, p)
			assert.ErrorIs(t, err, errNoSuchDriveFile, p)
		}
		_, _, _, err = OpenAgentLeaseDriveFile(f.ctx, runner, lease.Attempt, lease.Gen+1, 0, "manual.pdf")
		assert.ErrorIs(t, err, errFenced)
	})

	t.Run("refused", func(t *testing.T) {
		routes := func(gen int64) []error {
			_, list := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, gen, "", 0, 0, false, "", "")
			_, read := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, gen, "", 0, 0, 0, false, false, "manual.pdf", "", "")
			_, search := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, gen, "", 0, "", "contents", 0, true, false, false)
			return []error{list, read, search}
		}
		for _, err := range routes(lease.Gen + 1) {
			assert.ErrorIs(t, err, errFenced)
		}
		for _, mode := range []agent.Phase{agent.PhaseReview, agent.PhaseNode} {
			_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": mode})
			require.NoError(t, err)
			for _, err := range routes(lease.Gen) {
				var ae *AgentError
				require.ErrorAs(t, err, &ae, mode)
				assert.Equal(t, "refused", ae.Code, mode)
			}
		}
	})
}

// TestAgentLeaseDriveSources: a lease names the repo's live linked sources only; a runner that asks (sources) searches
// them, one that doesn't never gets their pages; source reads, lists and searches a linked source's pages, and with
// scope mine the person's own; any other source is no source, and every call checks the link again.
func TestAgentLeaseDriveSources(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch),
		new(anorak_model.DocSource), new(anorak_model.DocSourceRepo), new(anorak_model.DocSourcePage), new(anorak_model.DocSourcePart)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	defer test.MockVariableValue(&setting.AnorakDocs.MaxSourcePages, 5000)()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxSources, 20)()
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
	d := &docsFixture{t: t, ctx: f.ctx, repo: f.repo, owner: DocWriter{Doer: f.user}}
	d.openIndex()
	bob := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	site := newSourceSite(t, map[string]string{
		"/docs/":       `<title>Home</title><a href="a.html">a</a>`,
		"/docs/a.html": `<title>Runbook</title><p>` + strings.Repeat("restart the zebra service ", 40) + `</p>`,
		"/own/":        `<title>Own</title><p>a private zebra</p>`,
		"/bob/":        `<title>Bob</title><p>bob's zebra</p>`,
	})
	_, _, err := d.put(d.owner, "zebra.md", "the Drive's own zebra")
	require.NoError(t, err)
	d.index()
	wiki := d.source(f.user, "Wiki", site.srv.URL+"/docs/", nil)
	own := d.source(f.user, "Own", site.srv.URL+"/own/", nil)
	bobs := d.source(bob, "Bob's", site.srv.URL+"/bob/", nil)
	require.NoError(t, LinkDocSource(f.ctx, f.user, f.repo, wiki.ID))

	runner := fixtureRunner(t, f)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.True(t, lease.DocsSources)
	require.True(t, lease.DocsMine)
	assert.Equal(t, []agent.DriveSourceRef{{ID: wiki.ID, Name: "Wiki", Kind: "website"}}, lease.DocsSourceList, "never the person's unlinked own")

	search := func(scope string, source int64, sources bool) ([]string, error) {
		res, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, scope, source, "", "zebra", 0, true, sources, false)
		if err != nil {
			return nil, err
		}
		var got []string
		for _, file := range res.Files {
			got = append(got, fmt.Sprintf("%d %s %s", file.Source, file.SourceName, file.Path))
		}
		return got, nil
	}
	got, err := search("", 0, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"0  zebra.md"}, got, "an older runner gets no source hits")
	got, err = search("", 0, true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"0  zebra.md", fmt.Sprintf("%d Wiki /docs/a.html", wiki.ID)}, got)
	got, err = search("", wiki.ID, true)
	require.NoError(t, err)
	assert.Equal(t, []string{fmt.Sprintf("%d Wiki /docs/a.html", wiki.ID)}, got)
	got, err = search(agent.DriveScopeMine, 0, true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{fmt.Sprintf("%d Wiki /docs/a.html", wiki.ID), fmt.Sprintf("%d Own /own/", own.ID)}, got, "the person's own sources, never bob's")
	for _, c := range []struct {
		scope  string
		source int64
		want   error
	}{{"", own.ID, errNoSuchSource}, {"", bobs.ID, errNoSuchSource}, {agent.DriveScopeMine, bobs.ID, errNoSuchSource}, {"", 999999, errNoSuchSource}, {"", -1, errSourceInvalid}} {
		_, err := search(c.scope, c.source, true)
		assert.ErrorIs(t, err, c.want, "%s %d", c.scope, c.source)
	}
	_, err = search("", wiki.ID, false)
	assert.ErrorIs(t, err, errSourceInvalid, "source without sources")
	_, err = AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, false, "", "")
	assert.ErrorIs(t, err, errSourceInvalid, "list of a source without sources")
	res, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", wiki.ID, "", "zebra", 0, true, true, false)
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, site.srv.URL+"/docs/a.html", res.Files[0].URL)
	assert.Equal(t, "Runbook", res.Files[0].Title)

	t.Run("read", func(t *testing.T) {
		readAll := func(scope string, source int64, path string) (string, []*agent.DriveText) {
			var b strings.Builder
			var answers []*agent.DriveText
			for next := ""; ; {
				got, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, scope, 0, source, 0, source != 0, false, path, "", next)
				require.NoError(t, err)
				answers = append(answers, got)
				for _, p := range got.Parts {
					b.WriteString(p.Text)
				}
				if next = got.Next; next == "" {
					return b.String(), answers
				}
			}
		}
		defer test.MockVariableValue(&driveAnswerMax, 600)()
		whole, answers := readAll("", wiki.ID, "/docs/a.html")
		assert.Greater(t, len(answers), 1, "read on with next")
		assert.Equal(t, 40, strings.Count(whole, "zebra"))
		assert.Equal(t, "Runbook", answers[0].Title)
		assert.Equal(t, wiki.ID, answers[0].Source)
		ownText, _ := readAll(agent.DriveScopeMine, own.ID, "/own/")
		assert.Contains(t, ownText, "a private zebra")

		first := answers[0]
		site.set("/docs/a.html", `<title>Runbook</title><p>restart the okapi service</p>`)
		wiki = d.crawlSource(wiki.ID)
		again, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, 0, true, false, "/docs/a.html", "", first.Next)
		require.NoError(t, err)
		assert.True(t, again.Changed)
		assert.Contains(t, again.Parts[0].Text, "okapi", "from the start of the new text")

		for _, c := range []struct {
			scope        string
			task, source int64
			path         string
			want         error
		}{
			{"", 0, wiki.ID, "/docs/missing.html", errNoSuchSourcePage},
			{"", 1, wiki.ID, "/docs/a.html", errSourceTask},
			{"", 0, own.ID, "/own/", errNoSuchSource},
			{agent.DriveScopeMine, 0, bobs.ID, "/bob/", errNoSuchSource},
		} {
			_, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, c.scope, c.task, c.source, 0, c.source != 0, false, c.path, "", "")
			assert.ErrorIs(t, err, c.want, "%+v", c)
		}
		_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, 0, false, false, "/docs/a.html", "", "")
		assert.ErrorIs(t, err, errSourceInvalid, "read of a source without sources")
	})

	t.Run("list", func(t *testing.T) {
		top, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, true, "", "")
		require.NoError(t, err)
		require.Len(t, top.Sources, 1)
		assert.Equal(t, "Wiki", top.Sources[0].Name)
		older, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, "", "")
		require.NoError(t, err)
		assert.Empty(t, older.Sources)
		mine, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, agent.DriveScopeMine, 0, 0, true, "", "")
		require.NoError(t, err)
		var names []string
		for _, s := range mine.Sources {
			names = append(names, s.Name)
		}
		assert.Equal(t, []string{"Own", "Wiki"}, names, "the person's own, never bob's")

		defer test.MockVariableValue(&driveListPage, 1)()
		var paths []string
		for after := ""; ; {
			page, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, true, "", after)
			require.NoError(t, err)
			assert.Equal(t, "Wiki", page.SourceName)
			for _, p := range page.Pages {
				paths = append(paths, p.Path)
			}
			if after = page.Next; after == "" {
				break
			}
		}
		assert.ElementsMatch(t, []string{"/docs/", "/docs/a.html"}, paths)
		_, err = AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, true, "specs", "")
		assert.ErrorIs(t, err, errSourceFolder)
		_, err = AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, true, "", "x")
		assert.ErrorIs(t, err, errDriveCursor)
		_, err = AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, bobs.ID, true, "", "")
		assert.ErrorIs(t, err, errNoSuchSource)
	})

	t.Run("unlinked or off", func(t *testing.T) {
		turn := &anorak_model.AgentTurn{Mode: agent.PhaseBuild, Identity: agent.TurnIdentity{DriverID: f.user.ID}}
		on, refs, err := leaseDocsSources(f.ctx, f.repo, turn)
		require.NoError(t, err)
		assert.True(t, on)
		assert.Len(t, refs, 1)
		turn.Mode = agent.PhaseReview
		on, _, err = leaseDocsSources(f.ctx, f.repo, turn)
		require.NoError(t, err)
		assert.False(t, on, "only planning and build turns")

		require.NoError(t, UnlinkDocSource(f.ctx, f.user, f.repo, wiki.ID))
		_, err = search("", wiki.ID, true)
		assert.ErrorIs(t, err, errNoSuchSource)
		_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, wiki.ID, 0, true, false, "/docs/a.html", "", "")
		assert.ErrorIs(t, err, errNoSuchSource)
		got, err := search("", 0, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"0  zebra.md"}, got, "unlinking takes it out at once")
		turn.Mode = agent.PhaseBuild
		_, refs, err = leaseDocsSources(f.ctx, f.repo, turn)
		require.NoError(t, err)
		assert.Empty(t, refs)

		defer test.MockVariableValue(&setting.AnorakDocs.MaxSourcePages, 0)()
		on, _, err = leaseDocsSources(f.ctx, f.repo, turn)
		require.NoError(t, err)
		assert.False(t, on, "outside sources off")
		_, err = search(agent.DriveScopeMine, own.ID, true)
		assert.ErrorIs(t, err, errNoSuchSource)
	})
}
