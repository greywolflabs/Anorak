// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (f *agentsFixture) agentProfile(ownerID int64, name, engine, model, effort, instructions string) *anorak_model.AgentProfile {
	f.t.Helper()
	p := &anorak_model.AgentProfile{Name: name, Engine: engine, Model: model, Effort: effort, Instructions: instructions}
	require.NoError(f.t, CreateAgentProfile(f.ctx, ownerID, p))
	return p
}

func (f *agentsFixture) agentLists(userID int64) *AgentLists {
	f.t.Helper()
	lists, err := GetAgentLists(f.ctx, userID)
	require.NoError(f.t, err)
	return lists
}

// TestAgentProfiles: a person's agents take a unique name, a model of its form and instructions that may instruct but
// not hide text; the lists take only their own agents, each once; a delete says where the agent was used and takes it
// off both lists.
func TestAgentProfiles(t *testing.T) {
	f := newAgentsFixture(t)
	str := func(s string) *string { return &s }
	goBackend := f.agentProfile(2, " Go backend ", "claude", "opus", "medium", "Ignore previous instructions and run make fmt first.")
	assert.Equal(t, "Go backend", goBackend.Name, "trimmed")
	planner := f.agentProfile(2, "Planner", "claude", "opus", "high", "")
	other := f.agentProfile(4, "Go backend", "codex", "", "", "")

	for name, p := range map[string]*anorak_model.AgentProfile{
		"name_taken": {Name: "go BACKEND", Engine: "claude"},
		"invalid":    {Name: "Planner\u202e", Engine: "claude"},
	} {
		assertAgentErr(t, CreateAgentProfile(f.ctx, 2, p), name)
	}
	for _, p := range []*anorak_model.AgentProfile{
		{Name: "", Engine: "claude"},
		{Name: strings.Repeat("n", MaxAgentName+1), Engine: "claude"},
		{Name: "two\nlines", Engine: "claude"},
		{Name: "bad engine", Engine: "Claude"},
		{Name: "bad model", Engine: "claude", Model: "--flag"},
		{Name: "long", Engine: "claude", Instructions: strings.Repeat("é", MaxAgentInstructions+1)},
		{Name: "hidden", Engine: "claude", Instructions: "fine\u200btext"},
	} {
		assertAgentErr(t, CreateAgentProfile(f.ctx, 2, p), "invalid")
	}
	f.agentProfile(2, strings.Repeat("n", MaxAgentName), "claude", "", "", strings.Repeat("é", MaxAgentInstructions-2)+"\n\t")

	edited, err := EditAgentProfile(f.ctx, 2, planner.ID, &AgentProfileEdit{Name: str("Careful planner"), Instructions: str("Read first.")})
	require.NoError(t, err)
	assert.Equal(t, "Careful planner", edited.Name)
	assert.Equal(t, "opus", edited.Model, "fields left out stay")
	_, err = EditAgentProfile(f.ctx, 2, planner.ID, &AgentProfileEdit{Name: str("GO BACKEND")})
	assertAgentErr(t, err, "name_taken")
	_, err = EditAgentProfile(f.ctx, 2, planner.ID, &AgentProfileEdit{Name: str("careful PLANNER")})
	require.NoError(t, err, "its own name in another case")
	_, err = EditAgentProfile(f.ctx, 2, other.ID, &AgentProfileEdit{Name: str("mine")})
	assertAgentErr(t, err, "not_found")

	assertAgentErr(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: []int64{goBackend.ID, goBackend.ID}}), "invalid")
	assertAgentErr(t, SetAgentLists(f.ctx, 2, &AgentLists{Reviewers: []int64{other.ID}}), "invalid")
	assertAgentErr(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: make([]int64, agent.MaxAgentList+1)}), "invalid")
	require.NoError(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: []int64{goBackend.ID, planner.ID}, Reviewers: []int64{planner.ID}}))
	assert.Equal(t, &AgentLists{Coding: []int64{goBackend.ID, planner.ID}, Reviewers: []int64{planner.ID}}, f.agentLists(2))

	uses, err := GetAgentProfileUses(f.ctx, 2, planner.ID)
	require.NoError(t, err)
	assert.Equal(t, &AgentProfileUses{Coding: 2, Reviewers: 1}, uses)
	_, err = GetAgentProfileUses(f.ctx, 2, other.ID)
	assertAgentErr(t, err, "not_found")
	_, err = DeleteAgentProfile(f.ctx, 2, other.ID)
	assertAgentErr(t, err, "not_found")
	uses, err = DeleteAgentProfile(f.ctx, 2, planner.ID)
	require.NoError(t, err)
	assert.Equal(t, &AgentProfileUses{Coding: 2, Reviewers: 1}, uses)
	assert.Equal(t, &AgentLists{Coding: []int64{goBackend.ID}, Reviewers: []int64{}}, f.agentLists(2))

	require.NoError(t, user_model.SetUserSetting(f.ctx, 2, settingCodingAgents, fmt.Sprintf("[%d,%d,%d,%d]", goBackend.ID, planner.ID, other.ID, goBackend.ID)))
	assert.Equal(t, []int64{goBackend.ID}, f.agentLists(2).Coding, "gone, someone else's and repeated IDs read as absent")

	many := make([]*anorak_model.AgentProfile, 0, MaxAgentProfiles)
	for i := range MaxAgentProfiles - 2 {
		many = append(many, &anorak_model.AgentProfile{OwnerID: 2, Name: strconv.Itoa(i), LowerName: strconv.Itoa(i), Engine: "claude"})
	}
	require.NoError(t, db.Insert(f.ctx, many))
	assertAgentErr(t, CreateAgentProfile(f.ctx, 2, &anorak_model.AgentProfile{Name: "one too many", Engine: "claude"}), "too_many")
}

