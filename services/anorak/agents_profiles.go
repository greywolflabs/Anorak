// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
)

// A person's agents and the Coding agents and Reviewers lists that pick from them
//, as docs/anorak/agents.md ("Agents") says.

const (
	settingCodingAgents   = "anorak.agents.coding_agents"
	settingReviewerAgents = "anorak.agents.reviewer_agents"
	settingCodingModels   = "anorak.agents.coding_models" // the lists before agents, which ConvertModelLists turns into agents
	settingReviewerModels = "anorak.agents.reviewer_models"

	MaxAgentName         = agent.MaxAgentName
	MaxAgentInstructions = agent.MaxAgentInstructions
	MaxAgentProfiles     = 100                                                  // a bound on the store, well above the two lists' 16 places each
	MaxAgentCardBytes    = MaxAgentProfiles * (MaxAgentInstructions*6 + 4*1024) // every agent's instructions JSON-escaped, \u003c being 6 bytes
)

var errAgentProfileNotFound = agentErr(http.StatusNotFound, "not_found", "no such agent")

// AgentLists are the person's Coding agents, the first being their default, and Reviewers, as agent IDs in order.
type AgentLists struct {
	Coding    []int64 `json:"coding"`
	Reviewers []int64 `json:"reviewers"`
}

// AgentProfileEdit holds the fields an edit changes; nil ones stay.
type AgentProfileEdit struct {
	Name, Engine, Model, Effort, Instructions *string
}

// AgentProfileUses is where an agent is used: its place in each list, from 1, 0 when it's not in it, how many of
// the person's open tasks run as it or have it as a reviewer, and their repository defaults that use it.
type AgentProfileUses struct {
	Coding    int
	Reviewers int
	Tasks     int
	Repos     []RepoUse
}

// withAgentsLocked runs f in one transaction while no other write to the person's agents or lists runs.
func withAgentsLocked(ctx context.Context, userID int64, f func(ctx context.Context) error) error {
	return globallock.LockAndDo(ctx, fmt.Sprintf("anorak_agents_%d", userID), func(ctx context.Context) error {
		return db.WithTx(ctx, f)
	})
}

func checkAgentName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > MaxAgentName || strings.ContainsAny(name, "\n\t") || memory.ScanHidden(name) != nil {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "an agent's name is 1 to %d characters on one line, with no hidden characters", MaxAgentName)
	}
	return nil
}

// checkAgentProfile tidies the agent's name and refuses one that doesn't pass; instructions may instruct, as they're
// meant to, but not hide text.
func checkAgentProfile(p *anorak_model.AgentProfile) error {
	p.Name = strings.TrimSpace(p.Name)
	if err := checkAgentName(p.Name); err != nil {
		return err
	}
	p.LowerName = strings.ToLower(p.Name)
	if !profileModel(p).Valid() {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "an agent names an engine, and a model and effort of their form, or a model server's model with no effort")
	}
	if utf8.RuneCountInString(p.Instructions) > MaxAgentInstructions || memory.ScanHidden(p.Instructions) != nil {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "an agent's instructions are at most %d characters, with no hidden characters", MaxAgentInstructions)
	}
	return nil
}

func checkAgentNameFree(ctx context.Context, p *anorak_model.AgentProfile) error {
	taken, err := anorak_model.AgentProfileNameTaken(ctx, p.OwnerID, p.LowerName, p.ID)
	if err != nil {
		return err
	}
	if taken {
		return agentErr(http.StatusUnprocessableEntity, "name_taken", "you already have an agent named %q", p.Name)
	}
	return nil
}

// ListAgentProfiles lists the doer's agents, oldest first, after giving starter agents to someone who has none.
func ListAgentProfiles(ctx context.Context, doer *user_model.User) ([]*anorak_model.AgentProfile, error) {
	if err := EnsureStarterAgents(ctx, doer); err != nil {
		return nil, err
	}
	return anorak_model.ListAgentProfiles(ctx, doer.ID)
}

