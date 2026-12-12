// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// AddRunnerContainerOption adds an Actions runner container in the install account's rootless Podman
type AddRunnerContainerOption struct {
	// Labels, `name` or `name:docker://image`; act_runner's defaults when empty
	Labels []string `json:"labels"`
}

// FleetStatus is the instance runner fleet: its repository's head against the applied fleet, the applied fleet's
// templates and runners, the last apply that isn't applied, and the machine's capacity
type FleetStatus struct {
	Repository     *FleetRepository    `json:"repository"`
	RepositoryGone bool                `json:"repository_gone"`
	ContainersOn   bool                `json:"containers_on"`
	Head           *FleetHeadStatus    `json:"head"`
	Applied        *FleetAppliedStatus `json:"applied"`
	Last           *FleetLastStatus    `json:"last"`
	Capacity       *FleetCapacity      `json:"capacity"`
	// why capacity is null: containers_off, unknown, gated or none
	CapacityAbsent string `json:"capacity_absent,omitempty"`
	// something moves: an image build, a runner starting or leaving, a running job
	Busy bool `json:"busy"`
}

// FleetRepository is the hidden repository whose runners/ folder holds the fleet
type FleetRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	HTMLURL  string `json:"html_url"`
	// empty when HTTP git is off
	CloneURL string `json:"clone_url"`
	// empty when SSH is off
	SSHURL string `json:"ssh_url"`
}

// FleetHeadStatus is the fleet repository's default branch against the applied fleet
type FleetHeadStatus struct {
	Commit     string         `json:"commit"`
	ReadFailed bool           `json:"read_failed"`
	Problems   []FleetProblem `json:"problems"`
	Templates  int            `json:"templates"`
	Runners    int            `json:"runners"`
	// the applied fleet came from this commit
	SameCommit bool `json:"same_commit"`
	// commits after the applied commit, only when that is an ancestor of the head
	Ahead *int `json:"ahead,omitempty"`
	// its runners/ isn't the applied fleet
	SpecDiffers bool `json:"spec_differs"`
	// the runners follow it already, nothing to apply
	Applied bool `json:"applied"`
	// the runners would follow it, but an image of theirs is gone, so applying it builds it again
	ImageMissing bool          `json:"image_missing"`
	Gates        []string      `json:"gates"`
	Needs        []string      `json:"needs"`
	Changes      []FleetChange `json:"changes"`
}

// FleetProblem is one problem in one of the fleet's files; line 0 is the file as a whole
type FleetProblem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// FleetChange is how applying the head changes one template
type FleetChange struct {
	Template string `json:"template"`
	// added, removed or changed
	Kind   string   `json:"kind"`
	From   int      `json:"from"`
	To     int      `json:"to"`
	Fields []string `json:"fields"`
	// its runners are replaced; a recipe template's only once its image is built and differs
	MayReplace bool `json:"may_replace"`
}

// FleetAppliedStatus is the fleet the runners follow
type FleetAppliedStatus struct {
	ID        int64                 `json:"id"`
	Commit    string                `json:"commit"`
	How       string                `json:"how"`
	By        *User                 `json:"by"`
	AppliedAt time.Time             `json:"applied_at"`
	SameRepo  bool                  `json:"same_repo"`
	Templates []FleetTemplateStatus `json:"templates"`
}

// FleetTemplateStatus is an applied template and its runners, or a removed one whose runners are leaving
type FleetTemplateStatus struct {
	Name     string            `json:"name"`
	Removed  bool              `json:"removed"`
	Labels   []string          `json:"labels"`
	Image    string            `json:"image"`
	CPU      float64           `json:"cpu"`
	Memory   int64             `json:"memory"`
	Lifetime string            `json:"lifetime"`
	Count    int               `json:"count"`
	Policy   FleetPolicy       `json:"policy"`
	Caches   []string          `json:"caches"`
	Ready    int               `json:"ready"`
	Starting int               `json:"starting"`
	Leaving  int               `json:"leaving"`
	Runners  []FleetRunnerSlot `json:"runners"`
}

// FleetPolicy is which jobs a template's runners take: none listed is any
type FleetPolicy struct {
	Repos   []string `json:"repos"`
	Refs    []string `json:"refs"`
	Events  []string `json:"events"`
	Secrets []string `json:"secrets"`
}

// FleetRunnerSlot is one runner place of a template
type FleetRunnerSlot struct {
	Slot   FleetSlot    `json:"slot"`
	Runner *FleetRunner `json:"runner"`
	Job    *FleetJob    `json:"job"`
}

