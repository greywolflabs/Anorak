// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/ownstore"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/runners"
	issue_service "gitea.dev/services/issue"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"
)

// FleetPromoteCheck is what the Promote dialog shows, for a draft or a Restore: nothing is written
type FleetPromoteCheck struct {
	Head     string             `json:"head"` // the draft's head, or the restored version's commit
	Base     string             `json:"base"` // production's head, which the promote must still find
	Note     string             `json:"note"` // the suggested note
	Files    []FleetPromoteFile `json:"files"`
	Confirms []FleetConfirm     `json:"confirms"` // what Promote needs confirmed to apply here
	Notes    []string           `json:"notes"`
	Version  int                `json:"version"` // the version production becomes
	RunsHere bool               `json:"runs_here"`
	NotHere  string             `json:"not_here,omitempty"` // why nothing starts on this machine
	Review   *PromoteReview     `json:"review,omitempty"`   // who to ask, when production asks for approvals first
}

// FleetPromoteFile is one file a promote changes, with its text before and after when it is text the editor shows
type FleetPromoteFile struct {
	Path   string `json:"path"`
	From   string `json:"from,omitempty"` // a rename's old path
	Op     string `json:"op"`
	Old    string `json:"old"`
	New    string `json:"new"`
	Binary bool   `json:"binary,omitempty"` // not text, or over 64 KiB: Old and New are left out
}

// FleetConfirm is one confirmation a promote needs: limits or capacity, with what it confirms
type FleetConfirm struct {
	Need string `json:"need"`
	Text string `json:"text"`
}

// FleetPromoted is a promote's or Restore's answer: merged and applied, merged with the apply waiting, or its pull
// request waiting for approvals
type FleetPromoted struct {
	Promoted
	Commit   string           `json:"commit,omitempty"`  // the version's commit, once merged
	Version  int              `json:"version,omitempty"` // its number, once merged
	Apply    *FleetApplyState `json:"apply,omitempty"`   // how its apply stands, once merged
	RunsHere bool             `json:"runs_here"`
	NotHere  string           `json:"not_here,omitempty"`
}

// FleetApplyState is how a promote's apply stands: applied, building, waiting (Apply on the Status tab gives what it
// needs), refused or skipped
type FleetApplyState struct {
	State   string   `json:"state"`
	Message string   `json:"message,omitempty"`
	Needs   []string `json:"needs,omitempty"`
}

// fleetPlan is what a commit's fleet would do once production: checked, with what applying it here needs
type fleetPlan struct {
	fleet    *runnerfleet.Fleet
	needs    int
	capacity runners.Capacity
	notHere  error // why nothing starts on this machine
}

// fleetRunsHere is why no runner containers start on this machine, nil when they do
func fleetRunsHere() error {
	if err := runners.Check(); err != nil {
		return err
	}
	return runners.CheckAddress()
}

// planFleetAt checks the fleet at commit as Apply would: problems in its files and what Apply refuses come back as
// errors, before anything merges, and what it needs confirmed as needs
func planFleetAt(ctx context.Context, repo *repo_model.Repository, sha string) (*fleetPlan, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		return nil, err
	}
	fleet, _, err := readFleetCommit(ctx, gitRepo, commit)
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		return nil, &ProposalInvalid{Findings: fleetFindings(problems)}
	} else if err != nil {
		return nil, err
	}
	spec, _, missing, err := FleetSpec(ctx, fleet, nil)
	if err != nil {
		return nil, err
	}
	if gates := append(FleetGates(fleet), missing...); len(gates) > 0 {
		return nil, FleetRefused{Problems: gates}
	}
	p := &fleetPlan{fleet: fleet, notHere: fleetRunsHere()}
	if p.notHere == nil {
		if p.capacity, err = runners.FleetCapacity(ctx, spec, nil); err != nil {
			return nil, err
		}
		p.needs = p.capacity.Needs()
	}
	return p, nil
}

