// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentLeasePublishArtifact: a planning or build turn on a live lease publishes its task's artifacts, from text or
// any bytes, each revision noted once by artifact.published, also after a write that left its event out; the store's
// limits answer as refusals, and a lease that ends during the upload writes nothing. TestAgentDeleteTask deletes them
// with their task.
func TestAgentLeasePublishArtifact(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	require.Equal(t, setting.LocalStorageType, setting.AnorakDocs.Storage.Type)
	t.Cleanup(func() { // the docs a later test of the repo doesn't expect
		_ = db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocSearch))
		_ = storage.Clean(storage.AnorakDocs)
	})
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.True(t, lease.ArtifactsTools)
	assert.Equal(t, setting.AnorakDocs.MaxFileSize, lease.ArtifactMaxSize)
	task := f.task(index)

	publishBody := func(name, title string, size int64, body io.Reader) (*agent.ArtifactAnswer, error) {
		return AgentLeasePublishArtifact(f.ctx, runner, lease.Attempt, lease.Gen, AgentArtifactPublish{Name: name, Title: title, Size: size, Body: body})
	}
	publish := func(name, title, content string) (*agent.ArtifactAnswer, error) {
		return publishBody(name, title, int64(len(content)), strings.NewReader(content))
	}
	published := func() []agent.ArtifactPublished {
		t.Helper()
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
		require.NoError(t, err)
		var out []agent.ArtifactPublished
		for _, e := range events {
			if e.Kind == agent.KindArtifactPublished {
				var d agent.ArtifactPublished
				require.NoError(t, json.Unmarshal(e.Data, &d))
				out = append(out, d)
			}
		}
		return out
	}
	refused := func(err error, code string) {
		t.Helper()
		var ae *AgentError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, code, ae.Code, ae.Msg)
	}

	a, err := publish("report.md", "Weekly report", "# Report\n\nfirst")
	require.NoError(t, err)
	assert.Equal(t, &agent.ArtifactAnswer{Path: "report.md", Title: "Weekly report", MediaType: "text/markdown", Size: 15, Revision: 1}, a)
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"
	a, err = publish("diagrams/flow.png", "", png)
	require.NoError(t, err)
	assert.Equal(t, "image/png", a.MediaType)
	a, err = publish("report.md", "", "# Report\n\nsecond")
	require.NoError(t, err)
	assert.Equal(t, 2, a.Revision)
	assert.Equal(t, "Weekly report", a.Title, "no title keeps it")
	a, err = publish("report.md", "", "# Report\n\nsecond")
	require.NoError(t, err)
	assert.True(t, a.Unchanged)
	a, err = publish("report.md", "Final report", "# Report\n\nsecond")
	require.NoError(t, err)
	assert.Equal(t, 2, a.Revision)
	assert.Equal(t, "Final report", a.Title, "a title changes without a revision")

	events := published()
	require.Len(t, events, 3, "one for each revision, none for the same content again")
	assert.Equal(t, []int{1, 1, 2}, []int{events[0].Number, events[1].Number, events[2].Number})
	assert.Equal(t, "diagrams/flow.png", events[1].Path)
	assert.Equal(t, "Weekly report", events[2].Title)
	owed, err := artifactEventsOwed(f.ctx, f.task(index))
	require.NoError(t, err)
	assert.Empty(t, owed, "each event's ID comes from its revision, so none is owed twice")

	report, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindArtifact, task.ID, "report.md")
	require.NoError(t, err)
	revisions, err := ListDocRevisions(f.ctx, report)
	require.NoError(t, err)
	assert.Len(t, revisions, 2, "a text artifact keeps its history on local storage")
	n, err := db.GetEngine(f.ctx).Where("doc_id = ?", report.ID).Count(new(anorak_model.DocSearch))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "a published artifact is queued for search")

	t.Run("history by each revision's type", func(t *testing.T) {
		_, err := publish("notes.txt", "", "text")
		require.NoError(t, err)
		_, err = publish("notes.txt", "", png)
		require.NoError(t, err)
		_, err = publish("notes.txt", "", "text again")
		require.NoError(t, err)
		doc, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindArtifact, task.ID, "notes.txt")
		require.NoError(t, err)
		revisions, err := ListDocRevisions(f.ctx, doc)
		require.NoError(t, err)
		var numbers []int
		for _, r := range revisions {
			numbers = append(numbers, r.Number)
		}
		assert.Equal(t, []int{3, 1}, numbers, "the PNG between them isn't kept")
	})

	t.Run("refusals", func(t *testing.T) {
		_, err := publish("../x.md", "", "x")
		refused(err, "invalid")
		_, err = publishBody("short.md", "", 10, strings.NewReader("abc"))
		refused(err, "invalid")
		_, err = publishBody("long.md", "", 2, strings.NewReader("abc"))
		refused(err, "invalid")
		_, err = publish("report.md/inner.md", "", "x")
		refused(err, "invalid")
		func() {
			defer test.MockVariableValue(&setting.AnorakDocs.MaxFileSize, 4)()
			_, err = publish("big.md", "", "12345")
			refused(err, "too_large")
		}()
		func() {
			defer test.MockVariableValue(&setting.AnorakDocs.MaxArtifactsSize, 100)()
			_, err = publish("quota.md", "", strings.Repeat("x", 90))
			refused(err, "quota")
		}()
		_, err = AgentLeasePublishArtifact(f.ctx, runner, lease.Attempt, lease.Gen+1, AgentArtifactPublish{Name: "x.md", Size: 1, Body: strings.NewReader("x")})
		assert.ErrorIs(t, err, errFenced)

		// the lease ends while the body streams: the write's own check refuses it
		sent := false
		_, err = publishBody("fenced.md", "", 1, readFunc(func(p []byte) (int, error) {
			if sent {
				return 0, io.EOF
			}
			sent = true
			_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", task.ID).Update(map[string]any{"state": anorak_model.LeaseEnded})
			require.NoError(t, err)
			return copy(p, "x"), nil
		}))
		assert.ErrorIs(t, err, errFenced)
		_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", task.ID).Update(map[string]any{"state": anorak_model.LeaseActive})
		require.NoError(t, err)

		_, err = db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_archived").Update(&repo_model.Repository{IsArchived: true})
		require.NoError(t, err)
		_, err = publish("archived.md", "", "x")
		assert.Error(t, err)
		_, err = db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_archived").Update(&repo_model.Repository{IsArchived: false})
		require.NoError(t, err)

		for _, p := range []string{"short.md", "long.md", "big.md", "quota.md", "fenced.md", "archived.md"} {
			_, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindArtifact, task.ID, p)
			assert.ErrorIs(t, err, ErrDocNotExist, p)
		}
	})

	t.Run("owed events", func(t *testing.T) { // a write whose event was never written, as after a crash between the two
		_, _, err := PutArtifact(f.ctx, f.repo, DocWriter{Doer: f.user, Task: f.task(index)}, PutDocOptions{Path: "lost.md", Content: strings.NewReader("lost"), Size: 4})
		require.NoError(t, err)
		owed, err := artifactEventsOwed(f.ctx, f.task(index))
		require.NoError(t, err)
		require.Len(t, owed, 1)
		_, err = publish("next.md", "", "next")
		require.NoError(t, err)
		events := published()
		assert.Equal(t, "lost.md", events[len(events)-2].Path, "written first, in revision order")
		assert.Equal(t, "next.md", events[len(events)-1].Path)
	})

	t.Run("owed event of a revision the next write prunes", func(t *testing.T) {
		_, _, err := PutArtifact(f.ctx, f.repo, DocWriter{Doer: f.user, Task: f.task(index)}, PutDocOptions{Path: "lost.png", Content: strings.NewReader(png), Size: int64(len(png))})
		require.NoError(t, err)
		_, err = publish("lost.png", "", png+"\x00")
		require.NoError(t, err)
		var numbers []int
		for _, e := range published() {
			if e.Path == "lost.png" {
				numbers = append(numbers, e.Number)
			}
		}
		assert.Equal(t, []int{1, 2}, numbers, "revision 1's event is written before revision 2 prunes it")
	})

	t.Run("concurrent publishes and a delete", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range 2 {
			wg.Go(func() { _, errs[i] = publish("race.md", "", fmt.Sprintf("content %d", i)) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		doc, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindArtifact, task.ID, "race.md")
		require.NoError(t, err)
		assert.Equal(t, 2, doc.Revisions)
		var numbers []int
		for _, e := range published() {
			if e.Path == "race.md" {
				numbers = append(numbers, e.Number)
			}
		}
		assert.Equal(t, []int{1, 2}, numbers)

		require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), DocWriter{Doer: f.user}, doc.ID))
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
		require.NoError(t, err)
		last := events[len(events)-1]
		require.Equal(t, agent.KindArtifactDeleted, last.Kind, "after the publishes' events")
		assert.Equal(t, agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}, last.Actor)
		var d agent.ArtifactDeleted
		require.NoError(t, json.Unmarshal(last.Data, &d))
		assert.Equal(t, agent.ArtifactDeleted{DocID: doc.ID, Path: "race.md"}, d)
	})

	t.Run("a delete writes the events still owed first", func(t *testing.T) {
		doc, _, err := PutArtifact(f.ctx, f.repo, DocWriter{Doer: f.user, Task: f.task(index)}, PutDocOptions{Path: "owed-then-gone.md", Content: strings.NewReader("x"), Size: 1})
		require.NoError(t, err)
		require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), DocWriter{Doer: f.user}, doc.ID))
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(events), 2)
		assert.Equal(t, []agent.Kind{agent.KindArtifactPublished, agent.KindArtifactDeleted}, []agent.Kind{events[len(events)-2].Kind, events[len(events)-1].Kind})
	})

	t.Run("modes", func(t *testing.T) {
		for _, mode := range []agent.Phase{agent.PhaseReview, agent.PhaseNode} {
			_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": mode})
			require.NoError(t, err)
			_, err = publish("mode.md", "", "x")
			refused(err, "refused")
		}
		_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhasePlan})
		require.NoError(t, err)
	})
}

type readFunc func(p []byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }
