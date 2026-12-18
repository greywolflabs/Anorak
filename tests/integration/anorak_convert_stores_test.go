// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakConvertOwnStores turns hidden pipeline stores into ordinary pipeline repositories, as the upgrade does at
// startup, and compares what every person and anonymous can do in each with what the store gave them through its code
// repo: user2/solo's store (admins put changes live), acme/app's (writers promote), acme/mixed's, whose teams' access
// ordinary team rows can't copy, so their people get it by name, acme/tracker's, with Issues turned on by hand, and
// user2/open's, public with Code off, which nobody but its owner read, and user2/dark's and acme/off's, private with Code
// off, whose writers read nothing either.
func TestAnorakConvertOwnStores(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		ownerToken := getTokenForLoggedInUser(t, loginUser(t, "user2"), auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
		apiAs := func(method, path string, body any, status int) json.Decoder {
			req := NewRequestWithJSON(t, method, path, body).AddTokenAuth(ownerToken)
			if body == nil {
				req = NewRequest(t, method, path).AddTokenAuth(ownerToken)
			}
			return json.NewDecoder(MakeRequest(t, req, status).Body)
		}
		repoOf := func(owner, name string) *repo_model.Repository {
			return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: owner, LowerName: name})
		}
		team := func(org, name, permission string, units map[string]string, member string, repos ...string) *organization.Team {
			var tm api.Team
			require.NoError(t, apiAs("POST", "/api/v1/orgs/"+org+"/teams", map[string]any{"name": name, "permission": permission, "units_map": units}, http.StatusCreated).Decode(&tm))
			apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/members/%s", tm.ID, member), nil, http.StatusNoContent)
			for _, r := range repos {
				apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/%s/%s", tm.ID, org, r), nil, http.StatusNoContent)
			}
			return unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: tm.ID})
		}
		both := func(mode string) map[string]string {
			return map[string]string{"repo.code": mode, "repo.pulls": mode}
		}

		apiAs("POST", "/api/v1/user/repos", map[string]any{"name": "solo", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		for user, mode := range map[string]string{"user4": "write", "user5": "read", "user8": "admin"} {
			apiAs("PUT", "/api/v1/repos/user2/solo/collaborators/"+user, map[string]any{"permission": mode}, http.StatusNoContent)
		}
		apiAs("POST", "/api/v1/orgs", map[string]any{"username": "acme"}, http.StatusCreated)
		apiAs("POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "app", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		apiAs("POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "mixed", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		teams := []*organization.Team{
			team("acme", "writers", "write", both("write"), "user4", "app"),
			team("acme", "readers", "read", both("read"), "user5", "app"),
			team("acme", "admins", "admin", nil, "user8", "app"),
			team("acme", "all", "read", both("read"), "user9", "app"),
		}
		teams = append(teams, team("acme", "wide", "write", both("read"), "user10", "app")) // user10 is also a read collaborator
		team("acme", "reviewers", "read", map[string]string{"repo.code": "read", "repo.pulls": "write"}, "user11", "mixed")
		team("acme", "coders", "read", map[string]string{"repo.code": "write", "repo.pulls": "read"}, "user12", "mixed") // the same access, but the store's lists followed Code
		apiAs("POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "tracker", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		apiAs("PUT", "/api/v1/repos/acme/app/collaborators/user10", map[string]any{"permission": "read"}, http.StatusNoContent) // an outside collaborator
		require.NoError(t, anorak_model.SetWritersPromote(ctx, repoOf("acme", "app").OwnerID, repoOf("acme", "app").ID, true))

		apiAs("POST", "/api/v1/user/repos", map[string]any{"name": "open", "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		apiAs("POST", "/api/v1/user/repos", map[string]any{"name": "dark", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		apiAs("PUT", "/api/v1/repos/user2/dark/collaborators/user4", map[string]any{"permission": "write"}, http.StatusNoContent)
		apiAs("POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "off", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
		team("acme", "offwriters", "write", both("write"), "user9", "off")
		apiAs("PUT", "/api/v1/repos/acme/off/collaborators/user5", map[string]any{"permission": "write"}, http.StatusNoContent)
		solo, app, mixed, tracker, open := repoOf("user2", "solo"), repoOf("acme", "app"), repoOf("acme", "mixed"), repoOf("acme", "tracker"), repoOf("user2", "open")
		dark, off := repoOf("user2", "dark"), repoOf("acme", "off")
		_, err := db.GetEngine(ctx).In("repo_id", open.ID, dark.ID, off.ID).And("type = ?", unit.TypeCode).Delete(new(repo_model.RepoUnit)) // Code off
		require.NoError(t, err)
		stores := map[string]*repo_model.Repository{}
		for _, code := range []*repo_model.Repository{solo, app, mixed, tracker, open, dark, off} {
			stores[code.Name] = legacyPipelineStore(t, user2, code)
		}
		apiAs("PATCH", "/api/v1/repos/acme/tracker-ci", map[string]any{"has_issues": true}, http.StatusOK)                                     // turned on by hand
		require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: stores["solo"].ID, UserID: 10, Mode: perm_model.AccessModeWrite})) // from before it was a store: it gave nothing
		require.NoError(t, access_model.RecalculateAccesses(ctx, stores["solo"]))
		const pipeline = "on:\n  push:\n  workflow_call:\nanorak:\n  runs-here: true\njobs:\n  triage:\n    runs-on: x\n    steps:\n      - run: echo triage\n"
		_, err = files_service.ChangeRepoFiles(ctx, stores["solo"], user2, &files_service.ChangeRepoFilesOptions{
			OldBranch: "main", Message: "triage", Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "triage.yaml", ContentReader: strings.NewReader(pipeline)}},
		})
		require.NoError(t, err)
		require.NoError(t, anorak_model.InsertTrigger(ctx, &anorak_model.Trigger{ // the row the store's sync wrote in its code repo
			OwnerID: solo.OwnerID, RepoID: solo.ID, Name: "triage", CIRepoID: stores["solo"].ID, CIRefType: anorak_model.CIRefBranch, Stages: [][]string{{"triage.yaml"}},
			Params: map[string]any{}, Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, File: "triage.yaml", CreatedBy: 2,
		}))
		_, err = anorak_model.AddCILink(ctx, app.ID, stores["solo"].ID, 2) // another repo uses it
		require.NoError(t, err)
		codeRows := func() []*anorak_model.Trigger {
			rows, err := anorak_model.ListTriggers(ctx, solo.ID)
			require.NoError(t, err)
			return rows
		}
		require.Len(t, codeRows(), 1)
		rowBefore := *codeRows()[0]

		people := []int64{0, 2, 4, 5, 8, 9, 10, 11, 12, 29}
		writersPromote := map[string]bool{"app": true}
		codes := map[string]*repo_model.Repository{"solo": solo, "app": app, "mixed": mixed, "tracker": tracker, "open": open, "dark": dark, "off": off}
		type grant struct {
			code, pulls perm_model.AccessMode
			promote     bool
		}
		permOf := func(repo *repo_model.Repository, uid int64) access_model.Permission {
			var doer *user_model.User
			if uid != 0 {
				doer = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: uid})
			}
			perm, err := access_model.GetIndividualUserRepoPermission(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID}), doer)
			require.NoError(t, err)
			return perm
		}
		// storeGave is what the store of name gave uid, from their access to its code repo
		storeGave := func(name string, uid int64) grant {
			p := permOf(codes[name], uid)
			c, promote := anorak_service.StoreRule(p, unit.TypeCode, writersPromote[name])
			pulls, _ := anorak_service.StoreRule(p, unit.TypePullRequests, writersPromote[name])
			return grant{c, pulls, promote}
		}
		gives := func(name string, uid int64) grant {
			p := permOf(stores[name], uid)
			return grant{p.UnitAccessMode(unit.TypeCode), p.UnitAccessMode(unit.TypePullRequests), p.CanPromote()}
		}

		t.Run("RestartHalfWay", func(t *testing.T) {
			defer test.MockVariableValue(&anorak_service.ConvertStoreFault, func(step string) error {
				return util.Iif(step == "access", errors.New("stopped"), nil)
			})()
			anorak_service.ConvertOwnStores(ctx)
			for name, store := range stores {
				id, err := anorak_model.CreatedFor(ctx, store.ID)
				require.NoError(t, err)
				assert.NotZero(t, id, "%s is still a store", name)
				assert.Equal(t, grant{}, gives(name, 4), "%s stays locked", name)
			}
			unittest.AssertNotExistsBean(t, &repo_model.Collaboration{RepoID: stores["solo"].ID, UserID: 4})
		})

		t.Run("Convert", func(t *testing.T) {
			defer test.MockVariableValue(&anorak_service.ConvertStoreFault, func(step string) error {
				return util.Iif(step == "converted", errors.New("stopped before the self sync"), nil)
			})()
			anorak_service.ConvertOwnStores(ctx)
			for name, store := range stores {
				id, err := anorak_model.CreatedFor(ctx, store.ID)
				require.NoError(t, err)
				assert.Zero(t, id, name)
				hidden, err := repo_model.IsHiddenRepo(ctx, store.ID)
				require.NoError(t, err)
				assert.False(t, hidden, name)
				for _, uid := range people {
					was, is := storeGave(name, uid), gives(name, uid)
					assert.LessOrEqual(t, is.code, was.code, "%s, user %d: Code", name, uid)
					assert.LessOrEqual(t, is.pulls, was.pulls, "%s, user %d: Pull requests", name, uid)
					assert.False(t, is.promote && !was.promote, "%s, user %d puts changes live only if they did", name, uid)
					if name != "tracker" {
						assert.Equal(t, was, is, "%s, user %d: the same access", name, uid)
					}
				}
			}
			for _, row := range []struct {
				name string
				want bool
			}{{"solo", true}, {"app", false}} {
				only, err := adminsLiveOf(t, stores[row.name].ID)
				require.NoError(t, err)
				assert.Equal(t, row.want, only, row.name)
			}
			unittest.AssertNotExistsBean(t, &repo_model.Collaboration{RepoID: stores["solo"].ID, UserID: 10}) // the old row went
			link := unittest.AssertExistsAndLoadBean(t, &anorak_model.CILink{RepoID: solo.ID, CIRepoID: stores["solo"].ID})
			assert.Zero(t, link.CreatedBy, "rows written as whoever moves production, as before")
			unittest.AssertExistsAndLoadBean(t, &anorak_model.CILink{RepoID: app.ID, CIRepoID: stores["solo"].ID}) // its other user keeps it
			for _, tm := range teams {
				n, err := db.GetEngine(ctx).Where("team_id = ?", tm.ID).Count(new(organization.TeamRepo))
				require.NoError(t, err)
				assert.EqualValues(t, n, unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: tm.ID}).NumRepos, tm.Name)
			}
			unittest.AssertNotExistsBean(t, &system_model.Notice{}, builder.Like{"description", "user2/solo-ci, the pipeline store"})
			unittest.AssertNotExistsBean(t, &system_model.Notice{}, builder.Like{"description", "acme/app-ci, the pipeline store"})

			repoTeams, err := organization.GetRepoTeams(ctx, mixed.OwnerID, stores["mixed"].ID)
			require.NoError(t, err)
			for _, tm := range repoTeams {
				assert.NotContains(t, []string{"reviewers", "coders"}, tm.Name, "a team the store's access can't be copied to is left off")
			}
			unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: stores["mixed"].ID, UserID: 11, Mode: perm_model.AccessModeRead})
			unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: stores["mixed"].ID, UserID: 12, Mode: perm_model.AccessModeWrite})
			notice := unittest.AssertExistsAndLoadBean(t, &system_model.Notice{}, builder.Like{"description", "acme/mixed-ci, the pipeline store of acme/mixed, is now an ordinary pipeline repository"})
			assert.Contains(t, notice.Description, "coders")
			assert.Contains(t, notice.Description, "reviewers")
			assert.Contains(t, notice.Description, "user11")
			assert.Contains(t, notice.Description, "user12")
			notice = unittest.AssertExistsAndLoadBean(t, &system_model.Notice{}, builder.Like{"description", "acme/tracker-ci, the pipeline store of acme/tracker"})
			assert.Contains(t, notice.Description, "turned off issues")
			notice = unittest.AssertExistsAndLoadBean(t, &system_model.Notice{}, builder.Like{"description", "user2/open-ci, the pipeline store of user2/open"})
			assert.Contains(t, notice.Description, "has Code turned off")
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: stores["open"].ID}).IsPrivate, "the public never read it")
			notice = unittest.AssertExistsAndLoadBean(t, &system_model.Notice{}, builder.Like{"description", "user2/dark-ci, the pipeline store of user2/dark"})
			assert.Contains(t, notice.Description, "user4 read the code repository but get nothing here, as before")
			notice = unittest.AssertExistsAndLoadBean(t, &system_model.Notice{}, builder.Like{"description", "acme/off-ci, the pipeline store of acme/off"})
			assert.Contains(t, notice.Description, "teams offwriters were left off, as they gave nothing with Code turned off")
			assert.Contains(t, notice.Description, "user5, user9 read the code repository")
			assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: stores["tracker"].ID}).UnitEnabled(ctx, unit.TypeIssues))
		})

		t.Run("RunsHereStartsOff", func(t *testing.T) {
			require.NoError(t, anorak_service.ReconcileStartRules(ctx))
			var rows []*anorak_model.Trigger
			require.NoError(t, db.GetEngine(ctx).Where("repo_id = ?", stores["solo"].ID).Find(&rows))
			require.Len(t, rows, 1, "its runs-here rule, ignored in the store")
			assert.False(t, rows[0].Enabled)
			starts, err := anorak_model.RunsHereStartsOff(ctx, stores["solo"].ID)
			require.NoError(t, err)
			assert.False(t, starts, "only its first rows")
			require.Len(t, codeRows(), 1)
			assert.Equal(t, rowBefore.ID, codeRows()[0].ID)
			assert.Equal(t, rowBefore.Enabled, codeRows()[0].Enabled)
		})

		t.Run("FleetUntouched", func(t *testing.T) {
			apiAs("POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "fleetcode", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated)
			fleetStore := legacyPipelineStore(t, user2, repoOf("acme", "fleetcode"))
			old, err := anorak_model.GetFleetRepoID(ctx, 0)
			require.NoError(t, err)
			defer func() { require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, old)) }()
			require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, fleetStore.ID))
			anorak_service.ConvertOwnStores(ctx)
			id, err := anorak_model.CreatedFor(ctx, fleetStore.ID)
			require.NoError(t, err)
			assert.NotZero(t, id, "the fleet repo a store became isn't converted")
			pending, err := putlive.Pending(ctx, fleetStore.ID)
			require.NoError(t, err)
			assert.False(t, pending, "nor locked")
		})

		t.Run("SwitchOnSettings", func(t *testing.T) {
			defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
			owner := loginUser(t, "user2")
			page := owner.MakeRequest(t, NewRequest(t, "GET", "/user2/solo-ci/settings/pipelines"), http.StatusOK).Body.String()
			assert.Contains(t, page, `name="admins_put_live" value="true"`)
			loginUser(t, "user4").MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/solo-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false"}), http.StatusNotFound)
			only, err := adminsLiveOf(t, stores["solo"].ID)
			require.NoError(t, err)
			assert.True(t, only, "a writer can't change it")
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/solo-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false"}), http.StatusOK)
			unittest.AssertExistsAndLoadBean(t, &audit_model.Event{Action: audit_model.RepositoryAnorakPipelineWritersLive})
			perm, err := access_model.GetIndividualUserRepoPermission(ctx, stores["solo"], unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
			require.NoError(t, err)
			assert.True(t, perm.CanPromote(), "everyone who can change it puts changes live now")
			assert.Equal(t, perm_model.AccessModeWrite, perm.UnitAccessMode(unit.TypePullRequests))
		})
	})
}

func adminsLiveOf(t *testing.T, repoID int64) (bool, error) {
	return db.GetEngine(t.Context()).Table(new(anorak_model.PipelineRepo)).Where("repo_id = ? AND admins_put_live = ?", repoID, true).Exist()
}