// confirms words what the plan needs confirmed, as the Save dialog does
func (p *fleetPlan) confirms() []FleetConfirm {
	out := []FleetConfirm{}
	if p.needs&anorak_model.FleetNeedsLimits != 0 {
		out = append(out, FleetConfirm{Need: "limits", Text: "this machine doesn't enforce runner limits"})
	}
	if p.needs&anorak_model.FleetNeedsCapacity != 0 {
		c := p.capacity
		out = append(out, FleetConfirm{Need: "capacity", Text: fmt.Sprintf("at its peak the fleet would take %s CPUs and %s, and this machine has %s CPUs and %s",
			fmtCPUs(c.PeakCPUs), fmtGiB(c.PeakMemory), fmtCPUs(c.CPUs), fmtGiB(c.Memory))})
	}
	return out
}

// check refuses a promote missing a confirmation this machine needs
func (p *fleetPlan) check(confirmed int) error {
	if left := p.needs &^ confirmed; left != 0 {
		return ErrFleetNeedsConfirm{Needs: left, Capacity: p.capacity}
	}
	return nil
}

// fleetPromoteFiles reads the files a promote changes, from base to head, with their text
func fleetPromoteFiles(ctx context.Context, repo *repo_model.Repository, changes []DraftChange, base, head string) ([]FleetPromoteFile, []ProposalFile, map[string][]byte, error) {
	files := make([]FleetPromoteFile, 0, len(changes))
	proposal := make([]ProposalFile, 0, len(changes))
	old := map[string][]byte{}
	read := func(at, p string) ([]byte, bool, error) {
		data, err := readFleetFile(ctx, repo, at, p)
		if err != nil {
			return nil, false, err
		}
		return data, len(data) <= runnerfleet.MaxFileSize && utf8.Valid(data), nil
	}
	for _, c := range changes {
		f := FleetPromoteFile{Path: c.Path, From: c.From, Op: c.Op}
		pf := ProposalFile{Path: c.Path, From: c.From, Op: c.Op}
		text := true
		if c.Op != "create" {
			from := c.Path
			if c.From != "" {
				from = c.From
			}
			data, ok, err := read(base, from)
			if err != nil {
				return nil, nil, nil, err
			}
			f.Old, old[c.Path], text = string(data), data, ok
		}
		if c.Op != "delete" {
			data, ok, err := read(head, c.Path)
			if err != nil {
				return nil, nil, nil, err
			}
			f.New, pf.Content, text = string(data), data, text && ok
		}
		if !text {
			f.Old, f.New, f.Binary = "", "", true
		}
		files, proposal = append(files, f), append(proposal, pf)
	}
	return files, proposal, old, nil
}

// fleetSecretNotes says which secrets the changed restricted templates hand to which repositories' jobs
func fleetSecretNotes(fleet *runnerfleet.Fleet, changes []DraftChange) []string {
	changed := map[string]bool{}
	for _, c := range changes {
		if name, ok := fleetFilePath(c.Path); ok && name != "" && c.Op != "delete" {
			changed[name] = true
		}
	}
	notes := []string{}
	for _, t := range fleet.Templates {
		if changed[t.Name] && t.Restricted() && len(t.Secrets) > 0 {
			notes = append(notes, fmt.Sprintf("%s is restricted and hands %s to %s jobs", t.Name, andList(t.Secrets), andList(t.Repos)))
		}
	}
	return notes
}

// fleetCheckOf fills the dialog's answer from a plan
func fleetCheckOf(ctx context.Context, repo *repo_model.Repository, plan *fleetPlan, changes []DraftChange, base, head string) (*FleetPromoteCheck, []ProposalFile, map[string][]byte, error) {
	files, proposal, old, err := fleetPromoteFiles(ctx, repo, changes, base, head)
	if err != nil {
		return nil, nil, nil, err
	}
	commits, err := readVersions(ctx, repo)
	if err != nil {
		return nil, nil, nil, err
	}
	c := &FleetPromoteCheck{
		Head: head, Base: base, Files: files, Confirms: plan.confirms(), Notes: fleetSecretNotes(plan.fleet, changes),
		Version: len(commits) + 1, RunsHere: plan.notHere == nil,
	}
	if plan.notHere != nil {
		c.NotHere = notHereText(plan.notHere)
	}
	return c, proposal, old, nil
}

// notHereText says why nothing starts on this machine, and that production still takes the change
func notHereText(err error) string {
	return "no runner containers start on this machine (" + err.Error() + "): production is saved and applies once the fleet runs on a machine with them"
}

