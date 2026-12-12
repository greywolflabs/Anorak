// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// RunnerFleet is what list_runner_templates answers: the templates in the fleet repository's runners/ at its default
// branch head, or at the task's fleet draft, and how the applied fleet's runners stand
type RunnerFleet struct {
	Repository   string               `json:"repository"`
	Branch       string               `json:"branch"`
	Head         string               `json:"head"`
	Draft        *RunnerFleetDraft    `json:"draft,omitempty"` // when the task's draft is what's listed
	ContainersOn bool                 `json:"containers_on"`
	Templates    []RunnerTemplate     `json:"templates"`
	FleetFile    *RunnerFleetFile     `json:"fleet_file,omitempty"` // with a template asked for, or when every text fits
	Note         string               `json:"note,omitempty"`
	Problems     []RunnerFleetProblem `json:"problems"` // why the head doesn't load
	Applied      *RunnerFleetApplied  `json:"applied"`  // nil before the first apply
	Changes      []RunnerFleetChange  `json:"changes"`  // what applying the head would change
}

type RunnerTemplate struct {
	Name     string               `json:"name"`
	File     string               `json:"file"`
	Labels   []string             `json:"labels,omitempty"`
	Image    *RunnerTemplateImage `json:"image,omitempty"`
	CPU      string               `json:"cpu,omitempty"`
	Memory   string               `json:"memory,omitempty"`
	Lifetime string               `json:"lifetime,omitempty"`
	Repos    []string             `json:"repos,omitempty"`
	Refs     []string             `json:"refs,omitempty"`
	Events   []string             `json:"events,omitempty"`
	Secrets  []string             `json:"secrets,omitempty"`
	Cache    []string             `json:"cache,omitempty"`
	Count    int                  `json:"count"`
	Content  string               `json:"content,omitempty"`
}

type RunnerTemplateImage struct {
	From          string   `json:"from,omitempty"`
	Packages      []string `json:"packages,omitempty"`
	Run           []string `json:"run,omitempty"`
	Containerfile string   `json:"containerfile,omitempty"`
}

type RunnerFleetFile struct {
	Content string `json:"content"`
}

type RunnerFleetProblem struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message,omitempty"`
}

type RunnerFleetApplied struct {
	Commit     string                       `json:"commit"`
	SameAsHead bool                         `json:"same_as_head"`
	Ahead      *int                         `json:"ahead,omitempty"` // the head's commits after it
	Templates  []RunnerFleetAppliedTemplate `json:"templates"`
}

type RunnerFleetAppliedTemplate struct {
	Name     string              `json:"name"`
	Count    int                 `json:"count"`
	Ready    int                 `json:"ready"`
	Starting int                 `json:"starting"`
	Leaving  int                 `json:"leaving"`
	Busy     int                 `json:"busy"`
	Removed  bool                `json:"removed,omitempty"`
	Runners  []RunnerFleetRunner `json:"runners,omitempty"` // a site administrator's agent's only
}

type RunnerFleetRunner struct {
	Name    string          `json:"name"`
	Status  string          `json:"status"`
	Version string          `json:"version"`
	Job     *RunnerFleetJob `json:"job,omitempty"`
}

type RunnerFleetJob struct {
	Name       string `json:"name"`
	RunURL     string `json:"run_url"`
	Repository string `json:"repository"`
}

type RunnerFleetChange struct {
	Template string   `json:"template"`
	Kind     string   `json:"kind"` // added, removed, changed
	From     int      `json:"from"`
	To       int      `json:"to"`
	Fields   []string `json:"fields,omitempty"`
}

// RunnerFleetDraft is the task's own draft of the fleet: its branch in the fleet repository and what it changes
type RunnerFleetDraft struct {
	Branch  string             `json:"branch"`
	Head    string             `json:"head"`
	Behind  bool               `json:"behind,omitempty"` // production took changes since the draft started
	Changes []RunnerChangeFile `json:"changes"`
}

// RunnerTemplateDraft is a template draft_runner_template made from a repository's files
type RunnerTemplateDraft struct {
	Name         string                   `json:"name"`
	File         string                   `json:"file"`
	Content      string                   `json:"content"`
	Repository   string                   `json:"repository"`
	Ref          string                   `json:"ref"`
	Signals      []RunnerDraftSignal      `json:"signals"`
	Alternatives []RunnerDraftAlternative `json:"alternatives,omitempty"`
	Notes        []string                 `json:"notes,omitempty"`
}

type RunnerDraftSignal struct {
	File  string `json:"file"`
	Found string `json:"found"`
}

type RunnerDraftAlternative struct {
	Stack string `json:"stack"`
	From  string `json:"from"`
}

// RunnerDraftWrite is what draft_runner_template is given: template files to write (null removes one with its count)
// and runner counts, or with neither a repository's files to make a template from; update picks "mine" or
// "production" for each file both the draft and production changed
type RunnerDraftWrite struct {
	Templates map[string]*string `json:"templates,omitempty"`
	Counts    map[string]int     `json:"counts,omitempty"`
	Head      string             `json:"head,omitempty"` // the draft's head the write is based on; templates need it
	Update    map[string]string  `json:"update,omitempty"`
	Repo      string             `json:"repo,omitempty"`
	Stack     string             `json:"stack,omitempty"`
	Name      string             `json:"name,omitempty"`
}

// RunnerDraft is what draft_runner_template answers: the task's fleet draft after the write
type RunnerDraft struct {
	Repository string               `json:"repository"`
	Branch     string               `json:"branch"`
	Head       string               `json:"head"`
	Changes    []RunnerChangeFile   `json:"changes"` // what the draft changes against production
	Counts     []string             `json:"counts"`  // like "go 2 → 5"
	Problems   []RunnerFleetProblem `json:"problems"`
	Updated    bool                 `json:"updated,omitempty"` // production's changes were brought in first
	Made       *RunnerTemplateDraft `json:"made,omitempty"`
	Next       string               `json:"next"`
}

// RunnerChange is what propose_runner_change's approved call sends: the draft's head its card showed and the note
type RunnerChange struct {
	Head  string `json:"head,omitempty"`
	Title string `json:"title,omitempty"`
}

type RunnerChangeFile struct {
	Path string `json:"path"`
	Op   string `json:"op"` // create, update or delete
}

// RunnerChangeReady is what propose_runner_change answers: the draft its card in the chat shows
type RunnerChangeReady struct {
	Repo   string             `json:"repo"`
	Branch string             `json:"branch"`
	Head   string             `json:"head"`
	Files  []RunnerChangeFile `json:"files"`
	Counts []string           `json:"counts"`
	URL    string             `json:"url"`
	State  string             `json:"state"`
	Next   string             `json:"next"`
}