// GetAgentProfile returns the person's agent, refusing with not_found an ID that isn't theirs.
func GetAgentProfile(ctx context.Context, ownerID, id int64) (*anorak_model.AgentProfile, error) {
	p, err := anorak_model.GetAgentProfile(ctx, ownerID, id)
	if err == nil && p == nil {
		return nil, errAgentProfileNotFound
	}
	return p, err
}

// CreateAgentProfile adds an agent of the person's.
func CreateAgentProfile(ctx context.Context, ownerID int64, p *anorak_model.AgentProfile) error {
	p.ID, p.OwnerID = 0, ownerID
	if err := checkAgentProfile(p); err != nil {
		return err
	}
	return withAgentsLocked(ctx, ownerID, func(ctx context.Context) error {
		if n, err := anorak_model.CountAgentProfiles(ctx, ownerID); err != nil {
			return err
		} else if n >= MaxAgentProfiles {
			return agentErr(http.StatusUnprocessableEntity, "too_many", "you can have at most %d agents", MaxAgentProfiles)
		}
		if err := checkAgentNameFree(ctx, p); err != nil {
			return err
		}
		return anorak_model.InsertAgentProfile(ctx, p)
	})
}

// EditAgentProfile changes the fields of the person's agent that the edit sets, and returns it as saved.
func EditAgentProfile(ctx context.Context, ownerID, id int64, edit *AgentProfileEdit) (*anorak_model.AgentProfile, error) {
	var p *anorak_model.AgentProfile
	return p, withAgentsLocked(ctx, ownerID, func(ctx context.Context) error {
		var err error
		if p, err = GetAgentProfile(ctx, ownerID, id); err != nil {
			return err
		}
		if edit.Engine != nil && *edit.Engine != p.Engine || edit.Model != nil && *edit.Model != p.Model {
			p.ModelServer, p.ModelServerSource = "", "" // a model the edit names is the sign-in's
		}
		for _, f := range []struct{ to, from *string }{
			{&p.Name, edit.Name}, {&p.Engine, edit.Engine}, {&p.Model, edit.Model}, {&p.Effort, edit.Effort}, {&p.Instructions, edit.Instructions},
		} {
			if f.from != nil {
				*f.to = *f.from
			}
		}
		if err := checkAgentProfile(p); err != nil {
			return err
		}
		if err := checkAgentNameFree(ctx, p); err != nil {
			return err
		}
		return anorak_model.UpdateAgentProfile(ctx, p)
	})
}