// fleetPromoteDraft is the draft a promote is about, checked against what the dialog showed when head and base are given
func fleetPromoteDraft(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, branch string) (DraftRef, *Draft, error) {
	if !doer.IsAdmin {
		return DraftRef{}, nil, util.ErrPermissionDenied
	}
	ref, err := fleetDraftRef(ctx, repo, doer, branch, true)
	if err != nil {
		return ref, nil, err
	}
	d, err := readDraft(ctx, repo, ref.Branch, fleetFile, false)
	if err != nil {
		return ref, nil, err
	}
	switch {
	case !d.Exists():
		return ref, nil, util.ErrNotExist
	case d.ProductionMoved():
		return ref, nil, &DraftBehind{}
	case len(d.Changes) == 0:
		return ref, nil, &ProposalFieldError{Field: "content", Message: "the draft has nothing that isn't in production"}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return ref, nil, err
	}
	defer closer.Close()
	outside, err := draftChanges(ctx, gitRepo, d.Base, d.Head, func(p string) bool { return !fleetFile(p) })
	if err != nil {
		return ref, nil, err
	} else if len(outside) > 0 {
		paths := make([]string, 0, len(outside))
		for _, c := range outside {
			paths = append(paths, c.Path)
		}
		return ref, nil, &ProposalRefused{Message: "the draft also changes files outside runners/, which Promote doesn't take: " + strings.Join(paths, ", ")}
	}
	return ref, d, nil
}

// CheckFleetPromote answers what the Promote dialog shows for a draft of the fleet: the doer's own for "", or an agent
// task's
func CheckFleetPromote(ctx context.Context, doer *user_model.User, branch string) (*FleetPromoteCheck, error) {
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil {
		return nil, util.ErrNotExist
	}
	ref, d, err := fleetPromoteDraft(ctx, repo, doer, branch)
	if err != nil {
		return nil, err
	}
	plan, err := planFleetAt(ctx, repo, d.Head)
	if err != nil {
		return nil, err
	}
	c, proposal, old, err := fleetCheckOf(ctx, repo, plan, d.Changes, d.Base, d.Head)
	if err != nil {
		return nil, err
	}
	c.Note, _ = fleetSuggestion(proposal, old)
	if c.Review, err = promoteReviewOf(ctx, doer, repo, ref.Branch, false); err != nil {
		return nil, err
	}
	return c, nil
}

// FleetPromoteInput is a draft of the fleet going to production, with what its dialog showed and confirmed
type FleetPromoteInput struct {
	Doer      *user_model.User
	Branch    string // the draft: the doer's own for "", or an agent task's
	Head      string // the draft's head the dialog showed
	Base      string // production's head the dialog showed
	Note      string // the version's note; the suggested one when empty
	Confirmed int
	// Reviewers and Teams are who to ask when production asks for approvals first
	Reviewers []int64
	Teams     []int64
}

// PromoteFleet makes a draft of the fleet production and applies it, in one: only while the draft and production are
// what the dialog showed, and with what applying it here needs confirmed. Its pull request is merged as the doer, so
// History has the note and who; when production asks for approvals first it asks the picked people and merges by
// itself once approved, and that merge follows the ordinary rule. Merged on a machine without runner containers, the
// apply waits.
func PromoteFleet(ctx context.Context, in *FleetPromoteInput) (*FleetPromoted, error) {
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil {
		return nil, util.ErrNotExist
	}
	if !in.Doer.IsAdmin {
		return nil, util.ErrPermissionDenied
	}
	ref, err := fleetDraftRef(ctx, repo, in.Doer, in.Branch, true)
	if err != nil {
		return nil, err
	}
	release, err := draftLock(ctx, repo.ID, ref.Branch)
	if err != nil {
		return nil, err
	}
	defer release()
	_, d, err := fleetPromoteDraft(ctx, repo, in.Doer, in.Branch)
	if err != nil {
		return nil, err
	}
	if d.Head != in.Head {
		return nil, &ProposalStale{Message: ref.staleMessage()}
	}
	if d.Production != in.Base {
		return nil, &DraftBehind{}
	}
	plan, err := planFleetAt(ctx, repo, d.Head)
	if err != nil {
		return nil, err
	}
	if err := plan.check(in.Confirmed); err != nil {
		return nil, err
	}
	_, proposal, old, err := fleetPromoteFiles(ctx, repo, d.Changes, d.Base, d.Head)
	if err != nil {
		return nil, err
	}
	pr, has, err := DraftPull(ctx, repo, ref.Branch)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(in.Note)
	switch {
	case title == "" && has: // a note given before stays
		title = pr.Issue.Title
	case title == "":
		title, _ = fleetSuggestion(proposal, old)
	}
	if title, err = proposalTitleOf(title, false); err != nil {
		return nil, err
	}
	l := &fleetLanding{
		doer: in.Doer, repo: repo, branch: ref.Branch, head: d.Head, base: d.Base, title: title,
		body: fleetProposalBody(proposal, old, ref.Task != nil), confirmed: in.Confirmed, plan: plan,
		reviewers: in.Reviewers, teams: in.Teams, task: ref, pr: util.Iif(has, pr, nil),
	}
	return l.land(ctx)
}

