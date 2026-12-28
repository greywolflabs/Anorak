// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/secretscan"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// Publishing a repository to GitHub, GitLab or Bitbucket (issue 1598, rules 1-10): a
// repository admin publishes it, Anorak makes the repository there and keeps it up to date, never overwriting anything
// there.

// How a published repository keeps up to date (rule 6).
const (
	PublishSyncDefault = "default" // the default branch and tags
	PublishSyncAll     = "all"     // all branches and tags
	PublishSyncManual  = "manual"  // only when an admin presses Push now
)

// A publish's state.
const (
	publishQueued    = "queued"
	publishPushing   = "pushing"
	publishPublished = "published"
	publishRetrying  = "retrying"
	publishPaused    = "paused"
	publishStopping  = "stopping" // Stop publishing came while a push ran: the row goes, and the place on the host with it, when it ends
)

// Why a publish is paused or retrying.
const (
	publishDiverged       = "diverged"
	publishNoAdmin        = "no_admin"
	publishNoSignIn       = "sign_in"
	publishTokenRefused   = "token_refused"
	publishHostGone       = "host_gone"
	publishSecrets        = "secrets"
	publishCheckFailed    = "check_failed"
	publishLFSMissing     = "lfs_missing"
	publishLFSRefused     = "lfs_refused"
	publishPushRefused    = "push_refused"
	publishNotAllowed     = "not_allowed"
	publishNotPublishable = "not_publishable"
	publishUnreachable    = "unreachable"
)

// publishAgainReasons are the pauses only Publish again ends: whose sign-in pushes, or where, has to change.
var publishAgainReasons = []string{publishNoAdmin, publishNoSignIn, publishTokenRefused, publishHostGone}

// takeOverReasons are the pauses another admin ends with their own sign-in (Use my sign-in, rule 2).
var takeOverReasons = []string{publishNoAdmin, publishNoSignIn, publishTokenRefused}

// publishTargetsLock is held while a publish target is checked and taken, and while a push mirror is added, so two
// writers never pass their checks at once (rule 5).
const publishTargetsLock = "anorak_publish_targets"

var (
	errPublishForbidden = agentErr(http.StatusForbidden, "forbidden", "only a repository admin publishes a repository")
	errNotPublished     = agentErr(http.StatusNotFound, "not_published", "the repository isn't published")
	errPublishSync      = agentErr(http.StatusUnprocessableEntity, "invalid", "sync is default, all or manual")
	errPublishNoSignIn  = agentErr(http.StatusConflict, "no_sign_in", "sign in to the host first, in Settings → AI → Git hosts")
	errPublishStopping  = agentErr(http.StatusConflict, "stopping", "publishing is stopping: the push that was running ends first")
)

// publishDetail is what the card shows about the last push: what holds it, what was left alone.
type publishDetail struct {
	Message  string               `json:"message,omitzero"`
	Branches []api.PublishBranch  `json:"branches,omitzero"`
	Tags     []string             `json:"tags,omitzero"`
	NotSent  []string             `json:"not_sent,omitzero"`
	Findings []secretscan.Finding `json:"findings,omitzero"`
	More     int                  `json:"more,omitzero"`
	Skipped  int                  `json:"skipped,omitzero"`
	Bases    map[string]string    `json:"bases,omitzero"` // where each differing branch and the host's meet, for the compare page
}

func readPublishDetail(row *anorak_model.Publish) publishDetail {
	var d publishDetail
	if row.Detail != "" {
		_ = json.Unmarshal([]byte(row.Detail), &d)
	}
	return d
}

func (d publishDetail) String() string {
	b, _ := json.Marshal(d)
	return string(b)
}