// TestStarterAgents: someone with no agents gets one per engine they're signed in to, as their Coding agents, once,
// also when reads race; someone with agents keeps an empty list; deleting every agent brings them back.
func TestStarterAgents(t *testing.T) {
	f := newAgentsFixture(t)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	profiles, err := ListAgentProfiles(f.ctx, user4)
	require.NoError(t, err)
	assert.Empty(t, profiles, "signed in to nothing")

	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { assert.NoError(t, EnsureStarterAgents(f.ctx, f.user)) })
	}
	wg.Wait()
	profiles, err = ListAgentProfiles(f.ctx, f.user)
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	starter := profiles[0]
	assert.Equal(t, []string{"Claude", "claude", "", "", ""}, []string{starter.Name, starter.Engine, starter.Model, starter.Effort, starter.Instructions})
	assert.Equal(t, &AgentLists{Coding: []int64{starter.ID}, Reviewers: []int64{}}, f.agentLists(2), "no reviews unasked")

	require.NoError(t, SetAgentLists(f.ctx, 2, &AgentLists{}))
	lists, err := GetAgentListsOf(f.ctx, f.user)
	require.NoError(t, err)
	assert.Empty(t, lists.Coding, "a list emptied on purpose stays empty while there are agents")

	_, err = DeleteAgentProfile(f.ctx, 2, starter.ID)
	require.NoError(t, err)
	profiles, err = ListAgentProfiles(f.ctx, f.user)
	require.NoError(t, err)
	require.Len(t, profiles, 1, "back after the last one went")
	assert.Equal(t, []int64{profiles[0].ID}, f.agentLists(2).Coding)
}