// fleetLanding is a promote's or Restore's pull request going into production
type fleetLanding struct {
	doer               *user_model.User
	repo               *repo_model.Repository
	branch, head, base string
	title, body        string
	confirmed          int
	plan               *fleetPlan
	reviewers, teams   []int64
	task               DraftRef
	pr                 *issues_model.PullRequest // open already, or nil
}

// land opens the pull request unless it is open, asks for approvals when production needs them, else merges it as the
// doer onto base and applies the merge. A merge refused because production moved answers DraftBehind.
func (l *fleetLanding) land(ctx context.Context) (*FleetPromoted, error) {
	if !l.repo.UnitEnabled(ctx, unit.TypePullRequests) {
		return nil, &ProposalRefused{Message: "pull requests are off in the fleet repository"}
	}
	style := promoteStyle(l.repo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig())
	if style == "" {
		return nil, &ProposalRefused{Message: "the fleet repository allows no merge style"}
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, l.repo, l.doer)
	if err != nil {
		return nil, err
	}
	in := &PromoteInput{Doer: l.doer, Perm: perm, Repo: l.repo, Head: l.head, Reviewers: l.reviewers, Teams: l.teams}
	_, missing, err := approvalsMissing(ctx, l.repo, l.pr)
	if err != nil {
		return nil, err
	}
	people, teams, err := pickReviewersIf(ctx, in, missing > 0)
	if err != nil {
		return nil, err
	}
	if l.pr == nil {
		l.pr, err = openPull(ctx, l.doer, l.repo, l.repo, l.branch, l.repo.DefaultBranch, l.base, l.title, l.body)
		if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
			return nil, &ProposalRefused{Message: "the fleet repository doesn't take a pull request from you"}
		} else if err != nil {
			return nil, err
		}
	} else if l.pr.Issue.Title != l.title {
		if err := issue_service.ChangeTitle(ctx, l.pr.Issue, l.doer, l.title); err != nil {
			return nil, err
		}
	}
	if err := noteTaskDraftPull(ctx, l.repo, l.task, l.pr); err != nil {
		return nil, err
	}
	answer := &FleetPromoted{Promoted: Promoted{Number: l.pr.Index, URL: pullLink(l.repo, l.pr.Index)}, RunsHere: l.plan.notHere == nil}
	if l.plan.notHere != nil {
		answer.NotHere = notHereText(l.plan.notHere)
	}
	message := l.title + "\n\n" + l.body
	if missing > 0 {
		if err := requestReviews(ctx, in, l.pr, people, teams); err != nil {
			return nil, err
		}
		answer.Waiting = true
		return answer, scheduleDraftMerge(ctx, in, l.pr, style, message)
	}
	promotesMerging.Store(l.pr.ID, true)
	defer promotesMerging.Delete(l.pr.ID)
	// a merging row of this still open pull request is a promote a restart cut short, before recovery reached it
	if _, err := db.GetEngine(ctx).Where("pull_id = ? AND state = ?", l.pr.ID, anorak_model.FleetApplyMerging).Delete(new(anorak_model.FleetApply)); err != nil {
		return nil, err
	}
	row := &anorak_model.FleetApply{
		RepoID: l.repo.ID, DoerID: l.doer.ID, How: anorak_model.FleetHowPromote, State: anorak_model.FleetApplyMerging,
		PullID: l.pr.ID, BaseSHA: l.base, Confirmed: l.confirmed,
	}
	if err := db.Insert(ctx, row); err != nil {
		return nil, err
	}
	if err := mergeDraftPull(ctx, in, l.pr, style, message, l.base); err != nil {
		if _, err := db.GetEngine(ctx).Where("id = ? AND state = ?", row.ID, anorak_model.FleetApplyMerging).Delete(new(anorak_model.FleetApply)); err != nil {
			log.Error("%s fleet: dropping the merging row of #%d: %v", logPrefix, l.pr.Index, err)
		}
		if moved, merr := l.productionMoved(ctx); merr != nil {
			return nil, merr
		} else if moved {
			return nil, &DraftBehind{}
		}
		if blocked, ok := errors.AsType[*PromoteBlocked](err); ok && blocked.protection {
			if err := scheduleDraftMerge(ctx, in, l.pr, style, message); err != nil {
				return nil, err
			}
			answer.Waiting, answer.Why = true, blocked.Message
			return answer, nil
		}
		return nil, err
	}
	if err := l.applyMerged(ctx, row, answer); err != nil {
		return nil, err
	}
	if gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, l.repo); err == nil {
		if at, err := gitRepo.GetBranchCommitID(ctx, l.branch); err == nil && at == l.head {
			if err := repo_service.DeleteBranch(ctx, l.doer, l.repo, gitRepo, l.branch); err != nil && !git.IsErrBranchNotExist(err) {
				log.Error("%s removing %s after promoting %s#%d: %v", logPrefix, l.branch, l.repo.FullName(), l.pr.Index, err)
			}
		}
		closer.Close()
	}
	return answer, nil
}

