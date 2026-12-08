// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	anorak_service "gitea.dev/services/anorak"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakPipelinesTab(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		codeRepo, ciRepo, ciSHA := newAnorakRepos(t, user2, "builder", map[string]string{
			"pipelines/main.yaml":            "on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps: [{run: make}]\n  deploy:\n    needs: build\n    uses: ./pipelines/deploy.yaml\n",
			"pipelines/deploy.yaml":          "on: workflow_call\njobs:\n  go:\n    runs-on: pmox-runner\n    steps: [{run: make}]\n",
			"pipelines/broken.yaml":          "jobs: [\n",
			"pipelines/raw.yaml":             "on: workflow_call\njobs:\n  d:\n    uses: pipelines/deploy.yaml\n",
			"nodes/review.yaml":              "name: review\n",
			"top.yaml":                       "on: workflow_call\njobs:\n  t:\n    runs-on: pmox-runner\n    steps: [{run: make}]\n",
			"team-a/build.yaml":              "on: workflow_call\njobs:\n  b:\n    uses: ./pipelines/deploy.yaml\n",
			"java/test.yml":                  "on: workflow_call\njobs:\n  t:\n    runs-on: pmox-runner\n    steps: [{run: mvn test}]\n",
			"config/settings.yaml":           "retries: 3\n",
			".gitea/workflows/self-lint.yml": "on: push\njobs:\n  l:\n    runs-on: pmox-runner\n    steps: [{run: make lint}]\n",
		})
		session := loginUser(t, user2.Name)
		base := "/" + ciRepo.FullName() + "/pipelines"
		type graphBody struct {
			Ref    anorak_service.PipelineRef
			Graph  *pipeline.Graph
			Errors []pipeline.Finding
		}
		graph := func(query string, status int) graphBody {
			resp := session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/graph?"+query), status)
			var body graphBody
			if status == http.StatusOK {
				DecodeJSON(t, resp, &body)
			}
			return body
		}

		t.Run("code repo URLs still redirect", func(t *testing.T) {
			for from, to := range map[string]string{"/pipelines/graph?x=1": "/pipelines?x=1", "/pipelines/runs/5?page=2": "/triggers/runs/5?page=2"} {
				resp := session.MakeRequest(t, NewRequest(t, http.MethodGet, "/"+codeRepo.FullName()+from), http.StatusFound)
				assert.Equal(t, "/"+codeRepo.FullName()+to, resp.Header().Get("Location"), from)
			}
		})

		t.Run("graph", func(t *testing.T) {
			body := graph("file=pipelines/main.yaml", http.StatusOK)
			assert.Equal(t, anorak_service.PipelineRef{Type: "branch", Name: "main", Commit: ciSHA}, body.Ref)
			require.NotNil(t, body.Graph)
			require.Len(t, body.Graph.Nodes, 2)
			assert.Equal(t, pipeline.KindWorkflow, body.Graph.Nodes[1].Kind)
			assert.Empty(t, body.Errors)

			body = graph("file=pipelines/broken.yaml", http.StatusOK)
			assert.Nil(t, body.Graph, "not YAML a graph can be read from")
			assert.Len(t, body.Errors, 1)

			assert.Equal(t, ciSHA, graph("ref_type=commit&ref="+ciSHA+"&file=pipelines/main.yaml", http.StatusOK).Ref.Commit)
		})

		t.Run("what isn't there is a 404", func(t *testing.T) {
			for _, q := range []string{
				"file=pipelines/missing.yaml", "file=pipelines/../README.md", "file=README.md", "file=./pipelines/main.yaml",
				"ref_type=commit&ref=main&file=pipelines/main.yaml", "ref_type=branch&ref=main~1&file=pipelines/main.yaml",
				"ref_type=other&ref=main&file=pipelines/main.yaml", "ref_type=branch&ref=nope&file=pipelines/main.yaml",
			} {
				graph(q, http.StatusNotFound)
			}
			session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/nope"), http.StatusNotFound)
		})

		t.Run("a branch and a tag of the same name stay apart", func(t *testing.T) {
			testCreateFileInBranch(t, user2, ciRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "v1"}, map[string]string{"pipelines/new.yaml": "on: workflow_call\njobs: {}\n"})
			require.NoError(t, release_service.CreateNewTag(t.Context(), user2, ciRepo, "main", "v1", ""))
			graph("ref_type=branch&ref=v1&file=pipelines/new.yaml", http.StatusOK)
			graph("ref_type=tag&ref=v1&file=pipelines/new.yaml", http.StatusNotFound)
		})

		t.Run("an annotated tag resolves to its commit, and its own ID isn't a commit", func(t *testing.T) {
			require.NoError(t, release_service.CreateNewTag(t.Context(), user2, ciRepo, ciSHA, "v2", "annotated"))
			assert.Equal(t, ciSHA, graph("ref_type=tag&ref=v2&file=pipelines/main.yaml", http.StatusOK).Ref.Commit)
			gitRepo, err := git.OpenRepository(t.Context(), ciRepo)
			require.NoError(t, err)
			defer gitRepo.Close()
			tagID, err := gitRepo.GetRefCommitID(t.Context(), git.TagPrefix+"v2")
			require.NoError(t, err)
			require.NotEqual(t, ciSHA, tagID, "an annotated tag has an object of its own")
			graph("ref_type=commit&ref="+tagID+"&file=pipelines/main.yaml", http.StatusNotFound)

			commit, err := gitRepo.GetCommit(t.Context(), ciSHA)
			require.NoError(t, err)
			cmd := exec.Command("git", "tag", "a-tree", commit.TreeID.String())
			cmd.Dir = gitrepo.RepoLocalPath(ciRepo)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			graph("ref_type=tag&ref=a-tree&file=pipelines/main.yaml", http.StatusNotFound)
		})

		t.Run("file list", func(t *testing.T) {
			files, err := anorak_service.ListPipelineFiles(t.Context(), ciRepo, ciSHA)
			require.NoError(t, err)
			var paths []string
			for _, f := range files.Files {
				paths = append(paths, f.Path)
			}
			assert.Equal(t, []string{"top.yaml", "java/test.yml", "pipelines/broken.yaml", "pipelines/deploy.yaml", "pipelines/main.yaml", "pipelines/raw.yaml", "team-a/build.yaml"}, paths,
				"the root first, then by folder; not workflow folders, nodes/ or YAML without jobs:")
			var folders []string
			for _, f := range anorak_service.Folders(files.Files) {
				folders = append(folders, f.Folder)
			}
			assert.Equal(t, []string{"", "java", "pipelines", "team-a"}, folders)
			assert.True(t, files.Files[2].Broken)
			assert.Equal(t, map[string][]string{"pipelines/deploy.yaml": {"pipelines/main.yaml", "team-a/build.yaml"}}, files.CalledBy, "raw.yaml's uses: has no ./, so it calls nothing")
			assert.Equal(t, 1, files.NodeFiles)
			assert.Zero(t, files.More)
			assert.False(t, files.CalledByPartial)

			_, plain, plainSHA := newAnorakRepos(t, user2, "builder-plain", map[string]string{"pipelines": "a file, not a folder", "nodes": "also a file"})
			files, err = anorak_service.ListPipelineFiles(t.Context(), plain, plainSHA)
			require.NoError(t, err)
			assert.Empty(t, files.Files)
			assert.Zero(t, files.NodeFiles)
		})

		t.Run("page and node page", func(t *testing.T) {
			body := session.MakeRequest(t, NewRequest(t, http.MethodGet, base), http.StatusOK).Body.String()
			assert.Contains(t, body, `id="pipeline-graph"`, "the first file opens")
			assert.Contains(t, body, "nodes/")
			assert.Contains(t, body, `<div class="pb-folder" data-folder="team-a">team-a/</div>`)
			body = session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"?file=pipelines/missing.yaml"), http.StatusOK).Body.String()
			assert.Contains(t, body, "pipelines/missing.yaml isn")
			session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"?file=../x.yaml"), http.StatusNotFound)
			resp := session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/ref/branch/feature/a+b&c"), http.StatusFound)
			assert.Equal(t, base+"?ref_type=branch&ref=feature%2Fa%2Bb%26c", resp.Header().Get("Location"), "the branch picker's path form, escaped into the query")

			body = session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/pipelines/main.yaml/deploy"), http.StatusOK).Body.String()
			assert.Contains(t, body, "uses: ./pipelines/deploy.yaml", "the node's own YAML")
			session.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/pipelines/main.yaml/ghost?ref_type=commit&ref="+ciSHA), http.StatusNotFound) // a writer on a branch gets a node of their draft instead
		})

		t.Run("runner templates", func(t *testing.T) {
			admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
			_, fleetRepo, fleetSHA := newAnorakRepos(t, admin, "fleet537", map[string]string{
				"runners/fleet.yaml":          "go: 1\nrust: 1\n",
				"runners/templates/go.yaml":   "labels: [go, linux]\nimage: {from: golang:1.27}\n",
				"runners/templates/rust.yaml": "labels: [rust]\nimage: {from: rust:1}\n",
			})
			fleetRepo.IsPrivate = true
			require.NoError(t, repo_service.UpdateRepository(t.Context(), fleetRepo, true))
			require.NoError(t, anorak_model.SetFleetRepoID(t.Context(), 0, fleetRepo.ID))
			require.NoError(t, db.Insert(t.Context(), &anorak_model.FleetApply{
				RepoID: fleetRepo.ID, CommitSHA: fleetSHA, How: anorak_model.FleetHowMerge, State: anorak_model.FleetApplyApplied,
				Spec: `{"templates":[{"name":"go","labels":["go","linux"],"policy":{"repos":[1]}}]}`,
			}))
			t.Cleanup(func() {
				require.NoError(t, anorak_model.SetFleetRepoID(context.Background(), 0, 0))
				require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.FleetApply)))
			})
			testCreateFileInBranch(t, user2, ciRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
				"pipelines/fleet.yaml": "on: workflow_call\njobs:\n  a:\n    runs-on: [Linux, go]\n    steps: [{run: make}]\n  b:\n    runs-on: rust\n    steps: [{run: make}]\n  c:\n    runs-on: node\n    steps: [{run: make}]\n",
			})
			type fleetBody struct {
				Warnings []pipeline.Finding
				Fleet    *anorak_service.PipelineFleet
			}
			fleetOf := func(s *TestSession) fleetBody {
				var body fleetBody
				DecodeJSON(t, s.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/graph?file=pipelines/fleet.yaml"), http.StatusOK), &body)
				return body
			}

			body := fleetOf(session)
			require.NotNil(t, body.Fleet)
			assert.Equal(t, "go", body.Fleet.Templates["go"].Name, "template names go to every pipeline viewer")
			assert.Empty(t, body.Fleet.TemplateLink, "the fleet repo is private: no links into it")
			assert.False(t, body.Fleet.Admin)
			var anon fleetBody
			DecodeJSON(t, MakeRequest(t, NewRequest(t, http.MethodGet, base+"/graph?file=pipelines/fleet.yaml"), http.StatusOK), &anon)
			assert.Equal(t, body.Fleet, anon.Fleet, "signed out sees what a non-reader sees")
			assert.True(t, slices.ContainsFunc(body.Warnings, func(f pipeline.Finding) bool {
				return f.Field == "jobs.c.runs-on" && f.Code == pipeline.CodeNoRunner && f.Label == "node"
			}), "%v", body.Warnings)

			require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), fleetRepo, user2, perm.AccessModeRead))
			body = fleetOf(session)
			assert.Equal(t, anorak_service.PipelineFleetTemplate{Name: "go", Labels: []string{"go", "linux"}, Restricted: true}, body.Fleet.Templates["linux"])
			assert.Equal(t, "/"+fleetRepo.FullName()+"/src/commit/"+fleetSHA+"/runners/templates/{name}.yaml", body.Fleet.TemplateLink)
			assert.Empty(t, body.Fleet.CreateLink, "the Fleet editor is for site admins")

			adminSession := loginUser(t, admin.Name)
			body = fleetOf(adminSession)
			assert.Equal(t, "/-/admin/actions/fleet/edit", body.Fleet.CreateLink)
			assert.Equal(t, map[string]string{"rust": "rust"}, body.Fleet.Pending, "in the fleet repo, not applied")
			page := adminSession.MakeRequest(t, NewRequest(t, http.MethodGet, base+"/pipelines/fleet.yaml/c"), http.StatusOK).Body.String()
			assert.True(t, strings.Contains(page, "create_link") && strings.Contains(page, "runs_on_labels"), "the node page's editor knows the fleet and the job's labels")
		})

		t.Run("needs code read on the pipeline repo", func(t *testing.T) {
			ciRepo.IsPrivate = true
			require.NoError(t, repo_service.UpdateRepository(t.Context(), ciRepo, true))
			MakeRequest(t, NewRequest(t, http.MethodGet, base+"/graph?file=pipelines/main.yaml"), http.StatusNotFound)
		})
	})
}