// publishAdmin refuses anyone but an admin of the repository, read afresh.
func publishAdmin(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	if doer == nil {
		return errPublishForbidden
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if !perm.IsAdmin() {
		return errPublishForbidden
	}
	return nil
}

// Publishable says why a repository can't be published, or nothing when it can (rule 5): not an archived repository,
// not a pull mirror, whose code lives elsewhere, and not a project without code.
func Publishable(ctx context.Context, repo *repo_model.Repository) (string, error) {
	switch {
	case repo.IsArchived:
		return "archived", nil
	case repo.IsMirror:
		return "pull_mirror", nil
	}
	project, err := anorak_model.ProjectOf(ctx, repo.ID)
	if err != nil || project != nil {
		return "project", err
	}
	return "", nil
}

func checkPublishable(ctx context.Context, repo *repo_model.Repository) error {
	why, err := Publishable(ctx, repo)
	switch {
	case err != nil:
		return err
	case why == "archived":
		return agentErr(http.StatusConflict, why, "an archived repository can't be published")
	case why == "pull_mirror":
		return agentErr(http.StatusConflict, why, "a pull mirror can't be published: its code lives elsewhere")
	case why != "":
		return agentErr(http.StatusConflict, why, "a project without code can't be published")
	}
	return nil
}

// publishSigner is the sign-in a publish uses (rule 2): on GitHub the repository's own, else the person's account
// sign-in; on a GitLab or Bitbucket the person's account sign-in to it, since a repository's own sign-in is GitHub's.
func publishSigner(ctx context.Context, repo *repo_model.Repository, person *user_model.User, kind, base string) (*upstreamSigner, error) {
	if kind != GitHostGitHub {
		token, login, err := accountSignIn(ctx, person, kind, base)
		if err != nil || token == "" {
			return &upstreamSigner{}, err
		}
		return &upstreamSigner{token: token, userID: person.ID, login: login}, nil
	}
	row, _, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	return upstreamSignIn(ctx, row, person)
}

// signedInHost is the host with the sign-in a publish uses for person, or errPublishNoSignIn.
func signedInHost(ctx context.Context, repo *repo_model.Repository, person *user_model.User, kind, base string) (publishHost, *upstreamSigner, error) {
	signer, err := publishSigner(ctx, repo, person, kind, base)
	if err != nil {
		return nil, nil, err
	}
	if !signer.signedIn() {
		return nil, nil, errPublishNoSignIn
	}
	token, err := signer.Token(ctx)
	if err != nil {
		return nil, nil, err
	}
	h, err := newPublishHost(kind, base, token, person)
	return h, signer, err
}

// publishPublisher is the person who published the repository, while they still may (rule 2): an active account that
// can sign in and is still an admin of the repository, also after a transfer.
func publishPublisher(ctx context.Context, repo *repo_model.Repository, id int64) (*user_model.User, error) {
	u, err := user_model.GetUserByID(ctx, id)
	if user_model.IsErrUserNotExist(err) {
		return nil, errPublisherGone
	} else if err != nil {
		return nil, err
	}
	if !u.IsActive || u.ProhibitLogin {
		return nil, errPublisherGone
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, u)
	if err != nil {
		return nil, err
	} else if !perm.IsAdmin() {
		return nil, errPublisherGone
	}
	return u, nil
}

// errPublisherGone is a publisher who can no longer sign in to Anorak or isn't an admin of the repository any more.
var errPublisherGone = errors.New("the publisher can no longer publish")

// publishHosts is every host the doer can publish the repository with: GitHub when the repository has its own sign-in
// or the doer has one, gitlab.com, each self-hosted GitLab and Bitbucket when the doer is signed in to them.
func publishHosts(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]api.PublishHost, error) {
	hosts := []api.PublishHost{}
	github, err := publishSigner(ctx, repo, doer, GitHostGitHub, "")
	if err != nil {
		return nil, err
	}
	if github.signedIn() {
		hosts = append(hosts, api.PublishHost{Host: GitHostGitHub, Name: "GitHub", Address: "github.com", Login: github.login})
	}
	rows, err := anorak_model.ListGitHostSignIns(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{GitHostGitLab, GitHostBitbucket} {
		for _, row := range rows { // gitlab.com first: an empty address sorts first
			if row.Host == kind {
				hosts = append(hosts, api.PublishHost{Host: kind, BaseURL: row.BaseURL, Name: hostWord(kind), Address: gitHostAddress(kind, row.BaseURL), Login: row.Login})
			}
		}
	}
	return hosts, nil
}

// PublishOwners is the hosts the doer can publish the repository with, and who it can be published under on one of
// them (the first, unless kind and base name another) with the sign-in the doer would publish with: its login and
// its organizations or groups.
func PublishOwners(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, kind, base string) (*api.PublishOwners, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	hosts, err := publishHosts(ctx, doer, repo)
	if err != nil {
		return nil, err
	}
	out := &api.PublishOwners{Hosts: hosts, Owners: []string{}}
	if kind == "" && len(hosts) > 0 {
		kind, base = hosts[0].Host, hosts[0].BaseURL
	}
	if kind == "" {
		return out, nil
	}
	if base, err = signInBaseURL(kind, base); err != nil {
		return nil, err
	}
	out.Host, out.BaseURL = kind, base
	signer, err := publishSigner(ctx, repo, doer, kind, base)
	if err != nil || !signer.signedIn() {
		return out, err
	}
	out.SignIn, out.Login = "account", signer.login
	if signer.repo {
		out.SignIn = "repository"
		if signer.row.Kind == upstreamApp {
			return out, nil // an app has no login to list organizations for: the owner is typed
		}
	}
	token, err := signer.Token(ctx)
	if err != nil {
		return nil, err
	}
	h, err := newPublishHost(kind, base, token, doer)
	if err != nil {
		return nil, err
	}
	if err := h.allowed(); err != nil {
		return nil, err
	}
	if out.Owners, err = h.owners(ctx, signer.login); err != nil {
		return nil, err
	}
	return out, nil
}

// CheckPublishTarget is whether the repository can be published to owner/name on the host with the doer's sign-in.
func CheckPublishTarget(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, kind, base, owner, name string) (*api.PublishTarget, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	kind = cmp.Or(kind, GitHostGitHub)
	base, err := signInBaseURL(kind, base)
	if err != nil {
		return nil, err
	}
	h, _, err := signedInHost(ctx, repo, doer, kind, base)
	if err != nil {
		return nil, err
	}
	target, _, err := checkPublishTarget(ctx, doer, repo, h, owner, name)
	if err != nil || !target.OK || target.Status != "new" {
		return target, err
	}
	if bb, ok := h.(*bitbucketHost); ok { // a new Bitbucket repository goes in one of the workspace's projects
		var read bool
		if target.Projects, read, err = bb.projects(ctx, owner); err != nil {
			return nil, err
		}
		target.ProjectsUnread = !read
	}
	return target, nil
}

// checkPublishTarget checks a place on the host for the repository (rule 5): a new repository, or an existing one that
// is empty or whose default branch this repository's contains; and never two writers. It gives the host's repository
// when it exists.
func checkPublishTarget(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, h publishHost, owner, name string) (*api.PublishTarget, *hostRepo, error) {
	refuse := func(code, format string, args ...any) (*api.PublishTarget, *hostRepo, error) {
		return &api.PublishTarget{Status: "refused", Reason: code, Message: fmt.Sprintf(format, args...)}, nil, nil
	}
	if !h.validPath(owner, name) {
		switch h.kind() {
		case GitHostGitLab:
			return refuse("invalid", "a group or name on GitLab is letters, digits, '.', '-' and '_', groups and subgroups apart with '/'")
		case GitHostBitbucket:
			return refuse("invalid", "a workspace on Bitbucket is letters, digits, '-' and '_', and a name letters, digits, '.', '-' and '_'")
		}
		return refuse("invalid", "an owner or name on GitHub is letters, digits, '.', '-' and '_'")
	}
	if err := h.allowed(); err != nil {
		return refuse(publishNotAllowed, "this server doesn't allow reaching %s", h.label())
	}
	status := "new"
	gr, err := h.repoByPath(ctx, owner, name)
	switch {
	case errors.Is(err, errHostRepoNotFound):
		gr = nil // new, or private and out of the sign-in's sight: making it says which
	case err != nil:
		return nil, nil, err
	case h.sameHost(gr) != nil:
		ae, _ := errors.AsType[*AgentError](h.sameHost(gr))
		return refuse(ae.Code, "%s", ae.Msg)
	case gr.Archived:
		return refuse("archived", "%s/%s is archived on %s", owner, name, h.name())
	case !gr.CanPush:
		return refuse("no_push", "the sign-in can't push to %s/%s", owner, name)
	default:
		theirs, err := lsRemotePublish(ctx, repo, h, gr.Owner, gr.Name, "refs/heads/"+gr.DefaultBranch)
		if err != nil {
			return nil, nil, err
		}
		status = "existing_empty"
		if head := theirs["refs/heads/"+gr.DefaultBranch].object; gr.DefaultBranch != "" && head != "" {
			contained, err := localCommitContains(ctx, repo, "refs/heads/"+repo.DefaultBranch, head)
			if err != nil {
				return nil, nil, err
			}
			if !contained {
				return refuse("not_empty", "%s/%s already has commits this repository doesn't: pick an empty repository or a new name", owner, name)
			}
			status = "existing_contained"
		}
	}
	rows, err := anorak_model.ListPublishesOn(ctx, h.kind(), h.baseURL())
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		if r.RepoID == repo.ID || !(gr != nil && publishedThere(r, gr) || strings.EqualFold(r.Owner+"/"+r.Name, owner+"/"+name)) {
			continue
		}
		if other, err := repo_model.GetRepositoryByID(ctx, r.RepoID); err == nil {
			if perm, err := access_model.GetDoerRepoPermission(ctx, other, doer); err == nil && perm.HasAnyUnitAccess() {
				return refuse("two_writers", "%s already publishes to %s/%s", other.FullName(), owner, name)
			}
		}
		return refuse("two_writers", "another Anorak repository already publishes to %s/%s", owner, name)
	}
	var mirrors []*repo_model.PushMirror // any repository's: each force-pushes
	if err := db.GetEngine(ctx).Where("LOWER(remote_address) LIKE ?", "%"+strings.ToLower(hostDomain(h))+"%").Find(&mirrors); err != nil {
		return nil, nil, err
	}
	for _, m := range mirrors {
		mOwner, mName, ok := hostMirrorPath(h, m.RemoteAddress)
		if !ok {
			continue
		}
		same := strings.EqualFold(mOwner+"/"+mName, owner+"/"+name)
		if !same && gr != nil {
			mr, err := h.repoByPath(ctx, mOwner, mName)
			if errors.Is(err, errHostRepoNotFound) {
				continue // a place this sign-in can't see isn't the one it sees
			} else if err != nil {
				return refuse("push_mirror", "Anorak couldn't check with %s where the push mirror to %s/%s points: try again", h.name(), mOwner, mName)
			}
			same = sameHostRepo(mr, gr)
		}
		switch {
		case !same:
		case m.RepoID == repo.ID:
			return refuse("push_mirror", "this repository's push mirror to %s pushes there and overwrites what it finds: remove it under Settings → Repository first", util.SanitizeCredentialURLs(m.RemoteAddress))
		default:
			return refuse("push_mirror", "another Anorak repository's push mirror pushes to %s/%s and overwrites what it finds: its admin removes it first", owner, name)
		}
	}
	return &api.PublishTarget{Status: status, OK: true, PushUnknown: gr != nil && gr.PushUnknown}, gr, nil
}

