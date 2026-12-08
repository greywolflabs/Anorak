// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveFixture is a registered host with a recorded workspace and two pending saves of it, and a bundle of one saved
// ref with its manifest.
type saveFixture struct {
	host         *anorak_model.AgentRunner
	creds        *agent.RegisterResponse
	save, other  *anorak_model.AgentSave
	bundle       []byte
	manifest     agent.SaveManifest
	checksum     string
	manifestJSON []byte
}

func newSaveFixture(t *testing.T) *saveFixture {
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentHostWorkspace), new(anorak_model.AgentSave)))
	_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
	require.NoError(t, err)
	f := &saveFixture{}
	f.creds, err = anorak_service.RegisterRunner(ctx, &agent.RegisterRequest{Token: regToken, Name: "host", Capabilities: agent.Capabilities{
		Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1,
	}})
	require.NoError(t, err)
	f.host, err = anorak_service.AuthenticateRunner(ctx, f.creds.UUID, f.creds.Token)
	require.NoError(t, err)
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(ctx, f.host.ID, 1, 2))
	for i, save := range []**anorak_model.AgentSave{&f.save, &f.other} {
		*save, err = anorak_service.EnsureAgentSave(ctx, f.host, agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceProjectFolder, Gen: int64(i + 1)}, agent.SaveMoved, nil)
		require.NoError(t, err)
	}

	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@b.c"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.Output()
		require.NoError(t, err, args)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	git("add", "a.txt")
	git("commit", "-qm", "a")
	git("update-ref", "refs/anorak/saved/project/1", "HEAD")
	git("bundle", "create", "b", "refs/anorak/saved/project/1")
	f.bundle, err = os.ReadFile(filepath.Join(dir, "b"))
	require.NoError(t, err)
	f.manifest = agent.SaveManifest{
		Version: agent.SaveManifestVersion, Kind: agent.WorkspaceProjectFolder,
		Refs: []agent.SavedRef{{Name: "refs/anorak/saved/project/1", SHA: git("rev-parse", "HEAD")}},
	}
	f.manifestJSON, err = json.Marshal(f.manifest)
	require.NoError(t, err)
	sum := sha256.Sum256(f.bundle)
	f.checksum = hex.EncodeToString(sum[:])
	return f
}

