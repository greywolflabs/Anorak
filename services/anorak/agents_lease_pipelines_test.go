// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/actions"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
	"xorm.io/builder"
)

// TestAgentLeasePipelines: an attempt lists and reads its repo's pipelines as its turn's driver, the params only for a
// driver who may run or edit one, and removes a trigger as an admin driver in a build turn; their runs come with a
// failed job's last log lines only for a driver who may read Actions; a CI repo has none, and a stale lease is fenced.
func TestAgentLeasePipelines(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.PipelineRepo), new(anorak_model.Trigger), new(anorak_model.Run)))
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // user2/repo2, the task repo's owner's
	require.NoError(t, anorak_model.MarkPipelineRepo(f.ctx, ciRepo))
	debug := &anorak_model.Trigger{
		OwnerID: 2, RepoID: f.repo.ID, Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, Stages: [][]string{{"build.yaml"}},
		Params: map[string]any{"target": "prod"}, Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true, CreatedBy: 2,
	}
	manual := &anorak_model.Trigger{
		OwnerID: 2, RepoID: f.repo.ID, Name: "deploy", CIRepoID: 3, CIRefType: anorak_model.CIRefTag, CIRef: "v1", Stages: [][]string{{"deploy.yaml"}},
		Params: map[string]any{"env": "staging"}, Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, CreatedBy: 2,
	}
	require.NoError(t, anorak_model.InsertTrigger(f.ctx, debug))
	require.NoError(t, anorak_model.InsertTrigger(f.ctx, manual))
	run := &anorak_model.Run{OwnerID: 2, TriggerID: debug.ID, RepoID: f.repo.ID, CIRepoID: ciRepo.ID, Status: anorak_model.RunSuccess}
	require.NoError(t, db.Insert(f.ctx, run))

	// a code writer who isn't an admin drives the first task, the repo's owner the second
	runner := connectUser(t, f, 4)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "x", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	require.NoError(t, err)
	writer, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.True(t, writer.PipelineTools)
	assert.True(t, writer.PipelineRuns)
	assert.True(t, writer.PipelineCreate)
	f.create()
	admin, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	// the calls below stand for approved ones (TestCheckLeaseTool checks the cards)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": f.repo.ID}).Update(map[string]any{"permissions": `{"pipelines":"do"}`})
	require.NoError(t, err)

	gitIn := func(repo *repo_model.Repository, stdin string, args ...string) string {
		cmd := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(repo).WithStdinBytes([]byte(stdin))
		out, _, err := cmd.WithEnv(append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")).RunStdString(f.ctx)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	git := func(stdin string, args ...string) string { return gitIn(ciRepo, stdin, args...) }
	build := git("on: push\njobs:\n  job:\n    runs-on: x\n    steps:\n      - run: echo\n", "hash-object", "-w", "--stdin")
	deploy := git("on:\n  workflow_dispatch:\n    inputs:\n      env:\n        description: target\njobs:\n  job:\n    runs-on: x\n    steps:\n      - run: echo\n", "hash-object", "-w", "--stdin")
	commit := git("", "commit-tree", "-m", "ci", git("100644 blob "+build+"\tbuild.yaml\n100644 blob "+deploy+"\tdeploy.yaml\n", "mktree"))
	git("", "update-ref", "refs/tags/anorak-ci", commit) // a pipeline runs a tag, production or a version, never another branch
	defer git("", "update-ref", "-d", "refs/tags/anorak-ci")
	version := func(id int64) int64 {
		tr, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, id)
		require.NoError(t, err)
		return tr.Version
	}
	setMode := func(l *agent.Lease, mode agent.Phase) { // dispatching a build turn would push its branch through the server's hooks
		_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": l.Turn}).Update(map[string]any{"mode": mode})
		require.NoError(t, err)
	}
	toBuild := func(l *agent.Lease) { setMode(l, agent.PhaseBuild) }

	t.Run("admin", func(t *testing.T) {
		list, err := AgentLeasePipelines(f.ctx, runner, admin.Attempt, admin.Gen)
		require.NoError(t, err)
		require.Len(t, list.Pipelines, 2)
		build := list.Pipelines[0]
		assert.Equal(t, "build", build.Name)
		require.NotNil(t, build.Source.Repo)
		assert.Equal(t, "user2/repo2", *build.Source.Repo)
		assert.Equal(t, "build.yaml", build.Source.Pipelines)
		assert.Equal(t, "push", build.Triggers[0].ID)
		assert.Nil(t, build.Triggers[0].Branches, "a list leaves the settings out")
		require.NotNil(t, build.LastRun)
		assert.Equal(t, f.repo.HTMLURL()+"/triggers/runs/"+strconv.FormatInt(run.ID, 10), build.LastRun.URL)
		assert.Nil(t, list.Pipelines[1].Source.Repo, "another owner's pipeline repo is hidden")
		assert.Nil(t, list.Pipelines[1].LastRun)

		p, err := AgentLeasePipeline(f.ctx, runner, admin.Attempt, admin.Gen, debug.ID)
		require.NoError(t, err)
		assert.Equal(t, []string{"main"}, p.Triggers[0].Branches)
		assert.True(t, p.CanEdit)
		assert.True(t, p.CanRun, "without Run by hand too, as ▶ Run now")
		assert.False(t, p.Manual)
		assert.Equal(t, map[string]any{"target": "prod"}, p.Params)
		_, err = AgentLeasePipeline(f.ctx, runner, admin.Attempt, admin.Gen, manual.ID+100)
		assertAgentErr(t, err, "not_found")
	})

	t.Run("code writer", func(t *testing.T) {
		p, err := AgentLeasePipeline(f.ctx, runner, writer.Attempt, writer.Gen, debug.ID)
		require.NoError(t, err)
		assert.False(t, p.CanEdit)
		assert.True(t, p.CanRun, "without Run by hand too, as ▶ Run now")
		assert.Equal(t, map[string]any{"target": "prod"}, p.Params)
		p, err = AgentLeasePipeline(f.ctx, runner, writer.Attempt, writer.Gen, manual.ID)
		require.NoError(t, err)
		assert.True(t, p.Manual)
		assert.True(t, p.CanRun)
		assert.Equal(t, map[string]any{"env": "staging"}, p.Params)
	})

	t.Run("settings an event fills", func(t *testing.T) {
		filled := *debug
		filled.Events = []*anorak_model.EventConfig{{Type: "push", If: "github.ref_name != 'x'", Inputs: []string{"target=dev"}}}
		d := &pipelineDriver{repo: f.repo, driver: user4, perm: perm4}
		p, err := d.pipeline(f.ctx, &filled)
		require.NoError(t, err)
		assert.Equal(t, []string{"target=dev"}, p.Triggers[0].Inputs)
		d.perm = access_model.Permission{}
		p, err = d.pipeline(f.ctx, &filled)
		require.NoError(t, err)
		assert.Empty(t, p.Triggers[0].Inputs, "hidden with the params")
		assert.Equal(t, []string{"github.ref_name != 'x'"}, p.Triggers[0].If)
	})

	t.Run("remove", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		events := func(types ...string) []*anorak_model.EventConfig {
			evs := make([]*anorak_model.EventConfig, 0, len(types))
			for _, typ := range types {
				evs = append(evs, &anorak_model.EventConfig{Type: typ})
			}
			return evs
		}
		ci := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: "ci", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"build.yaml"}}, Params: map[string]any{}, Events: events("push", "release"), CreatedBy: 2}
		twice := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: "twice", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"build.yaml"}}, Events: events("push", "push"), CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, ci))
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, twice))
		remove := func(l *agent.Lease, id int64, typ string) (*agent.Pipeline, error) { // approved as the pipeline is now
			return AgentLeaseRemovePipelineTrigger(f.ctx, runner, l.Attempt, l.Gen, id, typ, version(id))
		}
		archive := func(archived bool) {
			_, err := db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_archived").Update(&repo_model.Repository{IsArchived: archived})
			require.NoError(t, err)
		}

		_, err := remove(admin, ci.ID, "release")
		assertAgentErr(t, err, "refused")
		assert.ErrorContains(t, err, "only in build turns")
		toBuild(writer)
		toBuild(admin)
		_, err = remove(writer, ci.ID, "release")
		assertAgentErr(t, err, "refused")
		assert.ErrorContains(t, err, "needs a repository admin")
		_, err = remove(admin, twice.ID, "push")
		assertAgentErr(t, err, "invalid")
		assert.ErrorContains(t, err, "edit it with Change pipeline on its page")
		_, err = remove(admin, ci.ID, "schedule")
		assertAgentErr(t, err, "invalid")
		archive(true)
		_, err = remove(admin, ci.ID, "release")
		archive(false)
		assert.Error(t, err, "an archived repo changes nothing")
		_, err = AgentLeaseRemovePipelineTrigger(f.ctx, runner, admin.Attempt, admin.Gen+1, ci.ID, "release", 0)
		assertAgentErr(t, err, "fenced")
		unittest.AssertCount(t, &anorak_model.TriggerHistory{TriggerID: ci.ID}, 0)

		p, err := remove(admin, ci.ID, "release")
		require.NoError(t, err)
		assert.Equal(t, []agent.PipelineTrigger{{ID: "push", Type: "push"}}, p.Triggers)
		assert.EqualValues(t, 1, p.Version)
		require.Len(t, p.History, 1)
		assert.Equal(t, agent.PipelineChange{Action: "update", At: p.History[0].At, Doer: "user2", Task: admin.Task, Fields: []string{"events"}}, p.History[0])
		_, err = remove(admin, ci.ID, "push")
		assert.ErrorContains(t, err, "at least one event", "the last one stays, as in the form")
		audits := auditEvents(t, f.repo.ID)
		require.NotEmpty(t, audits)
		assert.Equal(t, audit_model.RepositoryAnorakTriggerAgentUpdate, audits[len(audits)-1].Action)
		assert.Contains(t, audits[len(audits)-1].Metadata, `"agent_task":`+strconv.FormatInt(admin.Task, 10))

		p, err = AgentLeasePipeline(f.ctx, runner, writer.Attempt, writer.Gen, ci.ID)
		require.NoError(t, err)
		history, err := json.Marshal(p.History)
		require.NoError(t, err)
		assert.Contains(t, string(history), `"fields":["events"]`)
		assert.NotContains(t, string(history), "release", "a code writer reads which fields changed, not their values")

		edited := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: "edited", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"build.yaml"}}, Params: map[string]any{}, Events: events("push", "release"), CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, edited))
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		card, err := AgentLeasePipeline(f.ctx, runner, admin.Attempt, admin.Gen, edited.ID) // what the approval card shows
		require.NoError(t, err)
		require.NoError(t, SetTriggerEnabled(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, edited.ID, true))
		read, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, edited.ID)
		require.NoError(t, err)
		assert.Equal(t, card.Version, read.Version, "enabling isn't an edit")
		opts := TriggerOptionsOf(read)
		opts.CancelOlder = true
		_, err = UpdateTrigger(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, edited.ID, opts) // the form saves while the card is shown
		require.NoError(t, err)
		_, err = UpdateTrigger(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, edited.ID, TriggerOptionsOf(read))
		require.ErrorIs(t, err, ErrTriggerChanged, "a form opened before that save")
		_, err = AgentLeaseRemovePipelineTrigger(f.ctx, runner, admin.Attempt, admin.Gen, edited.ID, "release", card.Version)
		assertAgentErr(t, err, "conflict")
		assert.ErrorContains(t, err, "changed since you approved")
		_, err = removeTriggerEvent(f.ctx, f.repo, TriggerChangeBy{Doer: user2, AgentTask: admin.Task}, read, "release")
		require.ErrorIs(t, err, ErrTriggerChanged, "built from a read before the save, as when it lands during the removal")
		now, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, edited.ID)
		require.NoError(t, err)
		assert.True(t, now.CancelOlder, "the edit survives")
		assert.True(t, now.Enabled)
		assert.Len(t, now.Events, 2, "and nothing was removed")
		assert.Equal(t, card.Version+1, now.Version)

		require.NoError(t, SetTriggerEnabled(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, edited.ID, false))
		p, err = AgentLeaseRemovePipelineTrigger(f.ctx, runner, admin.Attempt, admin.Gen, edited.ID, "release", now.Version)
		require.NoError(t, err)
		assert.False(t, p.Enabled, "a removal leaves enabled as it is")
		assert.Equal(t, now.Version+1, p.Version)
	})

	t.Run("change", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		toBuild(writer)
		pipe := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: "pipe", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"deploy.yaml"}}, Params: map[string]any{"env": "prod"}, Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, pipe))
		raw := func(s string) map[string]json.Value {
			var m map[string]json.Value
			require.NoError(t, json.Unmarshal([]byte(s), &m))
			return m
		}
		add := func(l *agent.Lease, typ, settings string) (*agent.Pipeline, error) { // approved as the pipeline is now
			return AgentLeaseAddPipelineTrigger(f.ctx, runner, l.Attempt, l.Gen, pipe.ID, agent.PipelineTriggerAddition{Type: typ, Settings: raw(settings)}, version(pipe.ID))
		}
		updateTrigger := func(l *agent.Lease, typ, settings string) (*agent.Pipeline, error) {
			return AgentLeaseUpdatePipelineTrigger(f.ctx, runner, l.Attempt, l.Gen, pipe.ID, typ, raw(settings), version(pipe.ID))
		}
		update := func(l *agent.Lease, fields string) (*agent.Pipeline, error) {
			return AgentLeaseUpdatePipeline(f.ctx, runner, l.Attempt, l.Gen, pipe.ID, raw(fields), version(pipe.ID))
		}
		types := func(p *agent.Pipeline) (ids []string) {
			for _, tr := range p.Triggers {
				ids = append(ids, tr.ID)
			}
			return ids
		}

		calls := func(l *agent.Lease) []error {
			return []error{
				func() error { _, err := add(l, "push", `{}`); return err }(),
				func() error { _, err := updateTrigger(l, "workflow_dispatch", `{}`); return err }(),
				func() error { _, err := update(l, `{"enabled":true}`); return err }(),
			}
		}
		for _, mode := range []agent.Phase{agent.PhasePlan, agent.PhaseReview} {
			setMode(admin, mode)
			for _, err := range calls(admin) {
				assertAgentErr(t, err, "refused")
				assert.ErrorContains(t, err, "only in build turns", mode)
			}
		}
		toBuild(admin)
		for _, err := range calls(writer) {
			assertAgentErr(t, err, "refused")
			assert.ErrorContains(t, err, "needs a repository admin")
		}
		unittest.AssertCount(t, &anorak_model.TriggerHistory{TriggerID: pipe.ID}, 0)

		p, err := add(admin, "push", `{"branches":["release/*"]}`)
		require.NoError(t, err)
		assert.Equal(t, []agent.PipelineTrigger{{ID: "push", Type: "push", Branches: []string{"release/*"}}, {ID: "workflow_dispatch", Type: "workflow_dispatch"}}, p.Triggers)
		assert.Empty(t, p.Warnings)
		triggers, err := ListTriggers(f.ctx, f.repo)
		require.NoError(t, err)
		i := slices.IndexFunc(triggers, func(tr *anorak_model.Trigger) bool { return tr.ID == pipe.ID })
		require.GreaterOrEqual(t, i, 0)
		assert.Equal(t, []string{"release/*"}, triggers[i].Events[0].Branches)
		for _, c := range []struct{ typ, settings, want string }{
			{"push", `{}`, "pipe already has a push trigger: change it with update_pipeline_trigger"},
			{"nope", `{}`, `type: unknown event type "nope"`},
			{"schedule", `{"cron":["not cron"]}`, "settings.cron[0]: invalid cron expression"},
			{"schedule", `{}`, "a schedule needs at least one cron expression"},
			{"pull_request", `{"branches":[]}`, "settings.branches: is empty: leave it out to match every branch"},
			{"pull_request", `{"branches":["main","  "]}`, "settings.branches: is empty"},
			{"release", `{"branches":null}`, "settings.branches: is not allowed for release"},
			{"pull_request", `{"labels":["deploy-preview"]}`, "settings.labels: only filters the labeled and unlabeled activity types"},
		} {
			_, err = add(admin, c.typ, c.settings)
			assertAgentErr(t, err, "invalid")
			assert.ErrorContains(t, err, c.want, c.typ)
		}
		p, err = add(admin, "schedule", `{"cron":["@every 1h"]}`)
		require.NoError(t, err)
		assert.Empty(t, p.Warnings)
		p, err = add(admin, "pull_request", `{"activity_types":["opened"],"branches":null}`)
		require.NoError(t, err)
		assert.Equal(t, []string{"push", "pull_request", "workflow_dispatch", "schedule"}, types(p), "in the registry's order")

		p, err = updateTrigger(admin, "push", `{"branches":[" main "],"paths":["src/**"]}`)
		require.NoError(t, err)
		assert.Equal(t, agent.PipelineTrigger{ID: "push", Type: "push", Branches: []string{"main"}, Paths: []string{"src/**"}}, p.Triggers[0], "trimmed as in the form")
		assert.Equal(t, []string{"events"}, p.History[0].Fields)
		entries, err := db.Find[anorak_model.TriggerHistory](f.ctx, anorak_model.FindTriggerHistoryOptions{ListOptions: db.ListOptions{Page: 1, PageSize: 1}, RepoID: f.repo.ID, TriggerID: pipe.ID})
		require.NoError(t, err)
		require.Len(t, entries, 1)
		changed := entries[0]
		assert.Contains(t, changed.Changes[0].Before, "release/*")
		assert.Contains(t, changed.Changes[0].After, `"branches":["main"]`)
		assert.Equal(t, admin.Task, changed.AgentTask)
		p, err = updateTrigger(admin, "push", `{"paths":null}`)
		require.NoError(t, err)
		assert.Equal(t, agent.PipelineTrigger{ID: "push", Type: "push", Branches: []string{"main"}}, p.Triggers[0], "null clears, left out keeps")
		p, err = updateTrigger(admin, "pull_request", `{"activity_types":null}`)
		require.NoError(t, err)
		assert.Equal(t, []string{"opened", "synchronize", "reopened"}, p.Triggers[1].ActivityTypes, "the defaults")
		for _, c := range []struct{ typ, settings, want string }{
			{"push", `{"branches":[]}`, "settings.branches: is empty: pass null to match every branch"},
			{"push", `{}`, "settings: give at least one setting to change"},
			{"schedule", `{"cron":null}`, "a schedule needs at least one cron expression"},
			{"release", `{"activity_types":null}`, "the pipeline has no release trigger"},
		} {
			_, err = updateTrigger(admin, c.typ, c.settings)
			assertAgentErr(t, err, "invalid")
			assert.ErrorContains(t, err, c.want)
		}
		p, err = updateTrigger(admin, "schedule", `{"cron":["0 3 * * *"]}`)
		require.NoError(t, err)
		assert.Empty(t, p.Warnings)

		before := version(pipe.ID)
		p, err = update(admin, `{"enabled":true}`)
		require.NoError(t, err)
		assert.True(t, p.Enabled)
		assert.Equal(t, before, p.Version, "enabling isn't an edit")
		assert.Equal(t, "enable", p.History[0].Action)
		audits := auditEvents(t, f.repo.ID)
		enabled := audits[len(audits)-1]
		assert.Equal(t, audit_model.RepositoryAnorakTriggerAgentUpdate, enabled.Action)
		assert.Contains(t, enabled.Metadata, `"agent_task":`+strconv.FormatInt(admin.Task, 10))
		assert.Contains(t, enabled.Metadata, `"after":{"enabled":"true"}`)

		recorded := unittest.GetCount(t, &anorak_model.TriggerHistory{TriggerID: pipe.ID})
		for _, noop := range []func() (*agent.Pipeline, error){
			func() (*agent.Pipeline, error) { return updateTrigger(admin, "push", `{"branches":["main"]}`) },
			func() (*agent.Pipeline, error) { return update(admin, `{"enabled":true,"cancel_older":false}`) },
			func() (*agent.Pipeline, error) { return update(admin, `{"enabled":true}`) },
		} {
			p, err = noop()
			require.NoError(t, err)
			assert.Equal(t, before, p.Version, "a change that changes nothing leaves the version")
		}
		unittest.AssertCount(t, &anorak_model.TriggerHistory{TriggerID: pipe.ID}, recorded)
		assert.Len(t, auditEvents(t, f.repo.ID), len(audits), "and records nothing")

		card, err := AgentLeasePipeline(f.ctx, runner, admin.Attempt, admin.Gen, pipe.ID)
		require.NoError(t, err)
		read, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, pipe.ID)
		require.NoError(t, err)
		opts := TriggerOptionsOf(read)
		opts.CancelOlder = true
		_, err = UpdateTrigger(f.ctx, f.repo, TriggerChangeBy{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})}, pipe.ID, opts) // saved while the card is shown
		require.NoError(t, err)
		_, err = AgentLeaseUpdatePipeline(f.ctx, runner, admin.Attempt, admin.Gen, pipe.ID, raw(`{"enabled":false}`), card.Version)
		assertAgentErr(t, err, "conflict")
		read.Enabled = false
		ok, err := anorak_model.UpdateTriggerEnabledIfVersion(f.ctx, read, card.Version)
		require.NoError(t, err)
		assert.False(t, ok, "built from a read before the save, as when it lands during the write")
		now, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, pipe.ID)
		require.NoError(t, err)
		assert.True(t, now.Enabled, "nothing changed")
		assert.True(t, now.CancelOlder)
		before = now.Version

		for _, c := range []struct{ fields, want string }{
			{`{"manual":false}`, "manual: add or remove the workflow_dispatch trigger with add_pipeline_trigger or remove_pipeline_trigger"},
			{`{"name":null}`, "name: can't be null"},
			{`{"params":null}`, "params: can't be null"},
			{`{"source":null}`, "source: can't be null"},
			{`{"source":{"repo":null}}`, "source.repo: can't be null"},
			{`{"source":{"repo":"user3/nope"}}`, `source.repo: "user3/nope" is not a pipeline repository`},
			{`{"source":{"pipelines":"build.yaml"}}`, "params.env: is not a param of this pipeline (the source changed: pass params to replace them)"},
		} {
			_, err = update(admin, c.fields)
			assertAgentErr(t, err, "invalid")
			assert.ErrorContains(t, err, c.want)
		}
		p, err = update(admin, `{"cancel_older":false}`)
		require.NoError(t, err)
		assert.Equal(t, "pipe", p.Name, "left out, the name stays")
		assert.Equal(t, map[string]any{"env": "prod"}, p.Params, "and the params")
		assert.Equal(t, "deploy.yaml", p.Source.Pipelines, "and the source")
		p, err = update(admin, `{"name":"pipe2","source":{"pipelines":"build.yaml"},"params":{}}`)
		require.NoError(t, err)
		assert.Equal(t, "pipe2", p.Name)
		assert.Equal(t, agent.PipelineSource{Repo: new("user2/repo2"), RefType: "tag", Ref: "anorak-ci", Pipelines: "build.yaml", File: "build.yaml"}, p.Source, "the parts left out stay")
		assert.Empty(t, p.Params)
		assert.True(t, p.Enabled)
		_, err = AgentLeaseUpdatePipeline(f.ctx, runner, admin.Attempt, admin.Gen, pipe.ID, raw(`{"cancel_older":true}`), before)
		assertAgentErr(t, err, "conflict")
		audits = auditEvents(t, f.repo.ID)
		assert.Equal(t, audit_model.RepositoryAnorakTriggerAgentUpdate, audits[len(audits)-1].Action)

		stale := &anorak_model.Trigger{ // saved before its CI files lost the env param, with a labels filter no activity type uses
			OwnerID: 2, RepoID: f.repo.ID, Name: "stale", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"build.yaml"}}, Params: map[string]any{"env": "prod"},
			Events: []*anorak_model.EventConfig{{Type: "push"}, {Type: "pull_request", ActivityTypes: []string{"closed"}, Labels: []string{"bug"}}}, CreatedBy: 2,
		}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, stale))
		_, err = AgentLeaseUpdatePipelineTrigger(f.ctx, runner, admin.Attempt, admin.Gen, stale.ID, "push", raw(`{"branches":["main"]}`), 0)
		assertAgentErr(t, err, "invalid")
		assert.ErrorContains(t, err, "the pipeline's stored pull_request trigger: labels: only filters the labeled and unlabeled activity types")
		assert.ErrorContains(t, err, "params.env: is not a param of this pipeline (the pipeline's source or its pipeline files changed since it was saved: fix it with update_pipeline)")
	})

	t.Run("REST change without a version", func(t *testing.T) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		perm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user2)
		require.NoError(t, err)
		rest := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: "rest", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"build.yaml"}}, Params: map[string]any{}, Events: []*anorak_model.EventConfig{{Type: "push"}}, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, rest))
		edits := 0
		defer test.MockVariableValue(&apiChangeRead, func() { // another change lands between the read and the write, once
			if edits++; edits > 1 {
				return
			}
			read, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, rest.ID)
			require.NoError(t, err)
			opts := TriggerOptionsOf(read)
			opts.CancelOlder = true
			_, err = UpdateTrigger(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, rest.ID, opts)
			require.NoError(t, err)
		})()
		p, err := APIUpdatePipelineTrigger(f.ctx, f.repo, user2, perm, rest.ID, "push", map[string]json.Value{"branches": json.Value(`["main"]`)}, optional.None[int64]())
		require.NoError(t, err, "the last change wins")
		assert.Equal(t, []string{"main"}, p.Triggers[0].Branches)
		assert.True(t, p.CancelOlder, "and the one that landed first stays")
		_, err = APIUpdatePipelineTrigger(f.ctx, f.repo, user2, perm, rest.ID, "push", map[string]json.Value{"branches": json.Value(`["dev"]`)}, optional.Some(int64(0)))
		assertAgentErr(t, err, "conflict")
	})

	t.Run("runs", func(t *testing.T) {
		for range 50 {
			require.NoError(t, db.Insert(f.ctx, &anorak_model.Run{OwnerID: 2, TriggerID: debug.ID, RepoID: f.repo.ID, Status: anorak_model.RunSuccess}))
		}
		failed := &anorak_model.Run{
			OwnerID: 2, TriggerID: debug.ID, TriggerName: "build", RepoID: f.repo.ID, Status: anorak_model.RunFailure, Message: "build.yaml failed",
			Stages: [][]string{{"build.yaml"}, {"deploy.yaml"}}, Event: "push", TriggerEvent: "push", Ref: "refs/heads/master", TriggerUserID: 2,
		}
		require.NoError(t, db.Insert(f.ctx, failed))
		ar := &actions_model.ActionRun{RepoID: f.repo.ID, Index: 9100, WorkflowID: "build.yaml", Status: actions_model.StatusFailure}
		require.NoError(t, db.Insert(f.ctx, ar))
		require.NoError(t, anorak_model.InsertRunFile(f.ctx, &anorak_model.RunFile{RunID: failed.ID, File: "build.yaml", ActionRunID: ar.ID}))
		task := func(hash string, lines int, expired bool) int64 {
			tk := &actions_model.ActionTask{RepoID: f.repo.ID, TokenHash: hash, LogFilename: "anorak-test/" + hash + ".log", LogExpired: expired, LogLength: int64(lines)}
			rows := make([]*runnerv1.LogRow, 0, lines)
			for i := range lines {
				content := "line " + strconv.Itoa(i+1)
				if i == lines-2 {
					content = "/tmp/run.sh: line 2: make: command not found"
				}
				rows = append(rows, &runnerv1.LogRow{Time: timestamppb.Now(), Content: content})
			}
			if hash == "written" {
				ns, err := actions.WriteLogs(f.ctx, tk.LogFilename, 0, rows)
				require.NoError(t, err)
				for _, n := range ns {
					tk.LogIndexes, tk.LogSize = append(tk.LogIndexes, tk.LogSize), tk.LogSize+int64(n)
				}
			} else {
				tk.LogIndexes = make(actions_model.LogIndexes, lines)
			}
			require.NoError(t, db.Insert(f.ctx, tk))
			return tk.ID
		}
		for _, job := range []*actions_model.ActionRunJob{
			{Name: "lint", Status: actions_model.StatusSuccess},
			{Name: "test", Status: actions_model.StatusFailure, TaskID: task("written", 50, false), RunsOn: []string{"go"}},
			{Name: "old", Status: actions_model.StatusFailure, TaskID: task("expired", 50, true)},
			{Name: "lost", Status: actions_model.StatusFailure, TaskID: task("lost", 50, false)},
		} {
			job.RunID, job.RepoID = ar.ID, f.repo.ID
			require.NoError(t, db.Insert(f.ctx, job))
		}
		byHand := &anorak_model.Run{OwnerID: 2, TriggerID: manual.ID, RepoID: f.repo.ID, Status: anorak_model.RunRunning, Manual: true, Event: "push", TriggerEvent: "push"}
		require.NoError(t, db.Insert(f.ctx, byHand))
		require.NoError(t, anorak_model.InsertTriggerHistory(f.ctx, &anorak_model.TriggerHistory{OwnerID: 2, RepoID: f.repo.ID, TriggerID: manual.ID, Action: anorak_model.TriggerHistoryRun, AgentTask: 5, RunID: byHand.ID}))

		list, err := AgentLeasePipelineRuns(f.ctx, runner, writer.Attempt, writer.Gen, debug.ID, 0)
		require.NoError(t, err)
		require.Len(t, list.Runs, 10)
		assert.Equal(t, failed.ID, list.Runs[0].ID, "newest first")
		assert.Equal(t, "push", list.Runs[0].TriggerID)
		assert.Equal(t, "user2", list.Runs[0].StartedBy)
		assert.NotEmpty(t, list.Runs[0].FinishedAt)
		list, err = AgentLeasePipelineRuns(f.ctx, runner, writer.Attempt, writer.Gen, debug.ID, 1000)
		require.NoError(t, err)
		assert.Len(t, list.Runs, 50)
		list, err = AgentLeasePipelineRuns(f.ctx, runner, writer.Attempt, writer.Gen, manual.ID, 0)
		require.NoError(t, err)
		require.Len(t, list.Runs, 1)
		assert.Equal(t, int64(5), list.Runs[0].Task, "the task that ran it, from its history")
		assert.Equal(t, "workflow_dispatch", list.Runs[0].TriggerID)
		assert.Empty(t, list.Runs[0].FinishedAt)

		d, err := AgentLeasePipelineRun(f.ctx, runner, writer.Attempt, writer.Gen, failed.ID)
		require.NoError(t, err)
		assert.Equal(t, "build", d.Pipeline.Name)
		assert.Equal(t, "build.yaml failed", d.Message)
		assert.Equal(t, [][]agent.PipelineRunFile{{{File: "build.yaml", Status: "failure"}}, {{File: "deploy.yaml", Status: "skipped"}}}, d.Stages)
		require.Len(t, d.Jobs, 4)
		assert.Equal(t, "lint", d.Jobs[0].Name)
		assert.Empty(t, d.Jobs[0].LogExcerpt+d.Jobs[0].LogNote+d.Jobs[0].LogHidden, "only a failed job's log")
		assert.Equal(t, 1, d.Jobs[1].Stage)
		assert.Equal(t, "failure", d.Jobs[1].Status)
		assert.True(t, strings.HasPrefix(d.Jobs[1].LogExcerpt, "line 11\n"), d.Jobs[1].LogExcerpt)
		assert.True(t, strings.HasSuffix(d.Jobs[1].LogExcerpt, "\nline 50"), d.Jobs[1].LogExcerpt)
		assert.Equal(t, []string{"go"}, d.Jobs[1].RunsOn)
		assert.Equal(t, []string{"make"}, d.Jobs[1].MissingCommands)
		assert.Empty(t, d.Jobs[2].RunsOn, "only with an excerpt")
		assert.Equal(t, "expired", d.Jobs[2].LogNote)
		assert.Equal(t, "not available", d.Jobs[3].LogNote)
		assert.Empty(t, d.Jobs[3].LogExcerpt)

		other := &anorak_model.Run{OwnerID: 2, TriggerID: debug.ID, RepoID: 2, Status: anorak_model.RunSuccess}
		require.NoError(t, db.Insert(f.ctx, other))
		_, err = AgentLeasePipelineRun(f.ctx, runner, writer.Attempt, writer.Gen, other.ID)
		assertAgentErr(t, err, "not_found")

		_, err = db.DeleteByBean(f.ctx, &repo_model.RepoUnit{RepoID: f.repo.ID, Type: unit_model.TypeActions}) // the next test loads the fixtures again
		require.NoError(t, err)
		d, err = AgentLeasePipelineRun(f.ctx, runner, admin.Attempt, admin.Gen, failed.ID)
		require.NoError(t, err)
		assert.Equal(t, "failure", d.Jobs[1].Status)
		assert.Empty(t, d.Jobs[1].LogExcerpt)
		assert.Equal(t, jobLogHidden, d.Jobs[1].LogHidden)
		assert.Empty(t, d.Jobs[1].RunsOn)
		assert.Empty(t, d.Jobs[1].MissingCommands)
		assert.Equal(t, jobLogHidden, d.Jobs[2].LogHidden)
		assert.Empty(t, d.Jobs[0].LogHidden)
	})

	t.Run("run", func(t *testing.T) {
		defer test.MockVariableValue(&insertFileRun, func(context.Context, *anorak_model.Run, string) error { return nil })()
		defer test.MockVariableValue(&createStatus, func(context.Context, *repo_model.Repository, *user_model.User, string, *git_model.CommitStatus) error {
			return nil
		})()
		region := git("on:\n  workflow_dispatch:\n    inputs:\n      region:\n        description: where\njobs:\n  job:\n    runs-on: x\n    steps:\n      - run: echo\n", "hash-object", "-w", "--stdin")
		altCommit := git("", "commit-tree", "-m", "alt", git("100644 blob "+region+"\tdeploy.yaml\n", "mktree"))
		git("", "update-ref", "refs/tags/anorak-ci-alt", altCommit)
		defer git("", "update-ref", "-d", "refs/tags/anorak-ci-alt")
		for tag, sha := range map[string]string{"anorak-ci": commit, "anorak-ci-alt": altCommit} { // listed as a pushed tag is
			require.NoError(t, db.Insert(f.ctx, &repo_model.Release{RepoID: ciRepo.ID, PublisherID: 2, TagName: tag, LowerTagName: tag, Sha1: sha, IsTag: true}))
		}
		ship := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: "ship", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefTag, CIRef: "anorak-ci", Stages: [][]string{{"deploy.yaml"}}, Params: map[string]any{"env": "staging"}, Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, ship))
		preview := func(l *agent.Lease, id int64, ref, ciRef string) (*agent.PipelineRunPreview, error) {
			return AgentLeasePipelineRunPreview(f.ctx, runner, l.Attempt, l.Gen, id, ref, ciRef)
		}
		start := func(p *agent.PipelineRunPreview, params map[string]any) (*agent.PipelineRunStarted, error) { // as the card read p
			return AgentLeaseRunPipeline(f.ctx, runner, writer.Attempt, writer.Gen, p.ID, agent.PipelineRunRequest{Ref: p.Ref, CIRef: p.CIRef, Params: params, ExpectedSHA: p.SHA, ExpectedCISHA: p.CISHA, ExpectedVersion: p.Version})
		}
		setBranch := func(branch, base string) {
			_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTask)).Where("repo_id = ? AND `index` = ?", f.repo.ID, writer.Task).Update(map[string]any{"branch": branch, "branch_sha": base})
			require.NoError(t, err)
		}
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

		toBuild(admin)
		_, err := preview(writer, debug.ID, "master", "")
		if ae, ok := errors.AsType[*AgentError](err); ok {
			assert.NotEqual(t, "refused", ae.Code, "no Run by hand needed, as ▶ Run now")
		}
		setMode(writer, agent.PhasePlan)
		_, err = preview(writer, ship.ID, "master", "")
		assert.ErrorContains(t, err, "only in build turns")
		toBuild(writer)

		head := gitIn(f.repo, "", "rev-parse", "refs/heads/master")
		pushed := gitIn(f.repo, "", "commit-tree", "-p", head, "-m", "pushed", head+"^{tree}")
		const branch = "agent/run-test"
		setBranch("", "")
		_, err = preview(writer, ship.ID, "", "")
		assert.ErrorContains(t, err, "this task has no branch: pass ref")
		setBranch(branch, head)
		_, err = preview(writer, ship.ID, "", "")
		assert.ErrorContains(t, err, "the task's branch agent/run-test is missing")
		gitIn(f.repo, "", "update-ref", "refs/heads/"+branch, head)
		defer gitIn(f.repo, "", "update-ref", "-d", "refs/heads/"+branch)
		_, err = preview(writer, ship.ID, "", "")
		assert.ErrorContains(t, err, "nothing has been pushed to agent/run-test yet: push first, or pass ref")
		gitIn(f.repo, "", "update-ref", "refs/heads/"+branch, pushed)
		p, err := preview(writer, ship.ID, "", "")
		require.NoError(t, err)
		assert.Equal(t, &agent.PipelineRunPreview{
			PipelineName: agent.PipelineName{ID: ship.ID, Name: "ship"}, Ref: "refs/heads/" + branch, SHA: pushed, CIRepo: "user2/repo2", CIRef: "anorak-ci", CISHA: commit,
			Pipelines: "deploy.yaml", Params: map[string]any{"env": "staging"},
		}, p)

		_, err = StartManualRun(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, ship, ManualRunOptions{CodeRef: "refs/heads/master", CIRef: "anorak-ci", Params: map[string]any{"env": "x"}})
		require.NoError(t, err, "someone else's run meanwhile")
		started, err := start(p, map[string]any{"env": "prod"})
		require.NoError(t, err)
		assert.Equal(t, []any{"refs/heads/" + branch, pushed, commit, false}, []any{started.Ref, started.SHA, started.CISHA, started.Debug})
		got := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: started.RunID})
		assert.Equal(t, map[string]any{"env": "prod"}, got.Params)
		assert.Equal(t, user4.ID, got.TriggerUserID)
		history := unittest.AssertExistsAndLoadBean(t, &anorak_model.TriggerHistory{RunID: got.ID})
		assert.Equal(t, []any{anorak_model.TriggerHistoryRun, writer.Task, user4.ID}, []any{history.Action, history.AgentTask, history.DoerID})

		gitIn(f.repo, "", "update-ref", "refs/heads/"+branch, gitIn(f.repo, "", "commit-tree", "-p", pushed, "-m", "moved", head+"^{tree}"))
		_, err = start(p, nil)
		assertAgentErr(t, err, "conflict")
		assert.ErrorContains(t, err, "the branch moved since you approved: ask again")
		p, err = preview(writer, ship.ID, "", "")
		require.NoError(t, err)
		opts := TriggerOptionsOf(ship)
		opts.CancelOlder = true
		_, err = UpdateTrigger(f.ctx, f.repo, TriggerChangeBy{Doer: user2}, ship.ID, opts)
		require.NoError(t, err)
		_, err = start(p, nil)
		assertAgentErr(t, err, "conflict")
		assert.ErrorContains(t, err, "the pipeline changed since you approved: ask again")
		_, err = StartManualRun(f.ctx, f.repo, TriggerChangeBy{Doer: user4, AgentTask: writer.Task}, ship, ManualRunOptions{CodeRef: "refs/heads/" + branch, CIRef: p.CIRef, CodeCommit: p.SHA, CICommit: p.CISHA})
		require.ErrorIs(t, err, ErrTriggerChanged, "checked again as the run is saved, as when the edit lands during the start")

		p, err = preview(writer, ship.ID, "master", "anorak-ci-alt")
		require.NoError(t, err)
		assert.Equal(t, []any{"refs/heads/master", head, altCommit}, []any{p.Ref, p.SHA, p.CISHA})
		assert.Empty(t, p.Params, "env isn't a param at the other CI ref")
		started, err = start(p, map[string]any{"region": "eu"})
		require.NoError(t, err)
		assert.True(t, started.Debug, "another CI ref than the pipeline's own")
		assert.Equal(t, map[string]any{"region": "eu"}, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: started.RunID}).Params)
		_, err = preview(writer, ship.ID, "nope", "")
		assertAgentErr(t, err, "invalid")
		assert.ErrorContains(t, err, "ref: nope is not a branch or tag of this repository")
	})

	t.Run("create", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		raw := func(s string) map[string]json.Value {
			var m map[string]json.Value
			require.NoError(t, json.Unmarshal([]byte(s), &m))
			return m
		}
		create := func(l *agent.Lease, body string, check bool, expectRepo string) (*agent.PipelineCreateCheck, *agent.Pipeline, error) {
			return AgentLeaseCreatePipeline(f.ctx, runner, l.Attempt, l.Gen, raw(body), check, expectRepo)
		}
		const lint = `{"name":"lint","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"push","settings":{"branches":["main"]}},{"type":"schedule","settings":{"cron":["@daily"]}}],"cancel_older":true}`
		count := func() int64 {
			n, err := db.GetEngine(f.ctx).Count(new(anorak_model.Trigger))
			require.NoError(t, err)
			return n
		}
		before := count()

		setMode(admin, agent.PhasePlan)
		_, _, err := create(admin, lint, true, "")
		assert.ErrorContains(t, err, "only in build turns")
		toBuild(admin)
		toBuild(writer)
		_, _, err = create(writer, lint, true, "")
		assert.ErrorContains(t, err, "needs a repository admin")

		c, _, err := create(admin, `{"name":"lint","source":{"pipelines":"build.yaml"},"triggers":[{"type":"push"}]}`, true, "")
		assertAgentErr(t, err, "invalid") // the CI repository's default branch has no build.yaml
		assert.Nil(t, c)
		c, _, err = create(admin, lint, true, "")
		require.NoError(t, err)
		assert.Equal(t, &agent.PipelineCreateCheck{Repo: "user2/repo2", RefType: "tag", Ref: "anorak-ci", DefaultBranch: ciRepo.DefaultBranch, Pipelines: "build.yaml", Triggers: []agent.PipelineTrigger{
			{ID: "push", Type: "push", Branches: []string{"main"}}, {ID: "schedule", Type: "schedule", Cron: []string{"@daily"}},
		}}, c)
		c, _, err = create(admin, `{"name":"rel","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"release"}]}`, true, "")
		require.NoError(t, err)
		assert.Equal(t, []string{"published"}, c.Triggers[0].ActivityTypes, "the card shows the default activity types")
		for _, triggers := range []string{``, `,"triggers":null`} {
			c, _, err = create(admin, `{"name":"copied","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"}`+triggers+`}`, true, "")
			require.NoError(t, err)
			assert.Equal(t, "build.yaml", c.TriggersFrom)
			assert.Equal(t, []agent.PipelineTrigger{{ID: "push", Type: "push"}}, c.Triggers, "left out, they are copied from the file's on:")
		}
		_, _, err = create(admin, `{"name":"copied","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"}}`, false, "user2/repo2")
		assert.ErrorContains(t, err, "triggers: give at least one", "a create only stores the triggers its card showed")
		assert.Equal(t, before, count(), "a check creates nothing")
		unittest.AssertCount(t, &anorak_model.TriggerHistory{Action: anorak_model.TriggerHistoryCreate}, 0)

		for body, want := range map[string]string{
			`{"name":"build","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"push"}]}`:                                  "name: another trigger has this name",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"nope.yaml"},"triggers":[{"type":"push"}]}`:                                       "source.pipelines:",
			`{"name":"x","source":{"repo":"user2/repo1","pipelines":"build.yaml"},"triggers":[{"type":"push"}]}`:                                                    `source.repo: "user2/repo1" is not a pipeline repository this repository may use`,
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"push","settings":{"branches":[]}}]}`:           "triggers[0].settings.branches: is empty",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"push","settings":{"branches":["["]}}]}`:        "triggers[0].settings.branches[0]: invalid pattern",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"push"},{"type":"push"}]}`:                      "triggers[1].type: there is already a push trigger",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"schedule"}]}`:                                  "triggers[0].settings.cron: at least one cron expression is required",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"nope"}]}`:                                      `triggers[0].type: unknown event type "nope"`,
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[]}`:                                                     "triggers: give at least one",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"nope.yaml"}}`:                                                                    "source.pipelines:",
			`{"name":"x","source":{"ref":"anorak-ci"},"triggers":[{"type":"push"}],"manual":true,"enabled":null}`:                                                   "enabled: can't be null",
			`{"source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"push"}]}`:                                                 "name: is required",
			`{"name":"x","source":{"ref_type":"tag","ref":"anorak-ci","pipelines":"build.yaml"},"triggers":[{"type":"workflow_dispatch"}],"params":{"env":"prod"}}`: "params.env: is not a param",
		} {
			_, _, err := create(admin, body, true, "")
			assertAgentErr(t, err, "invalid")
			assert.ErrorContains(t, err, want, body)
		}
		_, _, err = create(admin, `{"name":"x","source":{"ref":"anorak-ci"},"triggers":[{"type":"push"}],"manual":true}`, true, "")
		assert.ErrorContains(t, err, "source.pipelines: is required")
		assert.ErrorContains(t, err, "manual: add a workflow_dispatch trigger")

		_, _, err = create(admin, lint, false, "user2/other")
		assertAgentErr(t, err, "conflict")
		assert.Equal(t, before, count())
		_, p, err := create(admin, lint, false, "user2/repo2")
		require.NoError(t, err)
		assert.Equal(t, "lint", p.Name)
		assert.True(t, p.Enabled, "enabled by default, as the New form")
		assert.True(t, p.CancelOlder)
		assert.Equal(t, []agent.PipelineTrigger{{ID: "push", Type: "push", Branches: []string{"main"}}, {ID: "schedule", Type: "schedule", Cron: []string{"@daily"}}}, p.Triggers)
		assert.Empty(t, p.Warnings)
		require.Len(t, p.History, 1)
		assert.Equal(t, "create", p.History[0].Action)
		assert.Equal(t, admin.Task, p.History[0].Task)
		audits := auditEvents(t, f.repo.ID)
		require.NotEmpty(t, audits)
		created := audits[len(audits)-1]
		assert.Equal(t, audit_model.RepositoryAnorakTriggerAgentCreate, created.Action, "creating it links nothing")
		assert.Contains(t, created.Metadata, `"agent_task":`+strconv.FormatInt(admin.Task, 10))
	})

	t.Run("Pipeline repo", func(t *testing.T) {
		require.NoError(t, anorak_model.MarkPipelineRepo(f.ctx, f.repo))
		defer func() { require.NoError(t, anorak_model.UnmarkPipelineRepo(f.ctx, f.repo.ID)) }()
		lease, err := leaseOf(f.ctx, f.repo, admin.Attempt, admin.Gen, admin.ExpiresAt, admin.Author)
		require.NoError(t, err)
		assert.True(t, lease.Repo.CIRepo, "its turns get the pipeline repository rule")
		assert.True(t, lease.PipelineTools && lease.PipelineRuns, "and the pipeline tools for its runs-here pipelines")
		assert.False(t, lease.PipelineCreate || lease.PipelineActions)
		assert.False(t, admin.Repo.CIRepo)
		list, err := AgentLeasePipelines(f.ctx, runner, admin.Attempt, admin.Gen)
		require.NoError(t, err)
		assert.Empty(t, list.Pipelines, "the triggers it had before it became a pipeline repository aren't its pipelines")
		_, err = AgentLeasePipeline(f.ctx, runner, admin.Attempt, admin.Gen, debug.ID)
		assertAgentErr(t, err, "not_found")
		_, _, err = AgentLeaseCreatePipeline(f.ctx, runner, admin.Attempt, admin.Gen, map[string]json.Value{}, true, "")
		assertAgentErr(t, err, "refused")

		here := &anorak_model.Trigger{
			OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, CreatedBy: f.user.ID, Name: "here", CIRepoID: f.repo.ID, CIRefType: anorak_model.CIRefBranch,
			Stages: [][]string{{"here.yaml"}}, Enabled: true, File: "here.yaml", Events: []*anorak_model.EventConfig{{Type: "issues", ActivityTypes: []string{"opened"}}},
		}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, here))
		defer func() { require.NoError(t, anorak_model.DeleteTrigger(f.ctx, f.repo.ID, here.ID)) }()
		list, err = AgentLeasePipelines(f.ctx, runner, admin.Attempt, admin.Gen)
		require.NoError(t, err)
		require.Len(t, list.Pipelines, 1)
		assert.Equal(t, "here", list.Pipelines[0].Name)
		assert.Equal(t, "own", list.Pipelines[0].Kind)
	})

	t.Run("fenced", func(t *testing.T) {
		_, err := AgentLeasePipelines(f.ctx, runner, admin.Attempt, admin.Gen+1)
		assertAgentErr(t, err, "fenced")
		_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where(builder.Eq{"attempt_id": admin.Attempt}).Update(map[string]any{"expires_at": time.Now().Add(-time.Second).UnixMilli()})
		require.NoError(t, err)
		_, err = AgentLeasePipeline(f.ctx, runner, admin.Attempt, admin.Gen, debug.ID)
		assertAgentErr(t, err, "fenced")
	})
}