// Publish makes the repository on the host when it is new, keeps where it is published, and queues the first push,
// which runs in the background (rules 5, 6). Publish again, after a pause only a new sign-in or place ends, replaces it.
func Publish(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.PublishOption) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	if err := checkPublishable(ctx, repo); err != nil {
		return nil, err
	}
	kind := cmp.Or(opt.Host, GitHostGitHub)
	if err := availableHost(kind); err != nil {
		return nil, err
	}
	base, err := signInBaseURL(kind, opt.BaseURL)
	if err != nil {
		return nil, err
	}
	sync := opt.Sync
	if sync == "" {
		sync = PublishSyncDefault
	} else if !slices.Contains([]string{PublishSyncDefault, PublishSyncAll, PublishSyncManual}, sync) {
		return nil, errPublishSync
	}
	if opt.Project != "" && kind != GitHostBitbucket {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "only Bitbucket puts a repository in a project")
	} else if opt.Project != "" && !bitbucketProjectRe.MatchString(opt.Project) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a Bitbucket project's key is letters, digits and '_'")
	}
	before, err := checkBeforePush(ctx, doer, repo, opt.BeforePush)
	if err != nil {
		return nil, err
	}
	err = globallock.LockAndDo(ctx, publishTargetsLock, func(ctx context.Context) error {
		row, has, err := anorak_model.GetPublish(ctx, repo.ID)
		if err != nil {
			return err
		}
		if has && row.State == publishStopping {
			return errPublishStopping
		}
		if has && (row.State != publishPaused || !slices.Contains(publishAgainReasons, row.Reason)) {
			return agentErr(http.StatusConflict, "already_published", "the repository is already published to %s/%s: Stop publishing first", row.Owner, row.Name)
		}
		h, signer, err := signedInHost(ctx, repo, doer, kind, base)
		if err != nil {
			return err
		}
		target, gr, err := checkPublishTarget(ctx, doer, repo, h, opt.Owner, opt.Name)
		if err != nil {
			return err
		}
		if !target.OK {
			return agentErr(http.StatusConflict, target.Reason, "%s", target.Message)
		}
		if gr != nil && opt.Project != "" {
			return agentErr(http.StatusConflict, "existing", "%s/%s already exists on %s and stays in its own project: publish without a project", opt.Owner, opt.Name, h.name())
		}
		if gr == nil {
			if gr, err = h.create(ctx, signer.login, opt.Owner, opt.Name, opt.Private, repo.Description, opt.Project); err != nil {
				return err
			}
			if err := h.sameHost(gr); err != nil {
				return err
			}
		}
		next := before
		next.RepoID, next.Host, next.BaseURL, next.HostRepoID, next.HostRepoKey, next.Owner, next.Name, next.Private = repo.ID, kind, base, gr.ID, gr.Key, gr.Owner, gr.Name, gr.Private
		next.Sync, next.PublisherID, next.State, next.PushWanted = sync, doer.ID, publishQueued, true
		if next.BeforeKind != BeforeNothing {
			next.BeforeRunAs = doer.ID
		}
		if !has {
			next.BeforeSeq = 1
			return db.Insert(ctx, next)
		}
		next.BeforeSeq = row.BeforeSeq + 1
		cols := append([]string{
			"host", "base_url", "host_repo_id", "host_repo_key", "owner", "name", "private", "sync", "publisher_id", "state", "reason", "detail", "push_wanted",
			"attempts", "next_try_unix", "claimed_unix", "last_push_unix", "skip_check_pending", "approved_only",
		}, beforeCols...)
		if _, err := db.GetEngine(ctx).ID(row.ID).Cols(cols...).Update(next); err != nil {
			return err
		}
		return dropAttempts(ctx, repo.ID, false, next.BeforeSeq)
	})
	if err != nil {
		return nil, err
	}
	enqueuePublish(repo.ID)
	return GetPublishState(ctx, doer, repo)
}