// pickReviewersIf resolves who the doer picked to ask, when production asks for approvals
func pickReviewersIf(ctx context.Context, in *PromoteInput, needed bool) ([]*user_model.User, []*organization.Team, error) {
	if !needed {
		return nil, nil, nil
	}
	return pickReviewers(ctx, in)
}

// productionMoved reports whether production is no longer the base the promote merges onto
func (l *fleetLanding) productionMoved(ctx context.Context) (bool, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, l.repo)
	if err != nil {
		return false, err
	}
	defer closer.Close()
	now, err := gitRepo.GetBranchCommitID(ctx, l.repo.DefaultBranch)
	return now != l.base, err
}

// applyMerged applies a promote's merge with the confirmations its row carries, under the fleet lock, once the merge
// is in; the row the merge notifier made pending, or this merge's when it didn't
func (l *fleetLanding) applyMerged(ctx context.Context, row *anorak_model.FleetApply, answer *FleetPromoted) error {
	fresh, err := issues_model.GetPullRequestByID(ctx, l.pr.ID)
	if err != nil {
		return err
	}
	if cur, err := anorak_model.GetFleetApply(ctx, row.ID); err != nil {
		return err
	} else if cur != nil {
		row = cur
	}
	if row.State == anorak_model.FleetApplyMerging {
		if _, err := anorak_model.MergedFleetApply(ctx, row, fresh.MergedCommitID); err != nil {
			return err
		}
	}
	answer.Commit = row.CommitSHA
	if v, err := VersionAt(ctx, l.repo, row.CommitSHA); err == nil {
		answer.Version = v.Number
	} else if !errors.Is(err, util.ErrNotExist) {
		return err
	}
	if row.State == anorak_model.FleetApplyPending {
		if notHere := fleetRunsHere(); notHere != nil {
			waitFleetApply(ctx, row, notHere)
		} else {
			_, err := applyFleet(ctx, l.doer, row, nil)
			settleFleetApply(ctx, row, err)
		}
	}
	answer.Apply = &FleetApplyState{State: anorak_model.FleetApplyApplied, Message: "the runners already follow it"}
	if cur, err := anorak_model.GetFleetApply(ctx, row.ID); err != nil {
		return err
	} else if cur != nil {
		answer.Apply = &FleetApplyState{State: cur.State, Message: cur.Message, Needs: FleetNeedsNames(cur.Needs &^ cur.Confirmed)}
	}
	return nil
}

