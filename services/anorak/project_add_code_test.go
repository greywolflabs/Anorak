// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/test"
	"gitea.dev/services/pubsub"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// asProject leaves the fixture's repo only the parts a project has, its description empty, with the instance's
// defaults and switched-off parts as given.
func asProject(t *testing.T, f *agentsFixture, defaults, off []unit.Type) {
	t.Helper()
	_, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).NotIn("type", unit.TypeCode, unit.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	f.repo.Units, f.repo.Description = nil, ""
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(f.ctx, f.repo, "description"))
	t.Cleanup(test.MockVariableValue(&unit.DefaultRepoUnits, defaults))
	was := unit.DisabledRepoUnitsGet()
	unit.DisabledRepoUnitsSet(off)
	t.Cleanup(func() { unit.DisabledRepoUnitsSet(was) })
}

func unitTypes(t *testing.T, f *agentsFixture) []unit.Type {
	t.Helper()
	repo, err := repo_model.GetRepositoryByID(f.ctx, f.repo.ID)
	require.NoError(t, err)
	require.NoError(t, repo.LoadUnits(f.ctx))
	types := make([]unit.Type, 0, len(repo.Units))
	for _, u := range repo.Units {
		types = append(types, u.Type)
	}
	return types
}

// TestAddCode: the project's admin turns on the parts a new repository has, the instance's switched-off ones staying
// off; the mark and the picks go, the name becomes the description; the chats stay, and a same-files one takes no more
// Work turns. Refused to a non-admin, while a same-files Work turn runs, and once it is a code repository.
func TestAddCode(t *testing.T) {
	f := newSameFilesFixture(t) // its first Work turn is running
	asProject(t, f.agentsFixture, []unit.Type{unit.TypeCode, unit.TypeIssues, unit.TypeWiki, unit.TypePackages}, []unit.Type{unit.TypePackages})
	require.NoError(t, anorak_model.SetProjectPick(f.ctx, f.user.ID, f.repo.ID, PickOwnBranch))

	assertAgentErr(t, AddCode(f.ctx, access_model.Permission{}, f.repo), "forbidden")
	assertAgentErr(t, AddCode(f.ctx, f.perm, f.repo), "turn_running")
	f.end(agent.TurnCompleted{}, runnerEvent(agent.KindProjectUnsaved, "", agent.ProjectUnsaved{Reason: agent.UnsavedClash, Paths: []string{"plan.md"}}))
	state, err := ProjectCodeStateOf(f.ctx, f.repo)
	require.NoError(t, err)
	assert.False(t, state.Working)
	assert.Equal(t, 1, state.SameFiles)
	require.Len(t, state.Unsaved, 1)

	// a Plan turn doesn't hold it up, a Work message waiting for that turn's end does
	f.must(f.index, AgentCommand{Op: OpMessage, Text: "what's left?", Mode: agent.PhasePlan, AfterSeq: f.task(f.index).HeadSeq})
	f.must(f.index, AgentCommand{Op: OpQueue, Text: "then write it", Mode: agent.PhaseBuild, AfterSeq: f.task(f.index).HeadSeq})
	require.NotEmpty(t, f.task(f.index).QueuedID)
	assertAgentErr(t, AddCode(f.ctx, f.perm, f.repo), "turn_running")
	f.must(f.index, AgentCommand{Op: OpUnqueue, Queued: f.task(f.index).QueuedID})

	require.NoError(t, AddCode(f.ctx, f.perm, f.repo))
	f.end(agent.TurnCompleted{}) // the Plan turn ends as any does
	assert.ElementsMatch(t, []unit.Type{unit.TypeCode, unit.TypeAgents, unit.TypeIssues, unit.TypePullRequests, unit.TypeActions, unit.TypeWiki}, unitTypes(t, f.agentsFixture))
	fresh, err := repo_model.GetRepositoryByID(f.ctx, f.repo.ID)
	require.NoError(t, err)
	pulls := fresh.MustGetUnit(f.ctx, unit.TypePullRequests).PullRequestsConfig()
	assert.True(t, pulls.AllowMerge && pulls.DefaultAllowMaintainerEdit, "configured as a new repository's")
	project, err := anorak_model.IsProject(f.ctx, f.repo.ID)
	require.NoError(t, err)
	assert.False(t, project)
	pick, err := anorak_model.GetProjectPick(f.ctx, f.user.ID, f.repo.ID)
	require.NoError(t, err)
	assert.Empty(t, pick)
	repo, err := repo_model.GetRepositoryByID(f.ctx, f.repo.ID)
	require.NoError(t, err)
	assert.Equal(t, "Home lab plans", repo.Description)
	assert.NotNil(t, f.task(f.index).Unsaved, "the chat and what it says stay")

	_, err = f.run(f.index, AgentCommand{Op: OpMessage, Text: "go on", Mode: agent.PhaseBuild, AfterSeq: f.task(f.index).HeadSeq})
	assertAgentErr(t, err, "not_a_project")
	_, err = f.run(f.index, AgentCommand{Op: OpQueue, Text: "go on", Mode: agent.PhaseBuild, AfterSeq: f.task(f.index).HeadSeq - 1})
	assertAgentErr(t, err, "not_a_project")
	f.must(f.index, AgentCommand{Op: OpMessage, Text: "what did you change?", Mode: agent.PhasePlan, AfterSeq: f.task(f.index).HeadSeq})
	_, err = f.run(0, sameFilesCreate())
	assertAgentErr(t, err, "not_a_project")
	assertAgentErr(t, AddCode(f.ctx, f.perm, f.repo), "not_a_project")
}

