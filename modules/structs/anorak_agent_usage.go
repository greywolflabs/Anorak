// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// AgentUsageLimits are your plan limits as the engines said them on the agent hosts you're signed in on
type AgentUsageLimits struct {
	// Engines are one card per engine and group of hosts whose windows match, empty when no sign-in reports limits
	Engines []*AgentLimitCard `json:"engines"`
	// Checked is the oldest check of the windows shown, null when there are none
	Checked *time.Time `json:"checked"`
}

// AgentLimitCard is an engine's plan limits on one host, or on hosts whose windows all match
type AgentLimitCard struct {
	Engine string `json:"engine"`
	// Hosts are the hosts it shows: more than one when their windows match, which doesn't say they share an account
	Hosts []*AgentLimitHost `json:"hosts"`
	// Limited is the engine saying at its last check that the plan refuses work now
	Limited bool                `json:"limited"`
	Windows []*AgentLimitWindow `json:"windows"`
}

// AgentLimitHost is an agent host a limit card shows
type AgentLimitHost struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// AgentLimitWindow is one limit window, such as a 5-hour or weekly one
type AgentLimitWindow struct {
	// Name is the engine's: five_hour, seven_day, seven_day_opus, codex.primary, codex.secondary, ...
	Name string `json:"name"`
	// Label is the engine's own name for a window of one model, empty otherwise
	Label string `json:"label"`
	// Minutes is the window's length, 0 when the engine doesn't say
	Minutes int `json:"minutes"`
	// UsedPercent and LeftPercent are null once the window reset since its check: a new check says how much is left
	UsedPercent *int      `json:"used_percent"`
	LeftPercent *int      `json:"left_percent"`
	ResetsAt    time.Time `json:"resets_at"`
	Checked     time.Time `json:"checked"`
	// ResetSinceCheck is a window whose reset time passed after its check
	ResetSinceCheck bool `json:"reset_since_check"`
	// Limited is the engine saying the window is at its limit, false once it reset
	Limited bool `json:"limited"`
	// Pace compares the use with an even use of the window: on_pace, under_pace or ahead_of_pace, empty when unknown
	Pace string `json:"pace"`
	// PacePercent is how much of the window has passed, null when unknown
	PacePercent *int `json:"pace_percent"`
}

// AgentUsageTokens are the tokens the turns run on your sign-ins used over a range, by the engines' count
type AgentUsageTokens struct {
	// Range is today, 7d or 30d
	Range string `json:"range"`
	// TimeZone is the IANA time zone the days are counted in
	TimeZone string `json:"time_zone"`
	// From is the start of the range's first day
	From  time.Time         `json:"from"`
	Total *AgentTokenCounts `json:"total"`
	// Days are every day of the range, oldest first, each with the tokens per engine
	Days []*AgentTokenDay `json:"days"`
	// Models are the tokens per engine and model, most first
	Models []*AgentTokenModel `json:"models"`
	// Tasks are the 10 tasks that used the most
	Tasks []*AgentTokenTask `json:"tasks"`
}

// AgentTokenCounts are token counts as the engines report them
type AgentTokenCounts struct {
	// Input counts cache writes too
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	CacheRead int64 `json:"cache_read"`
	// SubAgents are the tokens of sub-agents an engine counts apart from its turns (Codex), one number with no split
	SubAgents int64 `json:"sub_agents"`
	// Tokens is all of them
	Tokens int64 `json:"tokens"`
}

// AgentTokenDay is one day's tokens per engine
type AgentTokenDay struct {
	// Day is the date in the time zone, as 2006-01-02
	Day     string                 `json:"day"`
	Tokens  int64                  `json:"tokens"`
	Engines []*AgentTokenDayEngine `json:"engines"`
}

// AgentTokenDayEngine is an engine's tokens on a day
type AgentTokenDayEngine struct {
	Engine string `json:"engine"`
	Tokens int64  `json:"tokens"`
}

// AgentTokenModel is the tokens of an engine's turns on one model
type AgentTokenModel struct {
	Engine string `json:"engine"`
	// Model is the one the engine said the turns ran on, empty when it didn't say
	Model string `json:"model"`
	// Input, Output, CacheRead and Tokens are the turns' own; SubAgents are their Codex sub-agents', which may have run on
	// another model
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	CacheRead int64 `json:"cache_read"`
	Tokens    int64 `json:"tokens"`
	SubAgents int64 `json:"sub_agents"`
	// CachedPercent is the share of Tokens read from the cache
	CachedPercent int `json:"cached_percent"`
}

// AgentTokenTask is a task's tokens
type AgentTokenTask struct {
	// Tokens include its sub-agents'
	Tokens int64 `json:"tokens"`
	// Task is null when it was deleted or you can't see it now: its tokens still count
	Task *AgentTokenTaskRef `json:"task"`
}

// AgentTokenTaskRef names a task you can see
type AgentTokenTaskRef struct {
	Index      int64  `json:"index"`
	Title      string `json:"title"`
	Repository string `json:"repository"`
	HTMLURL    string `json:"html_url"`
}