// ChangePublish changes how the published repository keeps up to date, and what runs before each push when before is
// given and differs; who pushes stays as it is (rule 2).
func ChangePublish(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, sync string, before *api.PublishBeforePushOption) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{PublishSyncDefault, PublishSyncAll, PublishSyncManual}, sync) {
		return nil, errPublishSync
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errNotPublished
	} else if row.State == publishStopping {
		return nil, errPublishStopping
	}
	var choice *anorak_model.Publish
	if before != nil && !beforeOptionSame(row, before) { // the same choice isn't checked again: anyone may change the sync
		if choice, err = checkBeforePush(ctx, doer, repo, before); err != nil {
			return nil, err
		}
	}
	row.Sync, row.PushWanted = sync, sync != PublishSyncManual
	cols := []string{"sync"}
	if row.PushWanted {
		cols = append(cols, "push_wanted")
	}
	if _, err := db.GetEngine(ctx).ID(row.ID).Cols(cols...).Update(row); err != nil {
		return nil, err
	}
	if choice != nil {
		if err := saveBeforePush(ctx, doer, row, choice, false); err != nil {
			return nil, err
		}
	}
	enqueuePublish(repo.ID)
	return GetPublishState(ctx, doer, repo)
}

// PushNow pushes the published repository now, ending a pause that a push can end; skipCheck lets this one push go
// without the public check when the check couldn't run (rule 9).
func PushNow(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, skipCheck bool) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errNotPublished
	}
	if row.State == publishStopping {
		return nil, errPublishStopping
	}
	paused := row.State == publishPaused
	if paused && row.Reason == publishHostGone {
		return nil, agentErr(http.StatusConflict, publishHostGone, "the host can't find the repository: Publish again, or Stop publishing")
	}
	if skipCheck && (!paused || row.Reason != publishCheckFailed) {
		return nil, agentErr(http.StatusConflict, "check_ran", "pushing without the public check is only for when the check couldn't run")
	}
	next := &anorak_model.Publish{State: publishQueued, PushWanted: true}
	cols := []string{"state", "reason", "detail", "push_wanted", "attempts", "next_try_unix", "approved_only"}
	if skipCheck {
		next.SkipCheckPending, next.SkipCheckBy, next.SkipCheckUnix = true, doer.ID, timeutil.TimeStampNow()
		cols = append(cols, "skip_check_pending", "skip_check_by", "skip_check_unix")
	}
	n, err := db.GetEngine(ctx).ID(row.ID).Where("state NOT IN (?, ?)", publishPushing, publishStopping).Cols(cols...).Update(next)
	if err != nil {
		return nil, err
	}
	if n == 0 { // a push is running: one more after it
		if _, err := db.GetEngine(ctx).ID(row.ID).Cols("push_wanted", "approved_only").Update(&anorak_model.Publish{PushWanted: true}); err != nil {
			return nil, err
		}
	}
	enqueuePublish(repo.ID)
	return GetPublishState(ctx, doer, repo)
}