// GetAgentProfileUses says where the person's agent is used.
func GetAgentProfileUses(ctx context.Context, ownerID, id int64) (*AgentProfileUses, error) {
	if _, err := GetAgentProfile(ctx, ownerID, id); err != nil {
		return nil, err
	}
	lists, err := GetAgentLists(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return usesIn(ctx, ownerID, lists, id)
}

// usesIn is where the agent is used, with its place in lists.
func usesIn(ctx context.Context, ownerID int64, lists *AgentLists, id int64) (*AgentProfileUses, error) {
	tasks, err := CountOpenTasksOf(ctx, ownerID, id)
	if err != nil {
		return nil, err
	}
	repos, err := repoUsesOf(ctx, ownerID, id)
	if err != nil {
		return nil, err
	}
	return &AgentProfileUses{Coding: slices.Index(lists.Coding, id) + 1, Reviewers: slices.Index(lists.Reviewers, id) + 1, Tasks: tasks, Repos: repos}, nil
}

// DeleteAgentProfile deletes the person's agent, taking it off their lists and repository defaults, and returns where
// it was used. Nothing refuses it: a list just moves up, and a repository falls back to the person's defaults.
func DeleteAgentProfile(ctx context.Context, ownerID, id int64) (*AgentProfileUses, error) {
	var uses *AgentProfileUses
	return uses, withAgentsLocked(ctx, ownerID, func(ctx context.Context) error {
		p, err := GetAgentProfile(ctx, ownerID, id)
		if err != nil {
			return err
		}
		lists, err := GetAgentLists(ctx, ownerID)
		if err != nil {
			return err
		}
		if uses, err = usesIn(ctx, ownerID, lists, id); err != nil {
			return err
		}
		isID := func(v int64) bool { return v == id }
		lists.Coding, lists.Reviewers = slices.DeleteFunc(lists.Coding, isID), slices.DeleteFunc(lists.Reviewers, isID)
		if err := writeAgentLists(ctx, ownerID, lists); err != nil {
			return err
		}
		if err := dropFromRepoDefaults(ctx, ownerID, p); err != nil {
			return err
		}
		if err := dropFromPullReviews(ctx, ownerID, id); err != nil {
			return err
		}
		return anorak_model.DeleteAgentProfile(ctx, ownerID, id)
	})
}

func readAgentIDs(ctx context.Context, userID int64, key string) ([]int64, error) {
	v, err := user_model.GetUserSetting(ctx, userID, key)
	if err != nil || v == "" {
		return nil, err
	}
	var ids []int64
	if json.Unmarshal([]byte(v), &ids) != nil {
		return nil, nil // a value that doesn't parse is as good as none
	}
	return ids, nil
}

// GetAgentLists reads the person's lists, leaving out IDs that are no longer their agents.
func GetAgentLists(ctx context.Context, userID int64) (*AgentLists, error) {
	profiles, err := anorak_model.ListAgentProfiles(ctx, userID)
	if err != nil {
		return nil, err
	}
	return agentListsOf(ctx, userID, profiles)
}

func agentListsOf(ctx context.Context, userID int64, profiles []*anorak_model.AgentProfile) (*AgentLists, error) {
	owned := make(map[int64]bool, len(profiles))
	for _, p := range profiles {
		owned[p.ID] = true
	}
	lists := &AgentLists{}
	for _, l := range []struct {
		key string
		to  *[]int64
	}{{settingCodingAgents, &lists.Coding}, {settingReviewerAgents, &lists.Reviewers}} {
		ids, err := readAgentIDs(ctx, userID, l.key)
		if err != nil {
			return nil, err
		}
		*l.to = []int64{}
		for _, id := range ids {
			if owned[id] && !slices.Contains(*l.to, id) && len(*l.to) < agent.MaxAgentList {
				*l.to = append(*l.to, id)
			}
		}
	}
	return lists, nil
}

// GetAgentListsOf reads the doer's lists after giving starter agents to someone who has none.
func GetAgentListsOf(ctx context.Context, doer *user_model.User) (*AgentLists, error) {
	if err := EnsureStarterAgents(ctx, doer); err != nil {
		return nil, err
	}
	return GetAgentLists(ctx, doer.ID)
}

// SetAgentLists saves the person's lists: each at most agent.MaxAgentList of their agents, each once.
func SetAgentLists(ctx context.Context, userID int64, lists *AgentLists) error {
	return withAgentsLocked(ctx, userID, func(ctx context.Context) error {
		profiles, err := anorak_model.ListAgentProfiles(ctx, userID)
		if err != nil {
			return err
		}
		if err := checkAgentLists(profiles, lists); err != nil {
			return err
		}
		before, err := agentListsOf(ctx, userID, profiles)
		if err != nil {
			return err
		}
		if err := checkNewReviewers(profiles, lists.Reviewers, func(id int64, _ string) bool { return slices.Contains(before.Reviewers, id) }); err != nil {
			return err
		}
		return writeAgentLists(ctx, userID, lists)
	})
}

// checkAgentLists refuses lists over agent.MaxAgentList, naming an agent twice, or naming one not among profiles.
func checkAgentLists(profiles []*anorak_model.AgentProfile, lists *AgentLists) error {
	for _, ids := range [][]int64{lists.Coding, lists.Reviewers} {
		if len(ids) > agent.MaxAgentList {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "a list holds at most %d agents", agent.MaxAgentList)
		}
		for i, id := range ids {
			if !slices.ContainsFunc(profiles, func(p *anorak_model.AgentProfile) bool { return p.ID == id }) {
				return agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d is not one of yours", id)
			}
			if slices.Contains(ids[:i], id) {
				return agentErr(http.StatusUnprocessableEntity, "invalid", "a list names each agent once")
			}
		}
	}
	return nil
}