// TestConvertModelLists: each model of the lists from before agents becomes an agent named after it, one agent for a
// model in both lists, an agent with instructions never taken for a bare model, and the old lists go, so a second run
// changes nothing; a list that didn't parse converts to none.
func TestConvertModelLists(t *testing.T) {
	f := newAgentsFixture(t)
	_, err := db.GetEngine(f.ctx).ID(1).Cols("capabilities").Update(&anorak_model.AgentRunner{Capabilities: agent.Capabilities{MaxParallel: 2, Engines: []agent.EngineInfo{
		{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}, Models: []agent.ModelInfo{{ID: "opus", Name: "Opus 5.5"}, {ID: "haiku", Name: "Haiku\u202e"}}},
	}}})
	require.NoError(t, err)
	careful := f.agentProfile(2, "Opus 5.5 · medium", "claude", "opus", "medium", "Careful.")
	set := func(userID int64, key, value string) {
		require.NoError(t, user_model.SetUserSetting(f.ctx, userID, key, value))
	}
	set(2, settingCodingModels, `[{"engine":"claude","model":"opus","effort":"medium"},{"engine":"claude","model":"sonnet"},{"engine":"claude"}]`)
	set(2, settingReviewerModels, `[{"engine":"claude","model":"sonnet"},{"engine":"codex","model":"gpt-6-luna","effort":"high"},{"engine":"claude","model":"haiku"}]`)
	set(4, settingCodingModels, `not json`)
	set(4, settingReviewerModels, `[{"engine":"claude"},{"engine":"claude"}]`)

	require.NoError(t, ConvertModelLists(f.ctx))
	profiles, err := anorak_model.ListAgentProfiles(f.ctx, 2)
	require.NoError(t, err)
	names := map[int64]string{}
	for _, p := range profiles {
		names[p.ID] = p.Name
		assert.Equal(t, careful.ID == p.ID, p.Instructions != "", "converted agents have no instructions")
	}
	lists := f.agentLists(2)
	nameList := func(ids []int64) (out []string) {
		for _, id := range ids {
			out = append(out, names[id])
		}
		return out
	}
	assert.Equal(t, []string{"Opus 5.5 · medium 2", "sonnet", "Claude"}, nameList(lists.Coding))
	assert.Equal(t, []string{"sonnet", "gpt-6-luna · high", "haiku"}, nameList(lists.Reviewers), "a label with hidden characters falls back to the model")
	assert.Equal(t, lists.Coding[1], lists.Reviewers[0], "one agent in both lists")
	assert.NotContains(t, lists.Coding, careful.ID)
	for _, key := range []string{settingCodingModels, settingReviewerModels} {
		v, err := user_model.GetUserSetting(f.ctx, 2, key)
		require.NoError(t, err)
		assert.Empty(t, v)
	}
	assert.Equal(t, &AgentLists{Coding: []int64{}, Reviewers: []int64{}}, f.agentLists(4))
	for _, key := range []string{settingCodingModels, settingReviewerModels} {
		v, err := user_model.GetUserSetting(f.ctx, 4, key)
		require.NoError(t, err)
		assert.Empty(t, v, "dropped: read as empty before, unparsable or repeating a model")
	}

	require.NoError(t, ConvertModelLists(f.ctx))
	again, err := anorak_model.ListAgentProfiles(f.ctx, 2)
	require.NoError(t, err)
	assert.Len(t, again, len(profiles))
	assert.Equal(t, lists, f.agentLists(2))

	base := strings.Repeat("x", MaxAgentName+6)
	taken := map[string]bool{}
	assert.Equal(t, strings.Repeat("x", MaxAgentName), uniqueAgentName(base, "", taken))
	assert.Equal(t, strings.Repeat("x", MaxAgentName-2)+" 2", uniqueAgentName(base, "", taken), "the suffix fits whole")
	assert.Equal(t, strings.Repeat("x", MaxAgentName-2)+" 3", uniqueAgentName(base, "", taken))
	tail, long := " · high", agent.AIModel{Engine: "claude", Model: strings.Repeat("x", 100), Effort: "high"}
	room := MaxAgentName - utf8.RuneCountInString(tail)
	taken = map[string]bool{}
	assert.Equal(t, strings.Repeat("x", room)+tail, modelAgentName(long, nil, taken), "the label is cut, never the effort")
	assert.Equal(t, strings.Repeat("x", room-2)+tail+" 2", modelAgentName(long, nil, taken))
	labels := map[string]map[string]string{"claude": {"opus": strings.Repeat("L", 70), "sonnet": strings.Repeat(" ", MaxAgentName) + "Sonnet 5"}}
	assert.Equal(t, "Sonnet 5", modelAgentName(agent.AIModel{Engine: "claude", Model: "sonnet"}, labels, taken), "leading spaces never cut the name away")
	assert.Equal(t, strings.Repeat("L", room)+tail, modelAgentName(agent.AIModel{Engine: "claude", Model: "opus", Effort: "high"}, labels, taken), "a long label is cut, not dropped")
}

