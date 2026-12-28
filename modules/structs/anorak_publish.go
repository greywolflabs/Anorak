// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// PublishState is where a repository is published on a Git host and how its pushes are going
// swagger:model
type PublishState struct {
	Published bool `json:"published"`
	// github, gitlab or bitbucket
	Host string `json:"host,omitzero"`
	// a self-hosted GitLab's address; empty for github.com and gitlab.com
	BaseURL string `json:"base_url,omitzero"`
	// GitHub, GitLab or Bitbucket, and where: github.com, gitlab.com, the self-hosted GitLab's host or bitbucket.org
	HostName string `json:"host_name,omitzero"`
	Address  string `json:"address,omitzero"`
	// the namespace (user, organization or group) and name on the host
	Owner string `json:"owner,omitzero"`
	Name  string `json:"name,omitzero"`
	// the repository's page on the host
	URL     string `json:"url,omitzero"`
	Private bool   `json:"private,omitzero"`
	// default (the default branch and tags), all (all branches and tags) or manual (only Push now)
	Sync string `json:"sync,omitzero"`
	// queued, pushing, published, retrying, paused, or stopping while a push ends after Stop publishing
	State string `json:"state,omitzero"`
	// why it is paused or retrying: diverged, no_admin, sign_in, token_refused, host_gone, secrets, check_failed,
	// lfs_missing, lfs_refused, push_refused, not_allowed, not_publishable, unreachable
	Reason  string `json:"reason,omitzero"`
	Message string `json:"message,omitzero"`
	// branches the host has commits on that Anorak doesn't
	Branches []PublishBranch `json:"branches,omitzero"`
	// tags the host has at another commit, which are never moved
	TagsNotMoved []string `json:"tags_not_moved,omitzero"`
	// refs that don't point at a commit, which aren't sent
	NotSent  []string         `json:"not_sent,omitzero"`
	Findings []PublishFinding `json:"findings,omitzero"`
	// findings past the list
	MoreFindings int `json:"more_findings,omitzero"`
	// changes too big for the public check to read
	SkippedChanges int        `json:"skipped_changes,omitzero"`
	LastPush       *time.Time `json:"last_push,omitzero"`
	NextTry        *time.Time `json:"next_try,omitzero"`
	// the login on the host it pushes as, and whose sign-in that is: repository, or account (PushesFor's)
	PushesAs   string `json:"pushes_as,omitzero"`
	PushesWith string `json:"pushes_with,omitzero"`
	PushesFor  string `json:"pushes_for,omitzero"`
	// the Anorak user who published it
	Publisher string `json:"publisher,omitzero"`
	// an admin let one push go without the public check: who, when, and whether it is still to come
	SkippedCheckBy      string     `json:"skipped_check_by,omitzero"`
	SkippedCheckAt      *time.Time `json:"skipped_check_at,omitzero"`
	SkipCheckPending    bool       `json:"skip_check_pending,omitzero"`
	PublishAgainAllowed bool       `json:"publish_again_allowed,omitzero"`
	// another admin can take pushing over with their own sign-in (Use my sign-in)
	TakeOverAllowed bool `json:"take_over_allowed,omitzero"`
	// what runs before each push, and its attempts, one per branch or tag that has one
	BeforePush *PublishBeforePush `json:"before_push,omitzero"`
	Attempts   []PublishAttempt   `json:"attempts,omitzero"`
}

// PublishBeforePush is what runs before each push of a published repository
// swagger:model
type PublishBeforePush struct {
	// nothing, agent or pipeline
	Kind   string `json:"kind"`
	Engine string `json:"engine,omitzero"`
	Model  string `json:"model,omitzero"`
	Effort string `json:"effort,omitzero"`
	Prompt string `json:"prompt,omitzero"`
	// check: the agent only answers yes or no; commits: for a branch it may also add commits, which land on it first
	Mode string `json:"mode,omitzero"`
	// the admin it runs as, who saved it
	RunsAs string `json:"runs_as,omitzero"`
	// with commits: branch protection looks like it will refuse the agent's commits, and where
	Warning string `json:"warning,omitzero"`
	// the pipeline, for kind pipeline
	Pipeline *PublishBeforePipeline `json:"pipeline,omitzero"`
}