// checkNewReviewers refuses a reviewer among ids on an engine Anorak runs no reviews on, unless kept says it already was
// one on that engine: such a one stays until taken out, so other changes still save, and the review loop skips it.
func checkNewReviewers(profiles []*anorak_model.AgentProfile, ids []int64, kept func(id int64, engine string) bool) *AgentError {
	for _, id := range ids {
		i := slices.IndexFunc(profiles, func(p *anorak_model.AgentProfile) bool { return p.ID == id })
		if i >= 0 && !agent.Reviews(profiles[i].Engine) && !kept(id, profiles[i].Engine) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%s can't review in Anorak yet: take it out of Reviewers", profiles[i].Name)
		}
	}
	return nil
}

// AgentCard is what the Settings → Agents card saves at once: the agents it changed, whole, and the new ones, each with
// a negative ID of the card's own, and the lists it changed, which may name those new IDs; a nil list stays as it is.
type AgentCard struct {
	Agents            []*anorak_model.AgentProfile
	Coding, Reviewers *[]int64
}

// cardRefusal is a refusal about one of the card's agents, which it names by the card's ID in Current["agent"].
func cardRefusal(err error, id int64) error {
	ae, ok := errors.AsType[*AgentError](err)
	if !ok {
		return err
	}
	return &AgentError{Status: ae.Status, Code: ae.Code, Msg: ae.Msg, Current: map[string]any{"agent": id}}
}