// TakeOverPublish lets another admin take pushing over with their own sign-in after it paused because the sign-in
// that pushed stopped working or its owner can't publish any more (rule 2): the repository's own sign-in still wins,
// else the doer's account sign-in, checked with the host now; the doer becomes the publisher.
func TakeOverPublish(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	err := globallock.LockAndDo(ctx, publishTargetsLock, func(ctx context.Context) error {
		row, has, err := anorak_model.GetPublish(ctx, repo.ID)
		if err != nil {
			return err
		} else if !has {
			return errNotPublished
		} else if row.State == publishStopping {
			return errPublishStopping
		} else if row.State != publishPaused || !slices.Contains(takeOverReasons, row.Reason) {
			return agentErr(http.StatusConflict, "not_needed", "the sign-in that pushes works: nothing to take over")
		}
		h, signer, err := signedInHost(ctx, repo, doer, row.Host, row.BaseURL)
		if err != nil {
			return err
		}
		if err := h.allowed(); err != nil {
			return err
		}
		gr, err := h.repoByKey(ctx, publishRepoKey(row))
		ae, isAgentErr := errors.AsType[*AgentError](err)
		switch {
		case errors.Is(err, errHostRepoNotFound):
			return agentErr(http.StatusConflict, "no_access", "%s can't see %s/%s on %s", util.Iif(signer.repo, "the repository's own sign-in", "your sign-in"), row.Owner, row.Name, h.name())
		case isAgentErr && ae.Code == "token_refused" && signer.repo:
			return agentErr(http.StatusConflict, "token_refused", "GitHub refuses the repository's own sign-in, which pushes before anyone's: fix it under Settings → Agents → Host → Upstream")
		case err != nil:
			return err
		case !gr.CanPush:
			return agentErr(http.StatusConflict, "no_push", "%s can't push to %s/%s", util.Iif(signer.repo, "the repository's own sign-in", "your sign-in"), gr.Owner, gr.Name)
		}
		if err := h.sameHost(gr); err != nil {
			return err
		}
		// the pause it was pressed for, nothing that came after
		still := builder.Eq{"state": publishPaused, "reason": row.Reason, "host_repo_id": row.HostRepoID, "host_repo_key": row.HostRepoKey, "publisher_id": row.PublisherID}
		cols := []string{"publisher_id", "sign_in_user_id", "sign_in_login", "owner", "name", "private", "state", "reason", "detail", "push_wanted", "attempts", "next_try_unix"}
		n, err := db.GetEngine(ctx).ID(row.ID).Where(still).Cols(cols...).Update(&anorak_model.Publish{
			PublisherID: doer.ID, SignInUserID: signer.userID, SignInLogin: signer.login, Owner: gr.Owner, Name: gr.Name, Private: gr.Private,
			State: publishQueued, PushWanted: true,
		})
		if err != nil {
			return err
		} else if n == 0 {
			return agentErr(http.StatusConflict, "busy", "publishing changed meanwhile: look again")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	enqueuePublish(repo.ID)
	return GetPublishState(ctx, doer, repo)
}

// MarkNotSecret marks one of the public check's findings as not a secret: for that rule, file, line and commit only.
func MarkNotSecret(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, f secretscan.Finding) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errNotPublished
	} else if row.State == publishStopping {
		return nil, errPublishStopping
	}
	if !slices.ContainsFunc(readPublishDetail(row).Findings, func(found secretscan.Finding) bool { return found.Key() == f.Key() }) {
		return nil, agentErr(http.StatusNotFound, "not_found", "the public check has no such finding now")
	}
	exists, err := db.GetEngine(ctx).Exist(&anorak_model.PublishException{RepoID: repo.ID, Rule: f.Rule, Path: f.Path, Line: f.Line, CommitSHA: f.Commit})
	if err != nil {
		return nil, err
	}
	if !exists {
		if err := db.Insert(ctx, &anorak_model.PublishException{RepoID: repo.ID, Rule: f.Rule, Path: f.Path, Line: f.Line, CommitSHA: f.Commit, UserID: doer.ID}); err != nil {
			return nil, err
		}
	}
	return GetPublishState(ctx, doer, repo)
}

// StopPublishing forgets where the repository is published and what waited to be pushed; the repository on the host
// stays as it is (rule 10). A push running then stops first: until it has ended the row stays, as stopping, and keeps
// the place on the host from another writer (rule 5).
func StopPublishing(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return err
	}
	return globallock.LockAndDo(ctx, publishTargetsLock, func(ctx context.Context) error {
		row, has, err := anorak_model.GetPublish(ctx, repo.ID)
		if err != nil {
			return err
		} else if !has || row.State == publishStopping {
			return util.Iif[error](has, errPublishStopping, errNotPublished)
		}
		if err := dropAttempts(ctx, repo.ID, false, 0); err != nil { // their runs stop with it
			return err
		}
		for range 3 { // each try settles it unless a push starts or ends in between
			if deleted, err := anorak_model.DeletePublishRow(ctx, row, builder.Neq{"state": publishPushing}); err != nil || deleted {
				return err
			}
			n, err := db.GetEngine(ctx).ID(row.ID).Where("state = ?", publishPushing).Cols("state").Update(&anorak_model.Publish{State: publishStopping})
			if err != nil {
				return err
			} else if n == 1 {
				cancelRunningPublish(row.ID)
				return nil
			}
		}
		return agentErr(http.StatusConflict, "busy", "a push started and ended while stopping: try again")
	})
}