// waitFleetApply leaves a pending apply waiting, for Apply on the Status tab once the machine can take it
func waitFleetApply(ctx context.Context, row *anorak_model.FleetApply, why error) {
	row.State, row.Message = anorak_model.FleetApplyWaiting, why.Error()
	if err := anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		return anorak_model.SettleFleetApply(ctx, row, "state", "message")
	}); err != nil {
		log.Error("%s fleet: %v", logPrefix, err)
	}
}

// CheckFleetRestore answers what the Promote dialog shows for a Restore of one of the fleet's versions, by its commit
func CheckFleetRestore(ctx context.Context, doer *user_model.User, commit string) (*FleetPromoteCheck, error) {
	repo, v, production, changes, err := fleetRestoreOf(ctx, doer, commit)
	if err != nil {
		return nil, err
	}
	plan, err := planFleetAt(ctx, repo, v.Commit)
	if err != nil {
		return nil, err
	}
	c, _, _, err := fleetCheckOf(ctx, repo, plan, changes, production, v.Commit)
	if err != nil {
		return nil, err
	}
	c.Note = RestoreNote(v.Number)
	if c.Review, err = reviewOf(ctx, doer, repo, nil, false); err != nil {
		return nil, err
	}
	return c, nil
}

// fleetRestoreOf is the version a Restore puts back, production's head and the changes it makes there
func fleetRestoreOf(ctx context.Context, doer *user_model.User, commit string) (*repo_model.Repository, *Version, string, []DraftChange, error) {
	if !doer.IsAdmin {
		return nil, nil, "", nil, util.ErrPermissionDenied
	}
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	} else if repo == nil || repo.IsEmpty {
		return nil, nil, "", nil, util.ErrNotExist
	}
	if err := refuseWaitingRestore(ctx, repo, doer.ID); err != nil {
		return nil, nil, "", nil, err
	}
	v, err := VersionAt(ctx, repo, commit)
	if err != nil {
		return nil, nil, "", nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, nil, "", nil, err
	}
	defer closer.Close()
	production, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	if err != nil {
		return nil, nil, "", nil, err
	}
	changes, err := draftChanges(ctx, gitRepo, production, v.Commit, fleetFile)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if len(changes) == 0 {
		return nil, nil, "", nil, &ProposalRefused{Message: fmt.Sprintf("the fleet is already as it was in version %d", v.Number)}
	}
	return repo, v, production, changes, nil
}

// FleetRestoreInput is a Restore of one of the fleet's versions, with what its dialog showed and confirmed
type FleetRestoreInput struct {
	Doer      *user_model.User
	Commit    string // the version's commit
	Base      string // production's head the dialog showed
	Note      string
	Confirmed int
	Reviewers []int64
	Teams     []int64
}

