// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// AgentProfile is one of your agents: a named engine, model and effort with your own instructions
type AgentProfile struct {
	ID int64 `json:"id"`
	// unique among your agents, whatever its case; at most 64 characters
	Name   string `json:"name"`
	Engine string `json:"engine"`
	// empty for the engine's default
	Model string `json:"model"`
	// empty for the engine's own
	Effort string `json:"effort"`
	// the model server of the task's agent host its model is on, empty for the engine's sign-in
	ModelServer string `json:"model_server"`
	// own or admin, set with model_server
	ModelServerSource string `json:"model_server_source"`
	// added to the system prompt after Anorak's own rules; at most 8,000 characters
	Instructions string `json:"instructions"`
	// swagger:strfmt date-time
	Created time.Time `json:"created"`
	// swagger:strfmt date-time
	Updated time.Time `json:"updated"`
}

// CreateAgentProfileOption adds an agent
type CreateAgentProfileOption struct {
	// required: true
	Name string `json:"name"`
	// required: true
	Engine string `json:"engine"`
	// empty for the engine's default, else letters, digits and ._:/[]- not starting with a punctuation mark
	Model string `json:"model"`
	// empty for the engine's own
	Effort       string `json:"effort"`
	Instructions string `json:"instructions"`
}

// EditAgentProfileOption changes the fields of an agent it sets
type EditAgentProfileOption struct {
	Name         *string `json:"name"`
	Engine       *string `json:"engine"`
	Model        *string `json:"model"`
	Effort       *string `json:"effort"`
	Instructions *string `json:"instructions"`
}

// AgentProfileUses is where an agent is used
type AgentProfileUses struct {
	// its place in your Coding agents, from 1; 0 when it's not there
	CodingPlace int `json:"coding_place"`
	// its place in your Reviewers, from 1; 0 when it's not there
	ReviewerPlace int `json:"reviewer_place"`
	// how many of your open tasks run as it or have it as a reviewer; they keep their copy when it's deleted
	OpenTasks int `json:"open_tasks"`
}

// AgentLists are your Coding agents, the first being your default, and your Reviewers, as agent IDs in order
type AgentLists struct {
	// at most 16, each once
	Coding []int64 `json:"coding"`
	// at most 16, each once; a new task takes the first 8
	Reviewers []int64 `json:"reviewers"`
}

// AgentPermissions is what agents may do in your tasks: each group's key (commands, everyday, pipelines, drive, connections,
// repo_settings, access, secrets, delete, site_admin) to its answer, do, ask or never
type AgentPermissions map[string]string