// SaveAgentCard saves the card in one go under the person's lock: its edits, then its new agents, then both lists with
// the new agents' IDs in place of the card's. One refusal saves nothing. Agents the card leaves out stay as they are.
func SaveAgentCard(ctx context.Context, ownerID int64, card *AgentCard) error {
	return withAgentsLocked(ctx, ownerID, func(ctx context.Context) error {
		if len(card.Agents) > MaxAgentProfiles {
			return agentErr(http.StatusUnprocessableEntity, "too_many", "you can have at most %d agents", MaxAgentProfiles)
		}
		profiles, err := anorak_model.ListAgentProfiles(ctx, ownerID)
		if err != nil {
			return err
		}
		byID := make(map[int64]*anorak_model.AgentProfile, len(profiles))
		for _, p := range profiles {
			byID[p.ID] = p
		}
		// check the whole card first, names against the agents as the save leaves them, so renames may chain or swap
		created, seen := map[int64]int64{}, map[int64]bool{}
		var edits, news, inOrder []*anorak_model.AgentProfile
		for _, c := range card.Agents {
			if seen[c.ID] {
				return cardRefusal(agentErr(http.StatusUnprocessableEntity, "invalid", "the card names an agent twice"), c.ID)
			}
			seen[c.ID] = true
			p := &anorak_model.AgentProfile{ID: c.ID, OwnerID: ownerID}
			if c.ID >= 0 {
				old := byID[c.ID]
				if old == nil {
					return cardRefusal(agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d is not one of yours", c.ID), c.ID)
				}
				p = new(*old)
			}
			p.Name, p.Engine, p.Model, p.Effort, p.Instructions = c.Name, c.Engine, c.Model, c.Effort, c.Instructions
			p.ModelServer, p.ModelServerSource = c.ModelServer, c.ModelServerSource
			if err := checkAgentProfile(p); err != nil {
				return cardRefusal(err, c.ID)
			}
			inOrder = append(inOrder, p)
			if c.ID < 0 {
				news = append(news, p)
			} else {
				edits = append(edits, p)
			}
		}
		if len(profiles)+len(news) > MaxAgentProfiles {
			return agentErr(http.StatusUnprocessableEntity, "too_many", "you can have at most %d agents", MaxAgentProfiles)
		}
		taken := map[string]bool{} // the names the save leaves: agents it doesn't touch, then its own in order, the later refused
		for _, p := range profiles {
			if !seen[p.ID] {
				taken[p.LowerName] = true
			}
		}
		for _, p := range inOrder {
			if taken[p.LowerName] {
				return cardRefusal(agentErr(http.StatusUnprocessableEntity, "name_taken", "you already have an agent named %q", p.Name), p.ID)
			}
			taken[p.LowerName] = true
		}
		// park each renamed agent's name first: a newline is in no real name, and the name index is unique
		for _, p := range edits {
			if old := byID[p.ID]; old.LowerName != p.LowerName {
				parked := new(*old)
				parked.LowerName = "\n" + strconv.FormatInt(p.ID, 10)
				if err := anorak_model.UpdateAgentProfile(ctx, parked); err != nil {
					return err
				}
			}
		}
		for _, p := range edits {
			if err := anorak_model.UpdateAgentProfile(ctx, p); err != nil {
				return err
			}
		}
		for _, p := range news {
			cardID := p.ID
			p.ID = 0
			if err := anorak_model.InsertAgentProfile(ctx, p); err != nil {
				return err
			}
			created[cardID] = p.ID
		}
		lists, err := GetAgentLists(ctx, ownerID)
		if err != nil {
			return err
		}
		before := slices.Clone(lists.Reviewers)
		for _, l := range []struct{ from, to *[]int64 }{{card.Coding, &lists.Coding}, {card.Reviewers, &lists.Reviewers}} {
			if l.from == nil {
				continue
			}
			*l.to = make([]int64, 0, len(*l.from))
			for _, id := range *l.from {
				if id < 0 {
					if id = created[id]; id == 0 {
						return agentErr(http.StatusUnprocessableEntity, "invalid", "a list names a new agent the card doesn't add")
					}
				}
				*l.to = append(*l.to, id)
			}
		}
		if profiles, err = anorak_model.ListAgentProfiles(ctx, ownerID); err != nil {
			return err
		}
		if err := checkAgentLists(profiles, lists); err != nil {
			return err
		}
		if err := checkNewReviewers(profiles, lists.Reviewers, func(id int64, engine string) bool {
			return slices.Contains(before, id) && byID[id] != nil && byID[id].Engine == engine
		}); err != nil {
			return err
		}
		return writeAgentLists(ctx, ownerID, lists)
	})
}

func writeAgentLists(ctx context.Context, userID int64, lists *AgentLists) error {
	for _, l := range []struct {
		key string
		ids []int64
	}{{settingCodingAgents, lists.Coding}, {settingReviewerAgents, lists.Reviewers}} {
		v, err := json.Marshal(append([]int64{}, l.ids...))
		if err != nil {
			return err
		}
		if err := user_model.SetUserSetting(ctx, userID, l.key, string(v)); err != nil {
			return err
		}
	}
	return nil
}

// EnsureStarterAgents gives a person with no agents one per engine they can run on a host they may sign in on, named
// after it, with its default model and effort and no instructions, as their Coding agents; for an engine they run only
// through a model server, on that server's first model, named after it. Reviewers stay as they are, so no review
// starts unasked. Deleting every agent brings them back on the next read.
func EnsureStarterAgents(ctx context.Context, doer *user_model.User) error {
	if n, err := anorak_model.CountAgentProfiles(ctx, doer.ID); err != nil || n > 0 {
		return err
	}
	hosts, err := AgentConnections(ctx, doer)
	if err != nil {
		return err
	}
	engines := RunnableEngines(hosts)
	if len(engines) == 0 {
		return nil
	}
	var choices []EngineChoices
	signedIn := map[string]bool{}
	for _, h := range hosts {
		for _, e := range h.Engines {
			signedIn[e.Name] = signedIn[e.Name] || e.Connection != nil && e.Connection.Runnable
		}
	}
	if slices.ContainsFunc(engines, func(e string) bool { return !signedIn[e] }) {
		if choices, err = UserModelChoices(ctx, doer); err != nil {
			return err
		}
	}
	return withAgentsLocked(ctx, doer.ID, func(ctx context.Context) error {
		if n, err := anorak_model.CountAgentProfiles(ctx, doer.ID); err != nil || n > 0 {
			return err // someone else's write came first
		}
		lists, err := GetAgentLists(ctx, doer.ID)
		if err != nil {
			return err
		}
		taken := map[string]bool{}
		for _, e := range engines {
			p := &anorak_model.AgentProfile{OwnerID: doer.ID, Engine: e}
			groups := ChoicesFor(choices, e).Groups
			if i := slices.IndexFunc(groups, func(g ModelGroup) bool { return g.Answers && len(g.Models) > 0 }); !signedIn[e] && i >= 0 {
				m := groups[i].Models[0]
				p.Model, p.ModelServer, p.ModelServerSource = m.ID, groups[i].Server, groups[i].Source
				p.Name = modelAgentName(profileModel(p), map[string]map[string]string{e: {m.ID: m.Name}}, taken)
			} else {
				p.Name = uniqueAgentName(engineTitle(e), "", taken)
			}
			if err := insertNamedAgent(ctx, p); err != nil {
				return err
			}
			lists.Coding = append(lists.Coding, p.ID)
		}
		return writeAgentLists(ctx, doer.ID, lists)
	})
}

// insertNamedAgent adds an agent whose name the server made, checked as any other.
func insertNamedAgent(ctx context.Context, p *anorak_model.AgentProfile) error {
	if err := checkAgentProfile(p); err != nil {
		return err
	}
	return anorak_model.InsertAgentProfile(ctx, p)
}

// engineTitle is how an engine's default model is named: claude as Claude.
func engineTitle(engine string) string {
	if engine == "" {
		return ""
	}
	return strings.ToUpper(engine[:1]) + engine[1:]
}

// modelLabels are the names the person's hosts give their engines' models, by engine and model ID.
func modelLabels(ctx context.Context, u *user_model.User) (map[string]map[string]string, error) {
	choices, err := UserModelChoices(ctx, u)
	if err != nil {
		return nil, err
	}
	labels := map[string]map[string]string{}
	for _, c := range choices {
		labels[c.Name] = map[string]string{}
		for _, m := range c.Models {
			labels[c.Name][m.ID] = m.Name
		}
	}
	return labels, nil
}

// modelAgentName names an agent after its model, as the hosts label it, and its effort: "Opus 5.5 · medium".
func modelAgentName(m agent.AIModel, labels map[string]map[string]string, taken map[string]bool) string {
	label := strings.TrimSpace(labels[m.Engine][m.Model]) // trimmed first, so cutting it never leaves nothing
	if m.Model == "" {
		label = engineTitle(m.Engine)
	} else if label == "" || strings.ContainsAny(label, "\n\t") || memory.ScanHidden(label) != nil {
		label = m.Model // a long label is cut below, one with hidden characters isn't used
	}
	tail := ""
	if m.Effort != "" {
		tail = " · " + m.Effort
	}
	return uniqueAgentName(label, tail, taken)
}

// uniqueAgentName is label, cut to fit, then tail, then " 2", " 3", ... while taken holds it: only the label is cut.
func uniqueAgentName(label, tail string, taken map[string]bool) string {
	for n := 1; ; n++ {
		suffix := ""
		if n > 1 {
			suffix = " " + strconv.Itoa(n)
		}
		name := strings.TrimSpace(cutRunes(label, MaxAgentName-utf8.RuneCountInString(tail)-len(suffix))) + tail + suffix
		if lower := strings.ToLower(name); !taken[lower] {
			taken[lower] = true
			return name
		}
	}
}

// agentForModel is the agent a bare model in a list stands for: the person's agent with that model and no
// instructions the list doesn't use yet, the lowest ID first, else a new one named after the model.
func agentForModel(ctx context.Context, ownerID int64, m agent.AIModel, profiles *[]*anorak_model.AgentProfile, used map[int64]bool, labels map[string]map[string]string) (int64, error) {
	for _, p := range *profiles {
		if !used[p.ID] && p.Instructions == "" && profileModel(p) == m {
			return p.ID, nil
		}
	}
	taken := make(map[string]bool, len(*profiles))
	for _, p := range *profiles {
		taken[p.LowerName] = true
	}
	p := &anorak_model.AgentProfile{OwnerID: ownerID, Name: modelAgentName(m, labels, taken), Engine: m.Engine, Model: m.Model, Effort: m.Effort}
	if err := insertNamedAgent(ctx, p); err != nil {
		return 0, err
	}
	*profiles = append(*profiles, p)
	return p.ID, nil
}

func profileModel(p *anorak_model.AgentProfile) agent.AIModel {
	return agent.AIModel{Engine: p.Engine, Model: p.Model, Effort: p.Effort, Server: p.ModelServer, ServerSource: p.ModelServerSource}
}

// ConvertModelLists turns each person's coding and reviewer model lists, from before agents, into agents named after
// their models with no instructions, and the lists into lists of them; an entry in both lists becomes one agent in
// both. Run at init, before requests; a converted person has no old lists left, so it runs once per person.
func ConvertModelLists(ctx context.Context) error {
	var userIDs []int64
	if err := db.GetEngine(ctx).Table(new(user_model.Setting)).In("setting_key", settingCodingModels, settingReviewerModels).
		Distinct("user_id").Find(&userIDs); err != nil {
		return err
	}
	for _, userID := range userIDs {
		if err := convertModelLists(ctx, userID); err != nil {
			return fmt.Errorf("converting the model lists of user %d: %w", userID, err)
		}
	}
	return nil
}

func convertModelLists(ctx context.Context, userID int64) error {
	labels := map[string]map[string]string{}
	if u, err := user_model.GetUserByID(ctx, userID); err == nil {
		if labels, err = modelLabels(ctx, u); err != nil {
			return err
		}
	} else if !user_model.IsErrUserNotExist(err) {
		return err
	}
	return withAgentsLocked(ctx, userID, func(ctx context.Context) error {
		profiles, err := anorak_model.ListAgentProfiles(ctx, userID)
		if err != nil {
			return err
		}
		lists := &AgentLists{}
		for _, l := range []struct {
			key string
			to  *[]int64
		}{{settingCodingModels, &lists.Coding}, {settingReviewerModels, &lists.Reviewers}} {
			models, err := readLegacyModelList(ctx, userID, l.key)
			if err != nil {
				return err
			}
			used := map[int64]bool{}
			for _, m := range models {
				id, err := agentForModel(ctx, userID, m, &profiles, used, labels)
				if err != nil {
					return err
				}
				used[id] = true
				*l.to = append(*l.to, id)
			}
			if err := user_model.DeleteUserSetting(ctx, userID, l.key); err != nil {
				return err
			}
		}
		return writeAgentLists(ctx, userID, lists)
	})
}

// readLegacyModelList reads a list from before agents; one that doesn't parse or pass read as empty then too.
func readLegacyModelList(ctx context.Context, userID int64, key string) ([]agent.AIModel, error) {
	v, err := user_model.GetUserSetting(ctx, userID, key)
	if err != nil || v == "" {
		return nil, err
	}
	var list []agent.AIModel
	err = json.Unmarshal([]byte(v), &list)
	if err == nil {
		err = checkLegacyModelList(list)
	}
	if err != nil {
		log.Warn("Dropping user %d's %s, which read as empty: %v", userID, key, err)
		return nil, nil
	}
	return list, nil
}

// checkLegacyModelList refuses a list from before agents that the settings page wouldn't have saved: over
// MaxAgentList models, or one that isn't valid or repeats another.
func checkLegacyModelList(list []agent.AIModel) error {
	if len(list) > agent.MaxAgentList {
		return fmt.Errorf("%d models, over %d", len(list), agent.MaxAgentList)
	}
	for i, m := range list {
		if !m.Valid() || slices.Contains(list[:i], m) {
			return fmt.Errorf("model %d isn't valid or repeats another", i+1)
		}
	}
	return nil
}