// TestAPIAnorakAgentSaveUpload uploads a save through the runner API: the manifest and bundle parts, the save token,
// and the stored receipt for a retry.
func TestAPIAnorakAgentSaveUpload(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	f := newSaveFixture(t)
	host, creds, save, bundle, manifest := f.host, f.creds, f.save, f.bundle, f.manifestJSON

	upload := func(token string, parts ...string) *RequestWrapper {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		for _, name := range parts {
			part, err := w.CreateFormFile(name, name)
			require.NoError(t, err)
			_, _ = part.Write(map[string][]byte{agent.SavePartManifest: manifest, agent.SavePartBundle: bundle}[name])
		}
		require.NoError(t, w.Close())
		return NewRequestWithBody(t, "PUT", agent.RunnerAPIPrefix+"/saves/"+save.Operation, &body).
			SetHeader("Content-Type", w.FormDataContentType()).
			SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token).
			SetHeader(agent.SaveTokenHeader, token).SetHeader(agent.SaveChecksumHeader, f.checksum).
			SetHeader(agent.SaveSizeHeader, strconv.Itoa(len(bundle)))
	}
	token := anorak_service.AgentSaveToken(host, save.Operation, time.Now())
	asHost := func(r *RequestWrapper) *RequestWrapper {
		return r.SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token).SetHeader(agent.SaveTokenHeader, token)
	}
	MakeRequest(t, upload(token, agent.SavePartManifest, agent.SavePartBundle), http.StatusUnprocessableEntity) // tasks not frozen yet
	MakeRequest(t, asHost(NewRequestWithJSON(t, "PUT", agent.RunnerAPIPrefix+"/saves/"+save.Operation+"/tasks", agent.SaveTasks{Tasks: []int64{}})), http.StatusNoContent)
	MakeRequest(t, asHost(NewRequestWithJSON(t, "PUT", agent.RunnerAPIPrefix+"/saves/"+save.Operation+"/tasks", agent.SaveTasks{Tasks: []int64{4}})), http.StatusConflict)
	MakeRequest(t, upload("anorak-save-1-00", agent.SavePartManifest, agent.SavePartBundle), http.StatusForbidden)
	MakeRequest(t, upload(token, agent.SavePartBundle, agent.SavePartManifest), http.StatusUnprocessableEntity)
	MakeRequest(t, upload(token, agent.SavePartManifest), http.StatusUnprocessableEntity)
	receipt := DecodeJSON(t, MakeRequest(t, upload(token, agent.SavePartManifest, agent.SavePartBundle), http.StatusOK), &agent.SaveReceipt{})
	assert.Equal(t, agent.SaveReceipt{Operation: save.Operation, SavedID: save.ID, Checksum: f.checksum}, *receipt)
	again := DecodeJSON(t, MakeRequest(t, upload(anorak_service.AgentSaveToken(host, save.Operation, time.Now()), agent.SavePartManifest, agent.SavePartBundle), http.StatusOK), &agent.SaveReceipt{})
	assert.Equal(t, receipt, again, "a retry with a new token gets the same receipt")
	MakeRequest(t, asHost(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/saves/"+save.Operation+"/empty")), http.StatusConflict)

	other := f.other
	token = anorak_service.AgentSaveToken(host, other.Operation, time.Now())
	MakeRequest(t, asHost(NewRequestWithJSON(t, "PUT", agent.RunnerAPIPrefix+"/saves/"+other.Operation+"/tasks", agent.SaveTasks{Tasks: []int64{}})), http.StatusNoContent)
	empty := DecodeJSON(t, MakeRequest(t, asHost(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/saves/"+other.Operation+"/empty")), http.StatusOK), &agent.SaveReceipt{})
	assert.Equal(t, agent.SaveReceipt{Operation: other.Operation, Empty: true}, *empty)
}

// TestAnorakAgentSaveClient saves through the agent host's own client against the server: the frozen tasks, the
// streamed upload and its replay with a fresh token, an empty save, and the server's refusals as its errors.
func TestAnorakAgentSaveClient(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
		ctx := t.Context()
		f := newSaveFixture(t)
		c := runner.NewClient(u.String(), f.creds.UUID, f.creds.Token)
		token := func(op string) string { return anorak_service.AgentSaveToken(f.host, op, time.Now()) }
		upload := func(op string) (*agent.SaveReceipt, error) {
			return c.UploadSave(ctx, op, token(op), &runner.SaveUpload{
				Manifest: &f.manifest, Size: int64(len(f.bundle)), Checksum: f.checksum, Bundle: io.NopCloser(bytes.NewReader(f.bundle)),
			})
		}
		refused := func(err error, status int, code string) {
			t.Helper()
			e, ok := errors.AsType[*runner.APIError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, status, e.Status)
			assert.Equal(t, code, e.Code)
		}

		_, err := upload(f.save.Operation)
		refused(err, http.StatusUnprocessableEntity, "invalid")
		require.NoError(t, c.FreezeSaveTasks(ctx, f.save.Operation, token(f.save.Operation), nil))
		require.NoError(t, c.FreezeSaveTasks(ctx, f.save.Operation, token(f.save.Operation), nil), "the same list again")
		refused(c.FreezeSaveTasks(ctx, f.save.Operation, token(f.save.Operation), []int64{4}), http.StatusConflict, "save_conflict")
		receipt, err := upload(f.save.Operation)
		require.NoError(t, err)
		assert.Equal(t, agent.SaveReceipt{Operation: f.save.Operation, SavedID: f.save.ID, Checksum: f.checksum}, *receipt)
		again, err := upload(f.save.Operation)
		require.NoError(t, err)
		assert.Equal(t, receipt, again, "a lost answer replayed with a fresh token gets the same receipt")
		_, err = c.EmptySave(ctx, f.save.Operation, token(f.save.Operation))
		refused(err, http.StatusConflict, "save_conflict")

		require.NoError(t, c.FreezeSaveTasks(ctx, f.other.Operation, token(f.other.Operation), nil))
		empty, err := c.EmptySave(ctx, f.other.Operation, token(f.other.Operation))
		require.NoError(t, err)
		assert.Equal(t, agent.SaveReceipt{Operation: f.other.Operation, Empty: true}, *empty)
		_, err = upload(f.other.Operation)
		refused(err, http.StatusConflict, "save_conflict")
		_, err = c.EmptySave(ctx, f.other.Operation, "anorak-save-1-00")
		refused(err, http.StatusForbidden, "invalid_token")
	})
}