// PublishBeforePipeline is a pipeline that runs before each push
type PublishBeforePipeline struct {
	// its start rule's id, which the option's trigger names
	ID int64 `json:"id"`
	// its start rule's name
	Name string `json:"name"`
	// its pipeline repository's full name and file
	CIRepo string `json:"ci_repo"`
	File   string `json:"file"`
	// its page in the builder
	URL string `json:"url"`
	// why it can't run now: missing, off or broken; empty when it can
	Problem string `json:"problem,omitzero"`
}

// PublishBeforePushOption sets what runs before each push
// swagger:model
type PublishBeforePushOption struct {
	// nothing, agent or pipeline
	Kind   string `json:"kind" binding:"Required"`
	Engine string `json:"engine"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Prompt string `json:"prompt"`
	// check (the default) or commits
	Mode string `json:"mode"`
	// a pipeline's start rule id, for kind pipeline
	Trigger int64 `json:"trigger"`
}

// PublishAttempt is the before-push step's attempt on one branch or tag
// swagger:model
type PublishAttempt struct {
	Ref string `json:"ref"`
	// the branch or tag name
	Name string `json:"name"`
	// names this attempt; Skip this time, Push anyway and Check again send it back
	Attempt string `json:"attempt"`
	// what the ref pointed at (a commit, or an annotated tag) and the commit that is
	Object string `json:"object"`
	Commit string `json:"commit"`
	// starting, running, passed, held or retry
	State string `json:"state"`
	// why it is held: said_no, run_failed, cant_start, runs_as, actions_off, protected or rewritten; and in plain words, or the agent's reason
	Reason  string `json:"reason,omitzero"`
	Message string `json:"message,omitzero"`
	// the run deciding it
	RunURL      string     `json:"run_url,omitzero"`
	CommitCount int        `json:"commit_count,omitzero"`
	StartedAt   *time.Time `json:"started_at,omitzero"`
	// skipped or pushed_anyway: an admin let this attempt's commit go, who and when
	Decision  string     `json:"decision,omitzero"`
	DecidedBy string     `json:"decided_by,omitzero"`
	DecidedAt *time.Time `json:"decided_at,omitzero"`
	// approved and not on the host yet: the next push sends it
	WaitingToSend bool `json:"waiting_to_send,omitzero"`
	// with Check and add commits, the agent's task, its branch, and the commit it landed on the branch
	Task   int64  `json:"task,omitzero"`
	Branch string `json:"branch,omitzero"`
	Landed string `json:"landed,omitzero"`
}

// PublishAttemptOption names an attempt for Skip this time, Push anyway or Check again
// swagger:model
type PublishAttemptOption struct {
	Ref     string `json:"ref" binding:"Required"`
	Attempt string `json:"attempt" binding:"Required"`
}

// PublishBranch is a branch the host has commits on that Anorak doesn't
// swagger:model
type PublishBranch struct {
	Name   string `json:"name"`
	Ours   string `json:"ours"`
	Theirs string `json:"theirs"`
	// the host's commits Anorak doesn't have, newest first, at most 30, and how many there are in all
	Commits     []PublishCommit `json:"commits,omitzero"`
	CommitCount int             `json:"commit_count,omitzero"`
	// the host's page of those commits
	CompareURL string `json:"compare_url,omitzero"`
	// Anorak couldn't read the host's commits; Bring them in reads them again
	FetchFailed bool `json:"fetch_failed,omitzero"`
	// why the last Bring them in left the branch as it was: conflict, protected or unrelated, in plain words, and the
	// files that conflict
	NotMerged        string   `json:"not_merged,omitzero"`
	NotMergedMessage string   `json:"not_merged_message,omitzero"`
	Conflicts        []string `json:"conflicts,omitzero"`
}

// PublishCommit is one of the host's commits Anorak doesn't have
// swagger:model
type PublishCommit struct {
	SHA     string `json:"sha"`
	Summary string `json:"summary"`
	Author  string `json:"author"`
}

// PublishBringInOption brings the host's commits on a branch into Anorak
// swagger:model
type PublishBringInOption struct {
	Branch string `json:"branch" binding:"Required"`
	// the host's commit the card showed; empty for the one the publish state shows now
	Theirs string `json:"theirs"`
}

// PublishFinding is something the public check found: the rule, the file (empty for a commit message), the line and
// the commit, never the secret itself
// swagger:model
type PublishFinding struct {
	Rule     string `json:"rule"`
	RuleName string `json:"rule_name"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Commit   string `json:"commit"`
}

