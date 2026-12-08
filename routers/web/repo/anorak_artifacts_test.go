// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"bytes"
	"fmt"
	"html/template"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/contexttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDocsArtifact: a task's artifacts are listed, shown, served and downloaded to whom may read the task: an HTML page
// and an SVG drawing only inline in their sandbox, on the latest and an older revision, and always downloaded by ?raw.
// Code writers copy a revision the Drive takes, offered by the shown revision's type, never onto a used path, and the
// copy outlives the task; they delete them. A
// node task's artifacts are 404 on every route to whom doesn't read Actions, and every artifact while agents are off.
func TestDocsArtifact(t *testing.T) {
	unittest.PrepareTestEnv(t)
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	defer test.MockVariableValue(&setting.AnorakDocs.Storage.Type, setting.MinioStorageType)() // keeps every type's older revisions
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Doc), new(anorak_model.DocRevision)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, 1))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	publish := func(task *anorak_model.AgentTask, name, content string) *anorak_model.Doc {
		doc, _, err := anorak_service.PutArtifact(ctx, repo, anorak_service.DocWriter{Doer: owner, Task: task}, anorak_service.PutDocOptions{Path: name, Content: strings.NewReader(content), Size: int64(len(content))})
		require.NoError(t, err)
		return doc
	}
	newTask := func(index, nodeRun int64) *anorak_model.AgentTask {
		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: index, Title: fmt.Sprint("task ", index), Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, NodeRunID: nodeRun}
		require.NoError(t, db.Insert(ctx, task))
		publish(task, "report.md", "# Report")
		return task
	}
	task1 := newTask(1, 0)
	page1 := publish(task1, "page.html", "<!doctype html><script>x()</script>")
	page2 := publish(task1, "page.html", "<!doctype html><script>y()</script>")
	svg1 := publish(task1, "flow.svg", `<svg xmlns="http://www.w3.org/2000/svg"><!--1--></svg>`)
	publish(task1, "flow.svg", `<svg xmlns="http://www.w3.org/2000/svg"><!--2--></svg>`)
	task2 := newTask(2, 7)

	type result struct {
		Status int
		Header http.Header
		Body   string
		Data   map[string]any
	}
	call := func(req string, handler func(*context.Context)) result {
		ctx, resp := contexttest.MockContext(t, req)
		contexttest.LoadUser(t, ctx, 2)
		contexttest.LoadRepo(t, ctx, 1)
		if _, rest, ok := strings.Cut(strings.Split(req, "?")[0], "/artifacts/"); ok {
			index, p, _ := strings.Cut(rest, "/")
			ctx.SetPathParam("index", index)
			ctx.SetPathParam("*", p)
		}
		handler(ctx)
		return result{Status: ctx.Resp.WrittenStatus(), Header: resp.Header(), Body: resp.Body.String(), Data: ctx.Data}
	}
	get := func(path string) result { return call("user2/repo1/drive/-/artifacts/"+path, DocsArtifact) }
	post := func(action string, form url.Values, handler func(*context.Context)) result {
		return call("POST user2/repo1/drive/-/artifacts/"+action+"?"+form.Encode(), handler)
	}
	revOf := func(doc *anorak_model.Doc) string { return strconv.FormatInt(doc.LatestRevisionID, 10) }

	list := call("user2/repo1/drive/-/artifacts", DocsArtifacts)
	require.Equal(t, http.StatusOK, list.Status)
	tasks, _ := list.Data["DocsArtifactTasks"].([]*DocsArtifactTask)
	require.Len(t, tasks, 2, "the owner reads Actions")
	assert.Equal(t, []int64{2, 1}, []int64{tasks[0].Index, tasks[1].Index}, "the newest change first")
	var names []string
	for _, a := range tasks[1].Artifacts {
		names = append(names, a.Name)
		assert.True(t, a.Copyable, "%s: the Drive takes any file", a.Name)
	}
	assert.ElementsMatch(t, []string{"report.md", "page.html", "flow.svg"}, names)

	r := get("1/report.md")
	assert.Equal(t, http.StatusOK, r.Status)
	assert.Contains(t, r.Data["DocsMarkdown"], template.HTML("<h1"))
	assert.Equal(t, true, get("1/page.html").Data["DocsHTML"])
	assert.Equal(t, true, get("1/flow.svg").Data["DocsImage"])
	assert.Len(t, get("1/page.html?history").Data["DocsRevisions"], 2)

	for _, p := range []string{"1/page.html?inline", "1/page.html?inline&rev=" + revOf(page1)} {
		r := get(p)
		require.Equal(t, http.StatusOK, r.Status, p)
		assert.Equal(t, "text/html; charset=utf-8", r.Header.Get("Content-Type"), p)
		assert.Equal(t, "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; connect-src 'none'; form-action 'none'; frame-ancestors 'self'; base-uri 'none'", r.Header.Get("Content-Security-Policy"), p)
		assert.Equal(t, "nosniff", r.Header.Get("X-Content-Type-Options"), p)
		assert.Equal(t, "no-referrer", r.Header.Get("Referrer-Policy"), p)
		assert.Equal(t, "private, no-cache", r.Header.Get("Cache-Control"), p)
	}
	assert.Contains(t, get("1/page.html?inline&rev="+revOf(page1)).Body, "x()", "the older revision")
	assert.Contains(t, get("1/page.html?inline").Body, "y()")
	for p, body := range map[string]string{"1/flow.svg?inline": "<!--2-->", "1/flow.svg?inline&rev=" + revOf(svg1): "<!--1-->"} {
		r := get(p)
		require.Equal(t, http.StatusOK, r.Status, p)
		assert.Equal(t, "image/svg+xml", r.Header.Get("Content-Type"), p)
		assert.Equal(t, "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:", r.Header.Get("Content-Security-Policy"), p)
		assert.Equal(t, "nosniff", r.Header.Get("X-Content-Type-Options"), p)
		assert.Equal(t, "no-referrer", r.Header.Get("Referrer-Policy"), p)
		assert.Contains(t, r.Body, body, p)
	}
	for _, p := range []string{"1/page.html?raw", "1/page.html?raw&rev=" + revOf(page1), "1/flow.svg?raw", "1/report.md?raw"} {
		r := get(p)
		require.Equal(t, http.StatusOK, r.Status, p)
		assert.True(t, strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment"), p)
		if !strings.Contains(p, "report") {
			assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"), "%s is never served as a page", p)
		}
	}

	defer test.MockVariableValue(&setting.AnorakDocs.AllowedTypes, []string{"image/png", "text/markdown"})() // an admin's list decides by the revision shown
	var pngBytes bytes.Buffer
	require.NoError(t, png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	copyable := func(r result) bool {
		a, _ := r.Data["DocsArtifact"].(*DocsArtifactFile)
		return a != nil && a.Copyable
	}
	revForm := func(rev, name string) url.Values {
		doc := unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{Kind: docs.KindArtifact, TaskID: task1.ID, LowerPath: name})
		return url.Values{"index": {"1"}, "id": {strconv.FormatInt(doc.ID, 10)}, "rev": {rev}, "folder": {"plans"}, "name": {strings.Replace(name, ".svg", ".png", 1)}}
	}
	olderPNG := revOf(publish(task1, "a.svg", pngBytes.String()))
	publish(task1, "a.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	assert.True(t, copyable(get("1/a.svg?rev="+olderPNG)), "an older PNG under a latest drawing")
	assert.False(t, copyable(get("1/a.svg")))
	assert.Equal(t, http.StatusOK, post("copy", revForm(olderPNG, "a.svg"), DocsArtifactCopy).Status)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{Kind: docs.KindDoc, LowerPath: "plans/a.png"})
	olderSVG := revOf(publish(task1, "b.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`))
	publish(task1, "b.svg", pngBytes.String())
	assert.False(t, copyable(get("1/b.svg?rev="+olderSVG)), "an older drawing under a latest PNG")
	assert.True(t, copyable(get("1/b.svg")))
	assert.Equal(t, http.StatusBadRequest, post("copy", revForm(olderSVG, "b.svg"), DocsArtifactCopy).Status)

	report := unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{Kind: docs.KindArtifact, TaskID: task1.ID, LowerPath: "report.md"})
	copyForm := func(doc *anorak_model.Doc, name string) url.Values {
		return url.Values{"index": {"1"}, "id": {strconv.FormatInt(doc.ID, 10)}, "rev": {revOf(doc)}, "folder": {"plans"}, "name": {name}}
	}
	for _, doc := range []*anorak_model.Doc{page2, svg1} {
		assert.Equal(t, http.StatusBadRequest, post("copy", copyForm(doc, "x.md"), DocsArtifactCopy).Status, "the admin's list leaves out %s", doc.MediaType)
	}
	assert.Equal(t, http.StatusOK, post("copy", copyForm(report, "report.md"), DocsArtifactCopy).Status)
	used := post("copy", copyForm(report, "report.md"), DocsArtifactCopy)
	assert.Equal(t, http.StatusBadRequest, used.Status)
	assert.Contains(t, used.Body, "repo.docs.artifact_copy_exists:plans/report.md")
	_, _, err := anorak_model.DeleteDocRowsByTask(ctx, repo.ID, task1.ID)
	require.NoError(t, err)
	_, err = anorak_service.GetDocByPath(ctx, anorak_service.RepoDrive(repo), docs.KindDoc, 0, "plans/report.md")
	require.NoError(t, err, "the copy outlives the task's artifacts")

	report2 := unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{Kind: docs.KindArtifact, TaskID: task2.ID, LowerPath: "report.md"})
	byID := url.Values{"index": {"2"}, "id": {strconv.FormatInt(report2.ID, 10)}}
	assert.Equal(t, http.StatusNotFound, post("delete", url.Values{"index": {"1"}, "id": {strconv.FormatInt(report2.ID, 10)}}, DocsArtifactDelete).Status, "another task's artifact")
	assert.Equal(t, http.StatusOK, post("delete", byID, DocsArtifactDelete).Status)
	unittest.AssertNotExistsBean(t, &anorak_model.Doc{ID: report2.ID})

	hidden := publish(task2, "hidden.md", "# Hidden")
	_, err = db.GetEngine(ctx).Where("repo_id = 1 AND type = ?", unit.TypeActions).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	assert.Empty(t, call("user2/repo1/drive/-/artifacts", DocsArtifacts).Data["DocsArtifactTasks"], "the node task is left out")
	for _, p := range []string{"2/hidden.md", "2/hidden.md?history", "2/hidden.md?inline", "2/hidden.md?raw", "2/hidden.md?rev=" + revOf(hidden), "1/none.md?raw", "3/report.md?raw", "1/../report.md?raw"} {
		assert.Equal(t, http.StatusNotFound, get(p).Status, p)
	}
	hiddenForm := url.Values{"index": {"2"}, "id": {strconv.FormatInt(hidden.ID, 10)}, "rev": {revOf(hidden)}, "name": {"hidden.md"}}
	assert.Equal(t, http.StatusNotFound, post("copy", hiddenForm, DocsArtifactCopy).Status)
	assert.Equal(t, http.StatusNotFound, post("delete", hiddenForm, DocsArtifactDelete).Status)

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	other := newTask(3, 0)
	assert.Equal(t, http.StatusNotFound, call("user2/repo1/drive/-/artifacts", DocsArtifacts).Status, "a code reader while agents are off")
	assert.Equal(t, http.StatusNotFound, get(fmt.Sprintf("%d/report.md", other.Index)).Status)
}