// GetPublishState is where the repository is published and how its pushes are going, as doer may see it.
func GetPublishState(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*api.PublishState, error) {
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil || !has {
		return &api.PublishState{}, err
	}
	d := readPublishDetail(row)
	h, err := newPublishHost(row.Host, row.BaseURL, "", doer)
	if err != nil {
		return nil, err
	}
	s := &api.PublishState{
		Published: true, Host: row.Host, BaseURL: row.BaseURL, HostName: h.name(), Address: h.label(), Owner: row.Owner, Name: row.Name, URL: h.webURL(row.Owner, row.Name),
		Private: row.Private, Sync: row.Sync, State: row.State, Reason: row.Reason, Message: d.Message, Branches: d.Branches,
		TagsNotMoved: d.Tags, NotSent: d.NotSent, MoreFindings: d.More, SkippedChanges: d.Skipped, PushesAs: row.SignInLogin,
		SkipCheckPending:    row.SkipCheckPending,
		PublishAgainAllowed: row.State == publishPaused && slices.Contains(publishAgainReasons, row.Reason),
		TakeOverAllowed:     row.State == publishPaused && slices.Contains(takeOverReasons, row.Reason),
	}
	for i := range s.Branches {
		b := &s.Branches[i]
		if b.Theirs != "" && !b.FetchFailed {
			b.CompareURL = h.compareURL(row.Owner, row.Name, d.Bases[b.Name], b.Theirs)
		}
	}
	for _, f := range d.Findings {
		s.Findings = append(s.Findings, api.PublishFinding{Rule: f.Rule, RuleName: secretscan.RuleName(f.Rule), Path: f.Path, Line: f.Line, Commit: f.Commit})
	}
	if row.LastPushUnix > 0 {
		t := row.LastPushUnix.AsTime()
		s.LastPush = &t
	}
	if row.State == publishRetrying && row.NextTryUnix > 0 {
		t := row.NextTryUnix.AsTime()
		s.NextTry = &t
	}
	name := func(id int64) (string, error) {
		_, u, err := user_model.GetPossibleUserByID(ctx, id) // the ghost once the account is gone
		if err != nil {
			return "", err
		}
		return u.Name, nil
	}
	if s.Publisher, err = name(row.PublisherID); err != nil {
		return nil, err
	}
	if row.SignInLogin != "" {
		s.PushesWith = "repository"
		if row.SignInUserID != 0 {
			s.PushesWith = "account"
			if s.PushesFor, err = name(row.SignInUserID); err != nil {
				return nil, err
			}
		}
	}
	if row.SkipCheckBy != 0 {
		if s.SkippedCheckBy, err = name(row.SkipCheckBy); err != nil {
			return nil, err
		}
		t := row.SkipCheckUnix.AsTime()
		s.SkippedCheckAt = &t
	}
	if err := beforePushState(ctx, doer, repo, row, s); err != nil {
		return nil, err
	}
	return s, nil
}