// PublishOption publishes a repository
// swagger:model
type PublishOption struct {
	// github (the default), gitlab or bitbucket
	Host string `json:"host"`
	// a self-hosted GitLab's address, as under Settings → Git hosts; empty for github.com and gitlab.com
	BaseURL string `json:"base_url"`
	// the user, organization or group, and the name; a GitLab group may be a subgroup path
	Owner string `json:"owner" binding:"Required"`
	Name  string `json:"name" binding:"Required"`
	// for a new repository on the host; an existing one keeps its own
	Private bool `json:"private"`
	// default, all or manual
	Sync string `json:"sync"`
	// what runs before each push; none for nothing
	BeforePush *PublishBeforePushOption `json:"before_push"`
	// a Bitbucket project's key for a new repository; empty for the workspace's default (its oldest project). Other
	// hosts and an existing repository take none
	Project string `json:"project"`
}

// PublishChangeOption changes how a published repository keeps up to date
// swagger:model
type PublishChangeOption struct {
	// default, all or manual
	Sync string `json:"sync" binding:"Required"`
	// what runs before each push, when it changes too; the same choice changes nothing
	BeforePush *PublishBeforePushOption `json:"before_push"`
}

// PublishPushOption pushes a published repository now
// swagger:model
type PublishPushOption struct {
	// push once without the public check, only when the check couldn't run
	SkipCheck bool `json:"skip_check"`
}

// PublishNotSecretOption marks one public check finding as not a secret
// swagger:model
type PublishNotSecretOption struct {
	Rule   string `json:"rule" binding:"Required"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Commit string `json:"commit" binding:"Required"`
}

// PublishOwners is who a repository can be published under on a host with the sign-in Anorak would use
// swagger:model
type PublishOwners struct {
	// the hosts the repository can be published to with a sign-in: GitHub, then each GitLab, then Bitbucket
	Hosts []PublishHost `json:"hosts"`
	// the host the owners are for: the asked one, else the first
	Host    string `json:"host,omitzero"`
	BaseURL string `json:"base_url,omitzero"`
	// repository (its own sign-in under Settings → Agents → Upstream), account (yours) or empty when there is none
	SignIn string `json:"sign_in"`
	Login  string `json:"login,omitzero"`
	// the login first, then its organizations or the groups it can make projects in; another owner can be typed
	Owners []string `json:"owners"`
}

// PublishHost is a host a repository can be published to
// swagger:model
type PublishHost struct {
	// github, gitlab or bitbucket
	Host string `json:"host"`
	// a self-hosted GitLab's address; empty for github.com and gitlab.com
	BaseURL string `json:"base_url,omitzero"`
	// GitHub, GitLab or Bitbucket
	Name string `json:"name"`
	// github.com, gitlab.com or the self-hosted GitLab's host
	Address string `json:"address"`
	// the login of the sign-in it would publish with
	Login string `json:"login"`
}

// PublishTarget is whether a repository can be published to a place on a host
// swagger:model
type PublishTarget struct {
	// new, existing_empty, existing_contained, or refused
	Status string `json:"status"`
	OK     bool   `json:"ok"`
	// when refused: a code and the reason in plain words
	Reason  string `json:"reason,omitzero"`
	Message string `json:"message,omitzero"`
	// the host didn't say whether the sign-in may push to the existing repository: the first push tells
	PushUnknown bool `json:"push_unknown,omitzero"`
	// for a new Bitbucket repository: the workspace's projects it can go in, and whether Bitbucket wouldn't let the
	// sign-in read them (a project's key can still be given)
	Projects       []PublishProject `json:"projects,omitzero"`
	ProjectsUnread bool             `json:"projects_unread,omitzero"`
}

// PublishProject is a Bitbucket project a new repository can go in
// swagger:model
type PublishProject struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}