// FleetSlot is where a runner place stands
type FleetSlot struct {
	Idx int `json:"idx"`
	// creating, loading, ready, retiring or deleting
	Phase   string    `json:"phase"`
	Since   time.Time `json:"since"`
	Commit  string    `json:"commit"`
	Current bool      `json:"current"`
}

// FleetRunner is a fleet slot's runner row
type FleetRunner struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// active, idle or offline
	Status   string   `json:"status"`
	Version  string   `json:"version"`
	Busy     bool     `json:"busy"`
	Disabled bool     `json:"disabled"`
	Labels   []string `json:"labels"`
}

// FleetJob is the job a fleet runner is running
type FleetJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	RunID      int64  `json:"run_id"`
	RunURL     string `json:"run_url"`
	Repository string `json:"repository"`
}

// FleetLastStatus is the newest apply when it isn't applied
type FleetLastStatus struct {
	ID     int64  `json:"id"`
	Commit string `json:"commit"`
	How    string `json:"how"`
	// building, waiting, refused or skipped
	State   string             `json:"state"`
	Message string             `json:"message"`
	By      *User              `json:"by"`
	At      time.Time          `json:"at"`
	Images  []FleetImageStatus `json:"images"`
}

// FleetImageStatus is an image of an apply that isn't applied
type FleetImageStatus struct {
	Template string `json:"template"`
	// building, ready or failed
	State  string `json:"state"`
	Digest string `json:"digest"`
	Log    string `json:"log"`
}

// FleetCapacity compares the fleet's peak with the machine
type FleetCapacity struct {
	CPUs           float64 `json:"cpus"`
	Memory         int64   `json:"memory"`
	PeakCPUs       float64 `json:"peak_cpus"`
	PeakMemory     int64   `json:"peak_memory"`
	LimitsEnforced bool    `json:"limits_enforced"`
	// Add runner containers, which the peak counts
	OutsideFleet int `json:"outside_fleet"`
}

// ApplyFleetOption applies the fleet repository's head
type ApplyFleetOption struct {
	// the head commit you checked; a moved head is refused
	// required: true
	Commit string `json:"commit" binding:"Required"`
	// the machine doesn't enforce runner limits, and that's fine
	ConfirmLimits bool `json:"confirm_limits"`
	// the fleet's peak is more than the machine has, and that's fine
	ConfirmCapacity bool `json:"confirm_capacity"`
}

// FleetApplyResult is an apply that went through: applied, or approved with its images building
type FleetApplyResult struct {
	ID      int64  `json:"id"`
	Commit  string `json:"commit"`
	How     string `json:"how"`
	State   string `json:"state"`
	Message string `json:"message"`
}

// FleetApplyError is an apply refused
type FleetApplyError struct {
	Message string `json:"message"`
	// the confirmations it needs: limits, capacity
	Needs []string `json:"needs,omitempty"`
	// the runners already follow this commit
	AlreadyApplied bool `json:"already_applied,omitempty"`
}

// FleetDeployOption deploys runners of one runner template, new or one the fleet has: it writes the template and its
// count in runners/ of the fleet repository, made first when there is none, and applies that commit
type FleetDeployOption struct {
	// the fleet repository's ID as GET /admin/actions/fleet answers it, 0 when there is none
	RepoID int64 `json:"repo_id"`
	// its default branch's head as GET /admin/actions/fleet answers it, "" when there is none; a moved head is refused
	Head string `json:"head"`
	// the template to change, empty for a new one
	Template string `json:"template"`
	// a new template's name, empty to take it from its first label
	Name string `json:"name"`
	// the labels runs-on matches; a new template's are required, empty keeps a template's
	Labels []string `json:"labels"`
	// the job image, like docker.gitea.com/runner-images:ubuntu-24.04; empty keeps a template's
	From string `json:"from"`
	// CPUs per runner, like 2; empty keeps a template's
	CPU string `json:"cpu"`
	// memory per runner, like 3G; empty keeps a template's
	Memory string `json:"memory"`
	// long-lived or per-job; empty keeps a template's
	Lifetime string `json:"lifetime"`
	// how many runners, 0 to 32
	Count int `json:"count"`
	// runner containers outside the fleet that carry one of the labels, removed to make way
	Remove []int64 `json:"remove"`
	// the machine doesn't enforce runner limits, and that's fine
	ConfirmLimits bool `json:"confirm_limits"`
	// the fleet's peak is more than the machine has, and that's fine
	ConfirmCapacity bool `json:"confirm_capacity"`
	// check only: answers what a deploy would do and writes nothing
	Check bool `json:"check"`
}