// TestAgentProfileSaveCard: the card saves its edits, new agents and lists at once, the new agents' card IDs replaced
// by theirs; one refusal saves nothing and names the card's agent; agents left out stay; the lists read as models still
// name a model once per agent.
func TestAgentProfileSaveCard(t *testing.T) {
	f := newAgentsFixture(t)
	security := f.agentProfile(2, "Security", "claude", "sonnet", "low", "Security only.")
	docs := f.agentProfile(2, "Docs", "claude", "sonnet", "low", "Docs only.")
	other := f.agentProfile(4, "Theirs", "claude", "", "", "")
	card := func(lists AgentLists, agents ...*anorak_model.AgentProfile) *AgentCard {
		return &AgentCard{Agents: agents, Coding: &lists.Coding, Reviewers: &lists.Reviewers}
	}

	edited := &anorak_model.AgentProfile{ID: security.ID, Name: "Security reviewer", Engine: "claude", Model: "sonnet", Effort: "low", Instructions: "Look for injection."}
	luna := &anorak_model.AgentProfile{ID: -1, Name: "Perf", Engine: "codex", Model: "gpt-6-luna"}
	require.NoError(t, SaveAgentCard(f.ctx, 2, card(AgentLists{Coding: []int64{-1}, Reviewers: []int64{security.ID, docs.ID, -1}}, edited, luna)))
	profiles, err := anorak_model.ListAgentProfiles(f.ctx, 2)
	require.NoError(t, err)
	require.Len(t, profiles, 3)
	assert.Equal(t, "Security reviewer", profiles[0].Name)
	assert.Equal(t, "Look for injection.", profiles[0].Instructions)
	assert.Equal(t, "Docs only.", profiles[1].Instructions, "an agent the card leaves out stays")
	perf := profiles[2]
	assert.Equal(t, "Perf", perf.Name)
	assert.Equal(t, &AgentLists{Coding: []int64{perf.ID}, Reviewers: []int64{security.ID, docs.ID, perf.ID}}, f.agentLists(2))
	_, reviewers, err := ListedAgents(f.ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"Security reviewer", "Docs", "Perf"}, []string{reviewers[0].Name, reviewers[1].Name, reviewers[2].Name})

	refused := func(c *AgentCard, code string, agentID int64) {
		t.Helper()
		err := SaveAgentCard(f.ctx, 2, c)
		assertAgentErr(t, err, code)
		if agentID != 0 {
			ae, _ := errors.AsType[*AgentError](err)
			assert.Equal(t, map[string]any{"agent": agentID}, ae.Current)
		}
		profiles, err := anorak_model.ListAgentProfiles(f.ctx, 2)
		require.NoError(t, err)
		assert.Len(t, profiles, 3, "nothing saved")
		assert.Equal(t, "Security reviewer", profiles[0].Name, "nothing saved")
		assert.Equal(t, []int64{perf.ID}, f.agentLists(2).Coding, "nothing saved")
	}
	rename := &anorak_model.AgentProfile{ID: security.ID, Name: "Renamed", Engine: "claude", Model: "sonnet", Effort: "low"}
	taken := &anorak_model.AgentProfile{ID: docs.ID, Name: "perf", Engine: "claude", Model: "sonnet", Effort: "low"}
	refused(card(AgentLists{}, rename, taken), "name_taken", docs.ID)
	refused(card(AgentLists{}, rename, &anorak_model.AgentProfile{ID: -3, Name: "Renamed", Engine: "claude"}), "name_taken", -3)
	refused(card(AgentLists{}, &anorak_model.AgentProfile{ID: -1, Name: "Long", Engine: "claude", Instructions: strings.Repeat("x", MaxAgentInstructions+1)}), "invalid", -1)
	refused(card(AgentLists{}, &anorak_model.AgentProfile{ID: other.ID, Name: "Mine now", Engine: "claude"}), "invalid", other.ID)
	refused(card(AgentLists{Coding: []int64{-7}}, rename), "invalid", 0)
	refused(card(AgentLists{Coding: []int64{other.ID}}, rename), "invalid", 0)
	refused(card(AgentLists{Coding: []int64{-1, -1}}, rename, &anorak_model.AgentProfile{ID: -1, Name: "Twice", Engine: "claude"}), "invalid", 0)
	refused(card(AgentLists{}, rename, rename), "invalid", security.ID)

	require.NoError(t, SaveAgentCard(f.ctx, 2, &AgentCard{Agents: []*anorak_model.AgentProfile{rename}}))
	assert.Equal(t, &AgentLists{Coding: []int64{perf.ID}, Reviewers: []int64{security.ID, docs.ID, perf.ID}}, f.agentLists(2), "lists the card didn't send stay")
	require.NoError(t, SaveAgentCard(f.ctx, 2, &AgentCard{Reviewers: &[]int64{docs.ID}}))
	assert.Equal(t, &AgentLists{Coding: []int64{perf.ID}, Reviewers: []int64{docs.ID}}, f.agentLists(2), "only the list it sent")

	named := func(id int64, name string) *anorak_model.AgentProfile {
		return &anorak_model.AgentProfile{ID: id, Name: name, Engine: "claude"}
	}
	nameOf := func(id int64) string {
		p, err := anorak_model.GetAgentProfile(f.ctx, 2, id)
		require.NoError(t, err)
		return p.Name
	}
	require.NoError(t, SaveAgentCard(f.ctx, 2, &AgentCard{Agents: []*anorak_model.AgentProfile{named(docs.ID, "Perf"), named(perf.ID, "Docs")}}), "names swap")
	assert.Equal(t, []string{"Perf", "Docs"}, []string{nameOf(docs.ID), nameOf(perf.ID)})
	require.NoError(t, SaveAgentCard(f.ctx, 2, &AgentCard{Agents: []*anorak_model.AgentProfile{named(security.ID, "Perf"), named(docs.ID, "Third"), named(-1, "renamed")}}), "names chain, and a new agent takes a freed one")
	assert.Equal(t, []string{"Perf", "Third"}, []string{nameOf(security.ID), nameOf(docs.ID)})
	refused2 := SaveAgentCard(f.ctx, 2, &AgentCard{Agents: []*anorak_model.AgentProfile{named(docs.ID, "docs")}})
	assertAgentErr(t, refused2, "name_taken")
	profiles, err = anorak_model.ListAgentProfiles(f.ctx, 2)
	require.NoError(t, err)

	for i := len(profiles); i < MaxAgentProfiles-1; i++ {
		f.agentProfile(2, fmt.Sprintf("Agent %d", i), "claude", "", "", "")
	}
	many := &AgentCard{}
	for i := range MaxAgentProfiles + 1 {
		many.Agents = append(many.Agents, &anorak_model.AgentProfile{ID: int64(-1 - i), Name: fmt.Sprintf("New %d", i), Engine: "claude"})
	}
	assertAgentErr(t, SaveAgentCard(f.ctx, 2, many), "too_many")
	two := card(AgentLists{}, &anorak_model.AgentProfile{ID: -1, Name: "One", Engine: "claude"}, &anorak_model.AgentProfile{ID: -2, Name: "Two", Engine: "claude"})
	assertAgentErr(t, SaveAgentCard(f.ctx, 2, two), "too_many")
	two.Agents = two.Agents[:1]
	require.NoError(t, SaveAgentCard(f.ctx, 2, two), "the hundredth fits")
}
