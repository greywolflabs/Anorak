// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	packages_model "gitea.dev/models/packages"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/imageref"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	packages_service "gitea.dev/services/packages"
	packages_cleanup_service "gitea.dev/services/packages/cleanup"
	pull_service "gitea.dev/services/pull"
	files_service "gitea.dev/services/repository/files"

	oci "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fakeBase = "sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"

// fakeBuilder is the builder and each runner's Docker: a build writes an OCI image holding the Containerfile it got,
// a load keeps what the runner was sent
type fakeBuilder struct {
	mu      sync.Mutex
	builds  []fakeBuild
	loaded  map[string]string
	inBuild func() // runs inside the next build
}

type fakeBuild struct {
	args []string
	auth string // what REGISTRY_AUTH_FILE holds for Podman
}

func (f *fakeBuilder) Run(ctx context.Context, env []string, stdin io.Reader, _ time.Duration, name string, args ...string) (string, error) {
	f.mu.Lock()
	inBuild := f.inBuild
	call := name + " " + strings.Join(args, " ")
	switch {
	case len(args) > 0 && args[0] == "run" && slices.Contains(args, runners.BuilderImage):
		b := fakeBuild{args: args}
		for _, e := range env {
			if file, ok := strings.CutPrefix(e, "REGISTRY_AUTH_FILE="); ok {
				data, _ := os.ReadFile(file)
				b.auth = string(data)
			}
		}
		f.builds = append(f.builds, b)
		f.inBuild = nil
		f.mu.Unlock()
		if inBuild != nil {
			inBuild()
		}
		if ctx.Err() != nil {
			return "stopped", ctx.Err()
		}
		mounts := map[string]string{}
		for i, a := range args {
			if a == "-v" {
				host, inner, _ := strings.Cut(args[i+1], ":")
				mounts[strings.TrimSuffix(inner, ":ro")] = host
			}
		}
		recipe, err := os.ReadFile(mounts["/recipe/Containerfile"])
		if err != nil {
			return "", err
		}
		return "built", os.WriteFile(filepath.Join(mounts["/out"], "image.tar"), ociArchive(recipe), 0o600)
	case strings.Contains(call, " docker image inspect "):
		defer f.mu.Unlock()
		if _, ok := f.loaded[args[1]]; !ok {
			return "No such image", errors.New("exit status 1")
		}
	case strings.HasSuffix(call, " docker load"):
		defer f.mu.Unlock()
		data, err := io.ReadAll(stdin)
		if err != nil {
			return "", err
		}
		f.loaded[args[2]] = string(data)
		return "Loaded image", nil
	default:
		f.mu.Unlock()
	}
	return "", nil
}

func (f *fakeBuilder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.builds)
}

// ociArchive is an OCI image of one layer holding content, as buildah's oci-archive writes one
func ociArchive(content []byte) []byte {
	var layer, gz bytes.Buffer
	tw := tar.NewWriter(&layer)
	_ = tw.WriteHeader(&tar.Header{Name: "recipe", Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(content)
	_ = tw.Close()
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(layer.Bytes())
	_ = zw.Close()
	sum := func(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }
	config, _ := json.Marshal(map[string]any{"architecture": runtime.GOARCH, "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": []string{sum(layer.Bytes())}}})
	manifest, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": sum(config), "size": len(config)},
		"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": sum(gz.Bytes()), "size": gz.Len()}},
	})
	index, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []any{map[string]any{
		"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": sum(manifest), "size": len(manifest),
	}}})
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	put := func(name string, data []byte) {
		_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
		_, _ = w.Write(data)
	}
	put("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	put("index.json", index)
	for _, b := range [][]byte{manifest, config, gz.Bytes()} {
		put("blobs/sha256/"+strings.TrimPrefix(sum(b), "sha256:"), b)
	}
	_ = w.Close()
	return out.Bytes()
}