// TestAddCodeOwnBranch: an own-branch chat becomes an ordinary task, whose card is its branch and which may open a pull
// request; a description already given stays.
func TestAddCodeOwnBranch(t *testing.T) {
	f := newAddFixture(t)
	asProject(t, f.agentsFixture, unit.DefaultRepoUnits, nil)
	f.repo.Description = "Plans for the lab"
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(f.ctx, f.repo, "description"))

	require.NoError(t, AddCode(f.ctx, f.perm, f.repo))
	perm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, f.user)
	require.NoError(t, err)
	git, err := AgentTaskGit(f.ctx, f.user, perm, f.repo, f.task(f.index))
	require.NoError(t, err)
	assert.Nil(t, git.Project)
	require.NotNil(t, git.Branch)
	assert.NotEqual(t, "no_permission", git.Blocker)
	assert.True(t, perm.CanRead(unit.TypePullRequests))
	_, err = f.add("after-code")
	assertAgentErr(t, err, "not_a_project")
	repo, err := repo_model.GetRepositoryByID(f.ctx, f.repo.ID)
	require.NoError(t, err)
	assert.Equal(t, "Plans for the lab", repo.Description)
}

// topicsBroker keeps what each topic was sent, with someone listening to every topic.
type topicsBroker struct {
	pubsub.Broker
	mu  sync.Mutex
	got map[string][]string
}

func (b *topicsBroker) HasTopicSubscribers(string) bool { return true }

func (b *topicsBroker) Publish(topic string, msg []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got[topic] = append(b.got[topic], string(msg))
}

// TestAddCodeTellsPages: every chat's page reads its state and git again, and the Home of the owner and of everyone
// given access reads its list, without a reload.
func TestAddCodeTellsPages(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, anorak_model.MarkProject(f.ctx, f.repo, "Home lab plans"))
	index := f.create()
	require.NoError(t, db.Insert(f.ctx, &access_model.Access{UserID: 4, RepoID: f.repo.ID, Mode: perm.AccessModeRead}))
	broker := &topicsBroker{Broker: pubsub.NewMemoryBroker(), got: map[string][]string{}}
	t.Cleanup(test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, broker))

	require.NoError(t, AddCode(f.ctx, f.perm, f.repo))
	assert.ElementsMatch(t, []string{string(stateHint), string(gitHint)}, broker.got[AgentTaskTopic(f.repo.ID, index)])
	for _, user := range []int64{f.repo.OwnerID, 4} {
		got := strings.Join(broker.got[pubsub.UserTopic(user)], "")
		assert.Contains(t, got, `"agent-tasks"`, "user %d", user)
	}
}
