// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// RunnerFleet is what list_runner_templates answers: the templates in the fleet repository's runners/ at its default
// branch head, and how the applied fleet's runners stand
type RunnerFleet struct {
	Repository   string               `json:"repository"`
	Branch       string               `json:"branch"`
	Head         string               `json:"head"`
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

// RunnerTemplateDraft is what draft_runner_template answers: a template file to propose, from a repository's files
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

// RunnerChange is what propose_runner_change is given: template files to write (null removes one with its count) and
// runner counts; the approved call adds the branch, title and head its card showed
type RunnerChange struct {
	Templates map[string]*string  `json:"templates,omitempty"`
	Counts    map[string]int      `json:"counts,omitempty"`
	Title     string              `json:"title,omitempty"`
	NewBranch string              `json:"new_branch,omitempty"`
	Expect    *RunnerChangeExpect `json:"expect,omitempty"`
}

// RunnerChangeExpect is the fleet repository's head a card was read at, with the blobs of the files it changes there
type RunnerChangeExpect struct {
	Commit string            `json:"commit"`
	Blobs  map[string]string `json:"blobs"`
}

// RunnerChangeCheck is what a propose_runner_change card shows
type RunnerChangeCheck struct {
	Repo          string             `json:"repo"`
	BaseBranch    string             `json:"base_branch"`
	Branch        string             `json:"branch"`
	Title         string             `json:"title"`
	Files         []RunnerChangeFile `json:"files"`
	Counts        []string           `json:"counts"`
	ApplyNotes    []string           `json:"apply_notes"`
	ApplyConfirms []string           `json:"apply_confirms"`
	Expect        RunnerChangeExpect `json:"expect"`
}

type RunnerChangeFile struct {
	Path string `json:"path"`
	Op   string `json:"op"` // create, update or delete
}

// RunnerChangePull is the pull request propose_runner_change opened
type RunnerChangePull struct {
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	URL    string `json:"url"`
}