// FleetDeployClash is a runner outside the fleet that carries one of the template's labels
type FleetDeployClash struct {
	ID     int64    `json:"id"`
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
	Busy   bool     `json:"busy"`
	// a runner container, which remove can name
	Removable bool   `json:"removable"`
	Problem   string `json:"problem"`
}

// FleetDeployResult is what a check found, or what a deploy did
type FleetDeployResult struct {
	// the fleet repository, or the one a deploy makes
	Repository string `json:"repository"`
	NewRepo    bool   `json:"new_repo"`
	Template   string `json:"template"`
	Count      int    `json:"count"`
	WasCount   int    `json:"was_count"`
	// the default branch takes no direct commit, so a deploy opens a pull request instead
	Protected bool `json:"protected"`
	// problems in the template or count, as file:line field: message
	Problems []string `json:"problems"`
	// what else stops the deploy: runners in the way, changes waiting for an apply, gates
	Refusals []string           `json:"refusals"`
	Clashes  []FleetDeployClash `json:"clashes"`
	// the confirmations it needs: limits, capacity
	Needs    []string       `json:"needs"`
	Capacity *FleetCapacity `json:"capacity,omitempty"`
	// the deploy's commit on the default branch
	Commit string `json:"commit,omitempty"`
	// the pull request a protected default branch got instead
	PullURL string `json:"pull_url,omitempty"`
	// applied, or building when its images are built first; empty when the commit wasn't applied
	Applied string `json:"applied,omitempty"`
	// why the commit wasn't applied: it stays as a change the Fleet page offers to apply
	ApplyError   string   `json:"apply_error,omitempty"`
	Removed      []string `json:"removed"`
	RemoveErrors []string `json:"remove_errors"`
}

// StartFleetTrialOption starts a trial of a runner template on one job: a runner of its own, made from the template on
// a branch of the fleet repository, that takes that job only, with no secrets and read-only access to the job's
// repository
type StartFleetTrialOption struct {
	// a branch of the fleet repository
	// required: true
	Branch string `json:"branch" binding:"Required"`
	// the branch head you checked; a moved branch is refused
	// required: true
	Commit string `json:"commit" binding:"Required"`
	// required: true
	Template string `json:"template" binding:"Required"`
	// a waiting job, taken as it is, or a job that finished in the last 7 days in a finished run, which is re-run for
	// the trial with the jobs that need it
	// required: true
	JobID int64 `json:"job_id" binding:"Required"`
}

// FleetTrial is a runner template trial
type FleetTrial struct {
	ID       int64    `json:"id"`
	Template string   `json:"template"`
	Branch   string   `json:"branch"`
	Commit   string   `json:"commit"`
	Labels   []string `json:"labels"`
	// building, creating, loading, ready, running, deleting or ended
	Phase string `json:"phase"`
	// once it ends: the job's result (success, failure, cancelled, skipped), timedout, stopped or failed
	Outcome string `json:"outcome"`
	// why it failed or stopped, with the end of a failed build's log
	Message string `json:"message"`
	// what the job may need that a trial doesn't give
	Hints []string `json:"hints"`
	// requests its job's credentials made that a trial refuses, "METHOD path"
	Refused []string `json:"refused"`
	// the job it takes; 0 while a re-run's job isn't taken yet
	JobID      int64     `json:"job_id"`
	JobName    string    `json:"job_name"`
	RunID      int64     `json:"run_id"`
	RunURL     string    `json:"run_url"`
	Repository string    `json:"repository"`
	StartedBy  *User     `json:"started_by"`
	Created    time.Time `json:"created_at"`
	Deadline   time.Time `json:"deadline"`
}

// FleetTrialJob is a job a template's trial could take
type FleetTrialJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	RunID      int64  `json:"run_id"`
	RunURL     string `json:"run_url"`
	Repository string `json:"repository"`
	// a finished job, re-run for the trial
	Rerun bool `json:"rerun"`
	// what the job may need that a trial doesn't give
	Hints   []string  `json:"hints"`
	Updated time.Time `json:"updated_at"`
}

// FleetTrialJobs are the jobs a template on a branch could try: waiting ones first, then finished ones, newest first
type FleetTrialJobs struct {
	Branch   string          `json:"branch"`
	Commit   string          `json:"commit"`
	Template string          `json:"template"`
	Labels   []string        `json:"labels"`
	Jobs     []FleetTrialJob `json:"jobs"`
}