// TestAnorakFleetImages builds recipe templates' images for approved commits only, once per recipe, and rolls them
// out by digest; a newer commit makes an older approval stale, and a stop mid-build is resumed
func TestAnorakFleetImages(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		home := t.TempDir()
		conf := filepath.Join(home, "containers.json")
		require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
		restoreConf := test.MockVariableValue(&runners.ConfigPath, conf)
		fx := &fleetExec{}
		builder := &fakeBuilder{loaded: map[string]string{}}
		defer test.MockVariableValue[runners.Commands](&runners.Exec, fx)()
		defer test.MockVariableValue[runners.Streamer](&runners.Stream, builder)()
		defer test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) {
			return runners.Account{UID: "1000", Name: "me", Home: home}, nil
		})()
		defer test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
		defer test.MockVariableValue(&runners.Machine, func(string) (float64, int64, error) { return 64, 256 * 1024 * 1024 * 1024, nil })()
		defer test.MockVariableValue(&anorak_service.ResolveBase, func(context.Context, imageref.Ref) (string, error) { return fakeBase, nil })()
		defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/")()
		defer func() { // first: no pass may run once the swaps go
			restoreConf()
			require.NoError(t, runners.FleetPass(ctx))
		}()

		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		_, err := db.GetEngine(ctx).ID(repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true}) // its owner's profile stays public
		require.NoError(t, err)
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo))
		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, repo.ID))
		t.Cleanup(func() {
			ctx := context.Background()
			_, err := db.GetEngine(ctx).ID(repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
			require.NoError(t, err)
			require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, repo.ID))
			require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Fleet), new(anorak_model.FleetLabel), new(anorak_model.FleetApply),
				new(anorak_model.FleetSlot), new(anorak_model.FleetImage)))
			_, err = db.GetEngine(ctx).Where("name LIKE ?", "anorak-fleet-%").Delete(new(actions_model.ActionRunner))
			require.NoError(t, err)
			for typ, name := range map[packages_model.Type]string{packages_model.TypeContainer: anorak_model.FleetImagePackage, packages_model.TypeGeneric: "tool"} {
				if p, err := packages_model.GetPackageByName(ctx, 2, typ, name); err == nil {
					require.NoError(t, packages_service.RemovePackage(ctx, admin, p))
				}
			}
		})
		head := func() string {
			sha, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch)
			require.NoError(t, err)
			return sha
		}
		file := func(op, path, content string) *files_service.ChangeRepoFile {
			return &files_service.ChangeRepoFile{Operation: op, TreePath: path, ContentReader: strings.NewReader(content)}
		}
		change := func(doer *user_model.User, branch string, files ...*files_service.ChangeRepoFile) {
			_, err := files_service.ChangeRepoFiles(ctx, repo, doer, &files_service.ChangeRepoFilesOptions{OldBranch: repo.DefaultBranch, NewBranch: branch, Files: files})
			require.NoError(t, err)
		}
		merge := func(doer *user_model.User, branch string) {
			pr := &issues_model.PullRequest{HeadRepoID: repo.ID, BaseRepoID: repo.ID, HeadBranch: branch, BaseBranch: repo.DefaultBranch, HeadRepo: repo, BaseRepo: repo, Type: issues_model.PullRequestGitea}
			issue := &issues_model.Issue{RepoID: repo.ID, Title: "fleet " + branch, PosterID: doer.ID, Poster: doer, IsPull: true}
			require.NoError(t, pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{Repo: repo, Issue: issue, PullRequest: pr}))
			require.NoError(t, pull_service.Merge(ctx, pr.ID, doer, repo_model.MergeStyleMerge, "", "fleet "+branch, false))
		}
		applied := func() *anorak_model.FleetApply {
			a, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
			require.NoError(t, err)
			return a
		}
		goImage := func() string {
			spec, err := applied().LoadSpec()
			require.NoError(t, err)
			for _, st := range spec.Templates {
				if st.Name == "go" {
					return st.Image
				}
			}
			return ""
		}
		const goYAML = "labels: [go]\nimage: {from: golang:1.27, packages: [make], run: ['%s']}\nlifetime: long-lived\n"

		// an Apply of a recipe is approved, built once in the builder and applied by digest
		change(admin, "", file("create", "runners/fleet.yaml", "go: 1\n"), file("create", "runners/templates/go.yaml", strings.Replace(goYAML, "%s", "echo one", 1)))
		page := loginUser(t, "user1")
		page.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/actions/fleet/apply",
			map[string]string{"repo_id": "1", "commit": head(), "confirm_limits": "on"}), http.StatusSeeOther)
		assert.Contains(t, page.GetCookieFlashMessage().SuccessMsg, "Its images are being built")
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		require.Equal(t, 1, builder.count())
		first := goImage()
		require.True(t, strings.HasPrefix(first, "fleet.anorak.invalid/go@sha256:"), first)
		img := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetImage{Template: "go"})
		assert.Equal(t, []any{anorak_model.FleetImageReady, head(), map[string]string{"docker.io/library/golang:1.27": fakeBase}},
			[]any{img.State, img.CommitSHA, img.Bases})
		assert.Equal(t, "fleet.anorak.invalid/go@"+img.Digest, first)

		// the builder got no environment, secrets, credentials or other mounts
		b := builder.builds[0]
		assert.Equal(t, "{}", b.auth)
		assert.Contains(t, b.args, "--rm")
		assert.Contains(t, b.args, "--env-host=false")
		assert.Contains(t, b.args, "--http-proxy=false")
		var mounts []string
		for i, a := range b.args {
			assert.NotContains(t, []string{"-e", "--env", "--env-file", "--secret", "--volume", "--mount", "--privileged"}, a)
			if a == "-v" {
				_, inner, _ := strings.Cut(b.args[i+1], ":")
				mounts = append(mounts, ":"+inner)
			}
		}
		assert.Equal(t, []string{":/ctx:ro", ":/recipe/Containerfile:ro", ":/out"}, mounts)

		// only site admins see or pull it: the registry, package pages, lists and the API act as if it didn't exist
		fleetURL := "/v2/user2/" + anorak_model.FleetImagePackage
		anonToken := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/v2/token"), http.StatusOK), &struct {
			Token string `json:"token"`
		}{}).Token
		publicOnly := getTokenForLoggedInUser(t, page, auth_model.AccessTokenScopePublicOnly, auth_model.AccessTokenScopeReadPackage)
		var manifest oci.Manifest
		for _, ref := range []string{img.RecipeHash, img.Digest} {
			req := NewRequest(t, "GET", fleetURL+"/manifests/"+ref).AddBasicAuth("user1")
			req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json")
			resp := MakeRequest(t, req, http.StatusOK)
			assert.Equal(t, img.Digest, resp.Header().Get("Docker-Content-Digest"), ref)
			DecodeJSON(t, resp, &manifest)
		}
		require.NotEmpty(t, manifest.Layers)
		layer := string(manifest.Layers[0].Digest)
		for who, auth := range map[string]func(*RequestWrapper) *RequestWrapper{
			"anonymous":           func(r *RequestWrapper) *RequestWrapper { return r.AddTokenAuth("Bearer " + anonToken) },
			"the owner":           func(r *RequestWrapper) *RequestWrapper { return r.AddBasicAuth("user2") },
			"another user":        func(r *RequestWrapper) *RequestWrapper { return r.AddBasicAuth("user4") },
			"a public-only token": func(r *RequestWrapper) *RequestWrapper { return r.AddBasicAuth("user1", publicOnly) },
		} {
			for _, path := range []string{"/manifests/" + img.RecipeHash, "/manifests/" + img.Digest, "/blobs/" + layer, "/tags/list"} {
				MakeRequest(t, auth(NewRequest(t, "GET", fleetURL+path)), http.StatusNotFound)
			}
			MakeRequest(t, auth(NewRequest(t, "HEAD", fleetURL+"/manifests/"+img.Digest)), http.StatusNotFound)
			catalog := MakeRequest(t, auth(NewRequest(t, "GET", "/v2/_catalog")), http.StatusOK).Body.String()
			assert.NotContains(t, catalog, anorak_model.FleetImagePackage, who)
		}
		assert.Contains(t, MakeRequest(t, NewRequest(t, "GET", "/v2/_catalog").AddBasicAuth("user1"), http.StatusOK).Body.String(), "user2/"+anorak_model.FleetImagePackage)
		MakeRequest(t, NewRequest(t, "POST", fleetURL+"/blobs/uploads").AddBasicAuth("user1"), http.StatusForbidden)
		mount := MakeRequest(t, NewRequest(t, "POST", "/v2/user4/mine/blobs/uploads?mount="+layer+"&from=user2/"+anorak_model.FleetImagePackage).AddBasicAuth("user4"), http.StatusAccepted)
		assert.Empty(t, mount.Header().Get("Docker-Content-Digest"), "a fleet layer is never mounted for another user")

		pkgPage := "/user2/-/packages/container/" + anorak_model.FleetImagePackage + "/" + img.RecipeHash
		MakeRequest(t, NewRequest(t, "GET", pkgPage), http.StatusNotFound)
		page.MakeRequest(t, NewRequest(t, "GET", pkgPage), http.StatusOK)
		assert.NotContains(t, MakeRequest(t, NewRequest(t, "GET", "/user2/-/packages"), http.StatusOK).Body.String(), anorak_model.FleetImagePackage)
		assert.Contains(t, page.MakeRequest(t, NewRequest(t, "GET", "/user2/-/packages"), http.StatusOK).Body.String(), anorak_model.FleetImagePackage)
		MakeRequest(t, NewRequestWithBody(t, "PUT", "/api/packages/user2/generic/tool/1.0/tool.txt", strings.NewReader("ok")).AddBasicAuth("user2"), http.StatusCreated)
		user4Token := getUserToken(t, "user4", auth_model.AccessTokenScopeReadPackage)
		listed := MakeRequest(t, NewRequest(t, "GET", "/api/v1/packages/user2").AddTokenAuth(user4Token), http.StatusOK).Body.String()
		assert.Contains(t, listed, `"name":"tool"`, "other packages stay listed")
		assert.NotContains(t, listed, anorak_model.FleetImagePackage)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/packages/user2/container/"+anorak_model.FleetImagePackage+"/"+img.RecipeHash).AddTokenAuth(user4Token), http.StatusNotFound)
		adminToken := getTokenForLoggedInUser(t, page, auth_model.AccessTokenScopeWritePackage)
		assert.Contains(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/packages/user2").AddTokenAuth(adminToken), http.StatusOK).Body.String(), anorak_model.FleetImagePackage)

		// a build never replaces another image under its tag, and retention never deletes one
		other := filepath.Join(t.TempDir(), "other.tar")
		require.NoError(t, os.WriteFile(other, ociArchive([]byte("someone else's")), 0o600))
		_, err = anorak_service.FleetImages.Import(ctx, user2, admin, img.RecipeHash, other)
		assert.ErrorContains(t, err, "holds another image")
		uploads, err := packages_model.GetInternalVersionByNameAndVersion(ctx, 2, packages_model.TypeContainer, anorak_model.FleetImagePackage, "_upload")
		require.NoError(t, err)
		files, err := packages_model.GetFilesByVersionID(ctx, uploads.ID)
		require.NoError(t, err)
		assert.Empty(t, files, "no blob of the refused image stays readable")
		require.NoError(t, anorak_service.FleetImages.Delete(ctx, user2, img.RecipeHash, fakeBase))
		_, err = packages_model.GetVersionByNameAndVersion(ctx, 2, packages_model.TypeContainer, anorak_model.FleetImagePackage, img.RecipeHash)
		require.NoError(t, err, "a delete for another digest keeps the tag")

		// its runner loads it before taking a job (the server's own passes may run too)
		require.NoError(t, runners.FleetPass(ctx))
		require.NoError(t, runners.FleetPass(ctx))
		slot := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetSlot{Template: "go", Phase: anorak_model.FleetSlotReady})
		assert.Equal(t, first, slot.Image)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{ID: slot.RunnerID}).IsDisabled)
		assert.Contains(t, builder.loaded[slot.Key], `"io.containerd.image.name":"fleet.anorak.invalid/go:`)
		assert.Contains(t, builder.loaded[slot.Key], strings.TrimPrefix(img.Digest, "sha256:"))

		// an image the fleet uses survives an admin's delete and the owner's cleanup rules
		pkgAPI := "/api/v1/packages/user2/container/" + anorak_model.FleetImagePackage
		MakeRequest(t, NewRequest(t, "DELETE", pkgAPI+"/"+img.RecipeHash).AddTokenAuth(adminToken), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequest(t, "DELETE", pkgAPI).AddTokenAuth(adminToken), http.StatusUnprocessableEntity)
		rule, err := packages_model.InsertCleanupRule(ctx, &packages_model.PackageCleanupRule{OwnerID: 2, Type: packages_model.TypeContainer, Enabled: true, RemovePattern: ".*"})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, packages_model.DeleteCleanupRuleByID(context.Background(), rule.ID)) })
		require.NoError(t, packages_cleanup_service.ExecuteCleanupRules(ctx))
		_, err = packages_model.GetVersionByNameAndVersion(ctx, 2, packages_model.TypeContainer, anorak_model.FleetImagePackage, img.RecipeHash)
		require.NoError(t, err)

		_, err = anorak_service.FleetImages.Import(ctx, user2, admin, "unused", other)
		require.NoError(t, err)

		// a count change builds nothing; a non-admin's merge never builds; a recipe change builds once
		change(admin, "count", file("update", "runners/fleet.yaml", "go: 2\n"))
		merge(admin, "count")
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		assert.Equal(t, 1, builder.count())
		assert.Equal(t, first, goImage())
		assert.Equal(t, head(), applied().CommitSHA)
		change(user2, "user2", file("update", "runners/templates/go.yaml", strings.Replace(goYAML, "%s", "echo two", 1)))
		merge(user2, "user2")
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		assert.Equal(t, 1, builder.count(), "an unapproved commit never builds")
		assert.Equal(t, 1, unittest.GetCount(t, &anorak_model.FleetImage{}))
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), anorak_model.FleetNeedsLimits)
		require.NoError(t, err)
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		assert.Equal(t, 2, builder.count())
		assert.NotEqual(t, first, goImage(), "rolled out by its new digest")
		require.NoError(t, runners.FleetPass(ctx))
		unittest.AssertNotExistsBean(t, &anorak_model.FleetSlot{Image: first, Phase: anorak_model.FleetSlotReady}) // the old image's runner retires

		// a push during a build makes its approval stale: it's skipped and nothing is applied
		change(admin, "", file("update", "runners/templates/go.yaml", strings.Replace(goYAML, "%s", "echo three", 1)))
		stale := head()
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, stale, anorak_model.FleetNeedsLimits)
		require.NoError(t, err)
		builder.mu.Lock()
		builder.inBuild = func() {
			change(user2, "", file("update", "runners/fleet.yaml", "go: 1\n"))
			MakeRequest(t, NewRequest(t, "DELETE", pkgAPI+"/unused").AddTokenAuth(adminToken), http.StatusUnprocessableEntity) // its build still runs
		}
		builder.mu.Unlock()
		before := applied().ID
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		assert.Equal(t, 3, builder.count())
		assert.Equal(t, before, applied().ID)
		assert.Equal(t, anorak_model.FleetApplySkipped, unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{CommitSHA: stale}).State)

		// a stop mid-build: the leftover builder goes, the image is built again into its row and the apply resumes
		change(admin, "", file("update", "runners/templates/go.yaml", strings.Replace(goYAML, "%s", "echo four", 1)))
		fx.mu.Lock()
		fx.ps = "anorak-builder-0123456789ab"
		fx.mu.Unlock()
		from, err := imageref.Parse("golang:1.27")
		require.NoError(t, err)
		recipe := runnerfleet.Generated(&runnerfleet.Image{From: "golang:1.27", Packages: []string{"make"}, Run: []string{"echo four"}}, from, fakeBase)
		hash := runnerfleet.RecipeHash(runners.BuilderImage, runtime.GOARCH, "", recipe)
		cut := &anorak_model.FleetImage{RecipeHash: hash, Template: "go", CommitSHA: head(), State: anorak_model.FleetImageBuilding}
		require.NoError(t, anorak_model.InsertFleetImage(ctx, cut))
		require.NoError(t, db.Insert(ctx, &anorak_model.FleetApply{
			RepoID: repo.ID, CommitSHA: head(), DoerID: admin.ID, How: "apply",
			State: anorak_model.FleetApplyBuilding, Confirmed: anorak_model.FleetNeedsLimits,
		}))
		MakeRequest(t, NewRequest(t, "DELETE", pkgAPI+"/unused").AddTokenAuth(adminToken), http.StatusUnprocessableEntity) // not while it builds
		anorak_service.ClearFleetBuilds(ctx)
		assert.Contains(t, fx.called(), "podman rm --force --ignore anorak-builder-0123456789ab")
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		assert.Equal(t, 4, builder.count())
		assert.Equal(t, anorak_model.FleetImageReady, unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetImage{ID: cut.ID}).State)
		assert.Equal(t, head(), applied().CommitSHA)
		leftover := &anorak_model.FleetImage{RecipeHash: strings.Repeat("b", 64), Template: "go", CommitSHA: head(), State: anorak_model.FleetImageBuilding} // a cancelled build's row
		require.NoError(t, anorak_model.InsertFleetImage(ctx, leftover))
		MakeRequest(t, NewRequest(t, "DELETE", pkgAPI+"/unused").AddTokenAuth(adminToken), http.StatusNoContent) // an image nothing uses goes once nothing builds
		require.NoError(t, anorak_model.DeleteFleetImage(ctx, leftover.ID))

		// an image gone from the registry is built again by an Apply of the same commit
		cut = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetImage{ID: cut.ID})
		pv, err := packages_model.GetVersionByNameAndVersion(ctx, 2, packages_model.TypeContainer, anorak_model.FleetImagePackage, cut.RecipeHash)
		require.NoError(t, err)
		require.NoError(t, packages_service.DeletePackageVersionAndReferences(ctx, pv))
		assert.Contains(t, page.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK).Body.String(), "An image of the applied fleet is gone")
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), anorak_model.FleetNeedsLimits)
		require.NoError(t, err)
		require.NoError(t, anorak_service.FleetBuildPass(ctx))
		assert.Equal(t, 5, builder.count())
		_, err = packages_model.GetVersionByNameAndVersion(ctx, 2, packages_model.TypeContainer, anorak_model.FleetImagePackage, cut.RecipeHash)
		require.NoError(t, err)

		// links in a build context and downloads in a Containerfile are refused before anything builds
		change(admin, "", file("create", "runners/templates/cf.yaml", "labels: [cf]\nimage: {containerfile: Containerfile}\n"),
			file("create", "runners/templates/cf/Containerfile", "FROM alpine:3.22\nADD https://example.com/tool.tgz /opt/\n"))
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), anorak_model.FleetNeedsLimits)
		assert.ErrorContains(t, err, "runners/templates/cf/Containerfile:2: ADD https://example.com/tool.tgz: downloads aren't in the recipe hash")
		change(admin, "", file("update", "runners/templates/cf/Containerfile", "FROM alpine:3.22\nCOPY . /src\n"))
		linkCommit(t, repo, head(), "runners/templates/cf/deep/up", "../../../../../etc")
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), anorak_model.FleetNeedsLimits)
		assert.ErrorContains(t, err, "runners/templates/cf/deep/up: isn't a regular file: links and submodules aren't read here")
		assert.Equal(t, 5, builder.count())
	})
}

// linkCommit commits a symlink on top of parent, as ChangeRepoFiles can't
func linkCommit(t *testing.T, repo *repo_model.Repository, parent, path, target string) {
	idx := filepath.Join(t.TempDir(), "index")
	run := func(stdin string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = gitrepo.RepoLocalPath(repo)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+idx, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	run("", "read-tree", parent)
	blob := run(target, "hash-object", "-w", "--stdin")
	run("", "update-index", "--add", "--cacheinfo", "120000,"+blob+","+path)
	commit := run("a link", "commit-tree", run("", "write-tree"), "-p", parent)
	run("", "update-ref", "refs/heads/"+repo.DefaultBranch, commit)
}