// AddPushMirrorChecked adds a push mirror with add, unless its address is a repository on a host Anorak publishes to
// (rule 5: the old push mirror force-pushes). The host is asked for the repository's id, so a rename doesn't slip past;
// when it can't say, the mirror is refused.
func AddPushMirrorChecked(ctx context.Context, doer *user_model.User, address string, add func(ctx context.Context) error) error {
	return globallock.LockAndDo(ctx, publishTargetsLock, func(ctx context.Context) error {
		places, err := anorak_model.ListPublishHosts(ctx)
		if err != nil {
			return err
		}
		for _, place := range places {
			if err := mirrorNotPublished(ctx, doer, address, place[0], place[1]); err != nil {
				return err
			}
		}
		return add(ctx)
	})
}

// mirrorNotPublished refuses a push mirror to a repository Anorak publishes to on one host.
func mirrorNotPublished(ctx context.Context, doer *user_model.User, address, kind, base string) error {
	h, err := newPublishHost(kind, base, "", doer)
	if err != nil {
		return err
	}
	owner, name, ok := hostMirrorPath(h, address)
	if !ok {
		return nil
	}
	rows, err := anorak_model.ListPublishesOn(ctx, kind, base)
	if err != nil || len(rows) == 0 {
		return err
	}
	refused := agentErr(http.StatusConflict, "published_there", "Anorak publishes a repository to %s/%s, and a push mirror would overwrite it: stop publishing it first", owner, name)
	for _, r := range rows {
		if strings.EqualFold(r.Owner+"/"+r.Name, owner+"/"+name) {
			return refused
		}
	}
	token, _, err := accountSignIn(ctx, doer, kind, base)
	if err != nil {
		return err
	}
	if h, err = newPublishHost(kind, base, token, doer); err != nil {
		return err
	}
	hr, err := h.repoByPath(ctx, owner, name)
	if err != nil {
		return agentErr(http.StatusConflict, "published_unknown", "Anorak couldn't check with %s that %s/%s isn't a %s it publishes to: try again, or sign in to %s in Settings → AI → Git hosts", h.label(), owner, name, h.repoWord(), h.label())
	}
	for _, r := range rows {
		if publishedThere(r, hr) {
			return refused
		}
	}
	return nil
}