// RestoreFleet puts runners/ back as it was in one of the fleet's versions, as a promote: one commit by the doer on
// their restore branch from production's head, with runners/ swapped for the version's and the rest left as it is,
// then Promote's tail. Production moving on since the dialog refuses it as stale.
func RestoreFleet(ctx context.Context, in *FleetRestoreInput) (*FleetPromoted, error) {
	if !in.Doer.IsAdmin {
		return nil, util.ErrPermissionDenied
	}
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil {
		return nil, util.ErrNotExist
	}
	release, err := restoreLock(ctx, repo.ID, in.Doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	_, v, production, changes, err := fleetRestoreOf(ctx, in.Doer, in.Commit)
	if err != nil {
		return nil, err
	}
	moved := &ProposalStale{Message: "production changed since this page read it: look at the version again"}
	if production != in.Base {
		return nil, moved
	}
	plan, err := planFleetAt(ctx, repo, v.Commit)
	if err != nil {
		return nil, err
	}
	if err := plan.check(in.Confirmed); err != nil {
		return nil, err
	}
	_, proposal, old, err := fleetPromoteFiles(ctx, repo, changes, production, v.Commit)
	if err != nil {
		return nil, err
	}
	note := strings.TrimSpace(in.Note)
	if note == "" {
		note = RestoreNote(v.Number)
	}
	title, err := proposalTitleOf(note, false)
	if err != nil {
		return nil, err
	}
	branch := ownstore.RestoreBranch(in.Doer.ID)
	head, err := commitFleetRestore(ctx, in.Doer, repo, production, v.Commit, branch, title)
	if err != nil {
		return nil, err
	}
	l := &fleetLanding{
		doer: in.Doer, repo: repo, branch: branch, head: head, base: production, title: title,
		body: fleetProposalBody(proposal, old, false), confirmed: in.Confirmed, plan: plan, reviewers: in.Reviewers, teams: in.Teams,
	}
	out, err := l.land(ctx)
	if _, behind := errors.AsType[*DraftBehind](err); behind && l.pr != nil {
		gitRepo, closer, gerr := git.RepositoryFromContextOrOpen(ctx, repo)
		if gerr != nil {
			return nil, gerr
		}
		defer closer.Close()
		dropStaleRestore(ctx, &RestoreInput{Doer: in.Doer, Repo: repo}, gitRepo, l.pr, head)
		return nil, moved
	}
	return out, err
}

// commitFleetRestore writes one commit by the doer on branch, from production's head: its tree with runners/ as it was
// at version, removed when the version had none
func commitFleetRestore(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, production, version, branch, message string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	if gitRepo.IsBranchExist(ctx, branch) { // left by a restore taken back or closed
		if err := repo_service.DeleteBranch(ctx, doer, repo, gitRepo, branch); err != nil && !git.IsErrBranchNotExist(err) {
			return "", err
		}
	}
	if err := files_service.VerifyBranchProtection(ctx, repo, gitRepo, doer, branch, []string{runnerfleet.Dir}); err != nil {
		return "", pushRefusal(err, branch)
	}
	lsTree := func(rev string, paths ...string) ([]string, error) {
		cmd := gitcmd.NewCommand("ls-tree").AddDynamicArguments(rev)
		if len(paths) > 0 {
			cmd.AddDashesAndList(paths...)
		}
		out, _, err := cmd.WithRepo(repo).RunStdString(ctx)
		if err != nil {
			return nil, err
		}
		var lines []string
		for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
		return lines, nil
	}
	top, err := lsTree(production)
	if err != nil {
		return "", err
	}
	then, err := lsTree(version, runnerfleet.Dir)
	if err != nil {
		return "", err
	}
	var entries []string
	for _, line := range top {
		if _, name, _ := strings.Cut(line, "\t"); name != runnerfleet.Dir {
			entries = append(entries, line)
		}
	}
	entries = append(entries, then...)
	tree, _, err := gitcmd.NewCommand("mktree").WithRepo(repo).WithStdinBytes([]byte(strings.Join(entries, "\n") + "\n")).RunStdString(ctx)
	if err != nil {
		return "", err
	}
	t, err := files_service.NewTemporaryUploadRepository(repo)
	if err != nil {
		return "", err
	}
	defer t.Close()
	if err := t.Clone(ctx, repo.DefaultBranch, true); err != nil {
		return "", err
	}
	commit, err := t.CommitTree(ctx, &files_service.CommitTreeUserOptions{ParentCommitID: production, TreeHash: strings.TrimSpace(tree), CommitMessage: message, DoerUser: doer})
	if err != nil {
		return "", err
	}
	if err := t.Push(ctx, doer, commit, branch, false); err != nil {
		return "", addPushError(err, &ProposalStale{Message: "your restore branch was written meanwhile: try again"})
	}
	return commit, nil
}

// FleetMergeRefusal says why the push of pull request pullID's merge into the fleet repo's default branch is refused:
// a promote merging onto a base production has moved past since its dialog. "" lets it through.
func FleetMergeRefusal(ctx context.Context, repoID, pullID int64, oldCommit string) (string, error) {
	row, err := anorak_model.GetMergingFleetApply(ctx, pullID)
	if err != nil || row == nil || row.RepoID != repoID || oldCommit == row.BaseSHA {
		return "", err
	}
	return "production changed while promoting: update your draft", nil
}
