// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakDrive: the Drive API writes, moves, restores and deletes files and folders of a repo's Drive and a
// person's own with the Drive tab's checks, lists and copies artifacts, and an agent's token follows the task's
// "Drive and artifacts" answer.
func TestAPIAnorakDrive(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
	reader := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
	drive := "/api/v1/repos/user2/repo1/drive"
	put := func(token, path, content string, status int) *api.DriveFile {
		resp := MakeRequest(t, NewRequestWithBody(t, "PUT", path, strings.NewReader(content)).AddTokenAuth(token), status)
		if status >= 300 {
			return nil
		}
		return DecodeJSON(t, resp, &api.DriveFile{})
	}

	t.Run("Files", func(t *testing.T) {
		name := "notes/a b é.md" // escaped per segment, as the router reads it
		file := drive + "/files/notes/a%20b%20%C3%A9.md"
		first := put(owner, file, "one", http.StatusCreated)
		assert.Equal(t, name, first.Path)
		assert.Equal(t, "text/markdown", first.MediaType)
		assert.True(t, put(owner, file, "one", http.StatusOK).Unchanged)
		put(owner, file+"?new=true", "x", http.StatusConflict)
		second := put(owner, fmt.Sprintf("%s?base_revision=%d", file, first.RevisionID), "two", http.StatusOK)
		put(owner, fmt.Sprintf("%s?base_revision=%d", file, first.RevisionID), "three", http.StatusConflict)
		put(reader, drive+"/files/x.md", "x", http.StatusForbidden)

		top := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/folders").AddTokenAuth(reader), http.StatusOK), &api.DriveFolder{})
		require.Len(t, top.Folders, 1)
		assert.Equal(t, api.DriveFolderEntry{Path: "notes", Name: "notes", Files: 1}, *top.Folders[0])
		got := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", file).AddTokenAuth(reader), http.StatusOK), &api.DriveFile{})
		require.Len(t, got.Revisions, 2)
		assert.Equal(t, "user2", got.Writer.UserName)
		resp := MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/raw/notes/a%%20b%%20%%C3%%A9.md?rev=%d", drive, first.RevisionID)).AddTokenAuth(reader), http.StatusOK)
		assert.Equal(t, "one", resp.Body.String())
		assert.Contains(t, resp.Header().Get("Content-Disposition"), "attachment")

		restored := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", drive+"/restore/notes/a%20b%20%C3%A9.md", api.RestoreDriveOption{Revision: first.RevisionID, BaseRevision: second.RevisionID}).AddTokenAuth(owner), http.StatusOK), &api.DriveFile{})
		assert.Equal(t, 3, restored.Revision)
		moved := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", file, api.MoveDriveOption{To: "notes/plan.md"}).AddTokenAuth(owner), http.StatusOK), &api.DriveFile{})
		assert.Equal(t, "notes/plan.md", moved.Path)
		folder := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", drive+"/folders/notes", api.MoveDriveOption{To: "archive/notes"}).AddTokenAuth(owner), http.StatusOK), &api.DriveFolder{})
		assert.Equal(t, "archive/notes/plan.md", folder.Files[0].Path)
		MakeRequest(t, NewRequest(t, "DELETE", drive+"/folders/archive").AddTokenAuth(reader), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "DELETE", drive+"/folders/archive").AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "GET", drive+"/files/archive/notes/plan.md").AddTokenAuth(owner), http.StatusNotFound)

		var bin []*api.DriveDeletedFile
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/bin").AddTokenAuth(reader), http.StatusOK), &bin)
		require.Len(t, bin, 1)
		assert.Equal(t, "archive/notes/plan.md", bin[0].Path)
		assert.Equal(t, "archive", bin[0].DeletedFolder)
		assert.Equal(t, "user2", bin[0].Deleter.UserName)
		binFile := fmt.Sprintf("%s/bin/%d", drive, bin[0].ID)
		resp = MakeRequest(t, NewRequest(t, "GET", binFile+"/raw").AddTokenAuth(reader), http.StatusOK)
		assert.Equal(t, "one", resp.Body.String())
		MakeRequest(t, NewRequestWithJSON(t, "POST", binFile+"/restore", api.RestoreDriveDeletedOption{}).AddTokenAuth(reader), http.StatusForbidden)
		var back []*api.DriveFile
		DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", binFile+"/restore", api.RestoreDriveDeletedOption{To: "restored", Group: true}).AddTokenAuth(owner), http.StatusOK), &back)
		require.Len(t, back, 1)
		assert.Equal(t, "restored/notes/plan.md", back[0].Path)
		assert.Equal(t, 3, back[0].Revision, "with its history")
		MakeRequest(t, NewRequest(t, "DELETE", drive+"/files/restored/notes/plan.md").AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", binFile).AddTokenAuth(reader), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "DELETE", binFile).AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", binFile).AddTokenAuth(owner), http.StatusNotFound)
		put(owner, drive+"/files/gone.md", "x", http.StatusCreated)
		MakeRequest(t, NewRequest(t, "DELETE", drive+"/files/gone.md").AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", drive+"/bin").AddTokenAuth(owner), http.StatusNoContent)
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/bin").AddTokenAuth(owner), http.StatusOK), &bin)
		assert.Empty(t, bin)
	})

	t.Run("Mine", func(t *testing.T) {
		put(owner, "/api/v1/user/drive/files/todo.md", "mine", http.StatusCreated)
		_, err := anorak_service.GetDocByPath(ctx, anorak_service.PersonalDrive(user2), docs.KindDoc, 0, "todo.md")
		require.NoError(t, err)
		repoOnly := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/drive/folders").AddTokenAuth(repoOnly), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/drive/files/todo.md").AddTokenAuth(owner), http.StatusNoContent)
		var bin []*api.DriveDeletedFile
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/drive/bin").AddTokenAuth(owner), http.StatusOK), &bin)
		require.Len(t, bin, 1)
		assert.Equal(t, "todo.md", bin[0].Path)
	})

	enableAnorakAgents(t, repo.ID)
	conn := connectAnorakEngine(t, repo.ID, user2.ID)
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
	require.NoError(t, err)
	newTask := func(t *testing.T) (*anorak_model.AgentTask, string) {
		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, Title: "Drive", BaseBranch: "master", Engine: "claude", Text: "look", IdempotencyKey: uuid.NewString(),
		})
		require.NoError(t, err)
		attempt, _, _, err := anorak_service.GrantLease(ctx, repo, created.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: repo.ID, Index: created.Index}), anorak_model.AgentPushToken(attempt)
	}

	t.Run("Artifacts", func(t *testing.T) {
		task, _ := newTask(t)
		_, _, err := anorak_service.PutArtifact(ctx, repo, anorak_service.DocWriter{Doer: user2, Task: task}, anorak_service.PutDocOptions{Path: "report.md", Content: strings.NewReader("# report"), Size: -1})
		require.NoError(t, err)
		var list []*api.DriveArtifactTask
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/artifacts").AddTokenAuth(owner), http.StatusOK), &list)
		require.Len(t, list, 1)
		assert.Equal(t, task.Index, list[0].Task)
		require.Len(t, list[0].Artifacts, 1)
		artifact := fmt.Sprintf("%s/artifacts/%d", drive, task.Index)
		MakeRequest(t, NewRequest(t, "GET", artifact+"/files/report.md").AddTokenAuth(owner), http.StatusOK)
		MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/artifacts/%d/files/report.md", drive, task.Index+100)).AddTokenAuth(owner), http.StatusNotFound)
		copied := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", artifact+"/copy/report.md", api.CopyDriveArtifactOption{To: "reports/report.md"}).AddTokenAuth(owner), http.StatusCreated), &api.DriveFile{})
		assert.Equal(t, "reports/report.md", copied.Path)
		MakeRequest(t, NewRequestWithJSON(t, "POST", artifact+"/copy/report.md", api.CopyDriveArtifactOption{To: "reports/report.md"}).AddTokenAuth(owner), http.StatusConflict)
		MakeRequest(t, NewRequest(t, "DELETE", artifact+"/files/report.md").AddTokenAuth(owner), http.StatusNoContent)
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/artifacts").AddTokenAuth(owner), http.StatusOK), &list)
		assert.Empty(t, list)
	})

	t.Run("AgentToken", func(t *testing.T) {
		task, token := newTask(t)
		file := put(token, drive+"/files/agent.md", "by the agent", http.StatusCreated) // Drive and artifacts starts at Do it
		rev := unittest.AssertExistsAndLoadBean(t, &anorak_model.DocRevision{ID: file.RevisionID})
		assert.Equal(t, task.ID, rev.TaskID, "the revision records the task")
		put(token, "/api/v1/user/drive/files/agent.md", "mine", http.StatusCreated)

		type refusal struct{ Message, Error, Group string }
		task.Permissions[agent.GroupDrive] = agent.PermissionAsk
		_, err := db.GetEngine(ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
		resp := MakeRequest(t, NewRequestWithBody(t, "PUT", drive+"/files/agent.md", strings.NewReader("again")).AddTokenAuth(token), http.StatusForbidden)
		r := DecodeJSON(t, resp, &refusal{})
		assert.Equal(t, []string{"needs_approval", "drive"}, []string{r.Error, r.Group})
		assert.Contains(t, r.Message, "a file upload can't go through a card")
		resp = MakeRequest(t, NewRequestWithJSON(t, "PATCH", drive+"/files/agent.md", api.MoveDriveOption{To: "b.md"}).AddTokenAuth(token), http.StatusForbidden)
		assert.Contains(t, DecodeJSON(t, resp, &refusal{}).Message, "Send the same request with ask_permission")
		MakeRequest(t, NewRequest(t, "GET", drive+"/files/agent.md").AddTokenAuth(token), http.StatusOK)

		task.Permissions[agent.GroupDrive] = agent.PermissionDo
		_, err = db.GetEngine(ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
		MakeRequest(t, NewRequest(t, "DELETE", drive+"/files/agent.md").AddTokenAuth(token), http.StatusNoContent) // to Deleted files: Drive and artifacts
		resp = MakeRequest(t, NewRequest(t, "DELETE", drive+"/bin").AddTokenAuth(token), http.StatusForbidden)
		r = DecodeJSON(t, resp, &refusal{})
		assert.Equal(t, []string{"needs_approval", "delete"}, []string{r.Error, r.Group}, "deleting for good asks")
	})
}
