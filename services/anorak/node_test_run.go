// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/actions/jobparser"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
)

// NodeTestError refuses a node test for a reason the person can see. Forbidden says it's about what they may do, not
// about what they test.
type NodeTestError struct {
	Message   string
	Forbidden bool
}

func (e *NodeTestError) Error() string { return e.Message }

func testErr(format string, args ...any) error {
	return &NodeTestError{Message: fmt.Sprintf(format, args...)}
}

// Why a node can't be tested, as CanTestNode answers it.
const (
	NodeTestOffSignIn      = "sign_in"
	NodeTestOffApproval    = "approval"
	NodeTestOffWorkflow    = "workflow"
	NodeTestOffUnknown     = "unknown"
	NodeTestOffNoRun       = "no_run"
	NodeTestOffNoActions   = "no_actions"
	NodeTestOffNoRight     = "no_right"
	NodeTestOffTriggerGone = "trigger_gone"
	NodeTestOffNoWrite     = "no_write" // a workflow job: testing takes changing the repo's code and running its Actions
)

// NodeTestCheck says why a node can't be tested, Off "" when it can. Name is the called file for workflow, the code
// repo for no_actions and the trigger for no_right.
type NodeTestCheck struct {
	Off  string
	Name string
}

// nodeTestOff is why a node of this kind can't be tested, "" when it can.
func nodeTestOff(n *pipeline.Node) string {
	switch {
	case n.Kind == pipeline.KindWorkflow:
		return NodeTestOffWorkflow
	case n.RunKind() == pipeline.KindApproval:
		return NodeTestOffApproval
	case n.Kind == pipeline.KindUnknown:
		return NodeTestOffUnknown
	}
	return ""
}

// CanTestNode says whether doer may test node, a node of the run's file, with the needs and inputs it had in run.
func CanTestNode(ctx context.Context, doer *user_model.User, node *pipeline.Node, run *anorak_model.Run) (NodeTestCheck, error) {
	if doer == nil {
		return NodeTestCheck{Off: NodeTestOffSignIn}, nil
	}
	if off := nodeTestOff(node); off == NodeTestOffWorkflow {
		return NodeTestCheck{Off: off, Name: node.Uses}, nil
	} else if off != "" {
		return NodeTestCheck{Off: off}, nil
	}
	if run == nil {
		return NodeTestCheck{Off: NodeTestOffNoRun}, nil
	}
	_, _, err := nodeTestAccess(ctx, doer, run.RepoID, run.TriggerID, run.ID)
	var refused *nodeTestRefusal
	switch {
	case errors.Is(err, util.ErrNotExist):
		return NodeTestCheck{Off: NodeTestOffNoRun}, nil
	case errors.As(err, &refused):
		return refused.check, nil
	case err != nil:
		return NodeTestCheck{}, err
	}
	return NodeTestCheck{}, nil
}

// workflowTestAccess checks doer may test a job of repo's own workflow files: util.ErrNotExist without code read; a
// nodeTestRefusal without Actions read, or without both code and Actions write, which is what it takes to push an
// edited workflow and run it anyway.
func workflowTestAccess(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	switch {
	case !perm.CanRead(unit_model.TypeCode):
		return util.ErrNotExist
	case !perm.CanRead(unit_model.TypeActions):
		return &nodeTestRefusal{NodeTestError{Message: "you can't read Actions in " + repo.FullName(), Forbidden: true}, NodeTestCheck{Off: NodeTestOffNoActions, Name: repo.FullName()}}
	case !perm.CanWrite(unit_model.TypeCode) || !perm.CanWrite(unit_model.TypeActions) || repo.IsArchived:
		return &nodeTestRefusal{NodeTestError{Message: "testing a workflow's job takes changing " + repo.FullName() + "'s code and running its Actions", Forbidden: true}, NodeTestCheck{Off: NodeTestOffNoWrite, Name: repo.FullName()}}
	}
	return nil
}

// CanTestWorkflowNode says whether doer may test node, a job of repo's own workflow file, pinned from run.
func CanTestWorkflowNode(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, node *pipeline.Node, run *actions_model.ActionRun) (NodeTestCheck, error) {
	if doer == nil {
		return NodeTestCheck{Off: NodeTestOffSignIn}, nil
	}
	if off := nodeTestOff(node); off == NodeTestOffWorkflow {
		return NodeTestCheck{Off: off, Name: node.Uses}, nil
	} else if off != "" {
		return NodeTestCheck{Off: off}, nil
	}
	if run == nil {
		return NodeTestCheck{Off: NodeTestOffNoRun}, nil
	}
	err := workflowTestAccess(ctx, doer, repo)
	var refused *nodeTestRefusal
	switch {
	case errors.Is(err, util.ErrNotExist):
		return NodeTestCheck{Off: NodeTestOffNoRun}, nil
	case errors.As(err, &refused):
		return refused.check, nil
	}
	return NodeTestCheck{}, err
}

// nodeTestRefusal is a NodeTestError that CanTestNode turns into its check.
type nodeTestRefusal struct {
	NodeTestError
	check NodeTestCheck
}

func (e *nodeTestRefusal) Unwrap() error { return &e.NodeTestError }

// nodeTestAccess loads the code repo and trigger a test runs in and checks doer may test there: util.ErrNotExist
// without code read, as for a run that doesn't exist; a nodeTestRefusal without Actions read or the right to start debug
// runs of the trigger, or once the trigger is gone.
func nodeTestAccess(ctx context.Context, doer *user_model.User, repoID, triggerID, runID int64) (*repo_model.Repository, *anorak_model.Trigger, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, nil, util.ErrNotExist
	} else if err != nil {
		return nil, nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, nil, util.ErrNotExist
	}
	refuse := func(check NodeTestCheck, forbidden bool, format string, args ...any) error {
		return &nodeTestRefusal{NodeTestError{Message: fmt.Sprintf(format, args...), Forbidden: forbidden}, check}
	}
	if !perm.CanRead(unit_model.TypeActions) {
		return nil, nil, refuse(NodeTestCheck{Off: NodeTestOffNoActions, Name: repo.FullName()}, true, "you can't read Actions in %s", repo.FullName())
	}
	t, err := anorak_model.GetTrigger(ctx, repoID, triggerID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil, refuse(NodeTestCheck{Off: NodeTestOffTriggerGone}, false, "the trigger that made run #%d is gone", runID)
	} else if err != nil {
		return nil, nil, err
	}
	if !CanRunTrigger(perm) {
		return nil, nil, refuse(NodeTestCheck{Off: NodeTestOffNoRight, Name: t.Name}, true, "you can't run %s: that needs write access to the code", t.Name)
	}
	return repo, t, nil
}

// NodeTestOptions are a test's request: the node of a file at the page's ref, the run whose needs and inputs it pins,
// and the branch's unsaved changes, which only someone who may edit the branch can test.
type NodeTestOptions struct {
	File        string
	NodeID      string
	RefType     string
	Ref         string
	Commit      string // the commit the page showed; "" takes the ref's
	SourceRunID int64
	Kind        string // anorak_model.NodeTestNode or NodeTestUpTo
	Step        int    // the last step an upto test runs, 0-based
	Drafts      map[string]FileDraft
}

// StartNodeTest runs one node of a CI repo's pipeline file as its own Actions run in the source run's code repo: the
// file at the page's commit with the unsaved changes over it, cut down to the node, with the needs and inputs the node
// had in the source run pinned, run as doer. It posts no status and isn't a run of the file; it replaces doer's other
// running tests of the node. Errors are util.ErrNotExist, a NodeTestError or a ChangesetError when it can't start.
func StartNodeTest(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, opts NodeTestOptions) (*anorak_model.NodeTest, error) {
	step := -1
	switch opts.Kind {
	case anorak_model.NodeTestNode:
	case anorak_model.NodeTestUpTo:
		if opts.Step < 0 {
			return nil, testErr("pick the step to run up to")
		}
		step = opts.Step
	default:
		return nil, testErr("unknown kind of test %q", opts.Kind)
	}
	isWorkflowFile := IsWorkflowFilePath(opts.File) // a job of ciRepo's own workflow, pinned from one of its runs
	if !CanonicalPipelinePath(opts.File) && !isWorkflowFile || !pipeline.IsNodeID(opts.NodeID) {
		return nil, util.ErrNotExist
	}
	ciPerm, err := access_model.GetDoerRepoPermission(ctx, ciRepo, doer)
	if err != nil {
		return nil, err
	}
	if !ciPerm.CanRead(unit_model.TypeCode) {
		return nil, util.ErrNotExist
	}
	ref, err := ResolvePipelineRef(ctx, ciRepo, opts.RefType, opts.Ref)
	if err != nil {
		return nil, err
	}
	if opts.Commit != "" && opts.Commit != ref.Commit {
		return nil, testErr("%s moved since the page loaded: reload it to test what's there now", ref.Name)
	}
	var src *anorak_model.Run
	var srcAction *actions_model.ActionRun
	codeRepo, trigger := ciRepo, &anorak_model.Trigger{}
	var srcNumber int64 // the run as the messages name it
	if isWorkflowFile {
		if srcAction, err = WorkflowFileRun(ctx, ciRepo, opts.File, opts.SourceRunID); err != nil {
			return nil, err
		}
		if err := workflowTestAccess(ctx, doer, ciRepo); err != nil {
			return nil, err
		}
		srcNumber = srcAction.Index
	} else {
		if src, err = anorak_model.GetRun(ctx, opts.SourceRunID); err != nil {
			return nil, err
		}
		if src.CIRepoID != ciRepo.ID || src.PipelinePath != opts.File {
			return nil, util.ErrNotExist
		}
		if codeRepo, trigger, err = nodeTestAccess(ctx, doer, src.RepoID, src.TriggerID, src.ID); err != nil {
			return nil, err
		}
		srcNumber = src.ID
	}
	if unit_model.TypeActions.UnitGlobalDisabled() || !codeRepo.UnitEnabled(ctx, unit_model.TypeActions) {
		return nil, testErr("Actions is disabled for %s", codeRepo.FullName())
	}
	if err := CheckChangeset(opts.Drafts); err != nil {
		return nil, err
	}
	if len(opts.Drafts) > 0 {
		may := ref.Type == "branch" && !ciRepo.IsArchived
		if may {
			// on production and in their draft unsaved changes are the person's draft: the right to save it tests them
			branch := ref.Name
			if mine := putlive.DraftBranch(doer.ID); branch == ciRepo.DefaultBranch {
				branch = mine
			}
			if may, err = ciPerm.CanWriteRef(ctx, ciRepo.ID, doer, git.RefNameFromBranch(branch)); err != nil {
				return nil, err
			}
		}
		if !may {
			return nil, &ChangesetError{Message: "you can't test unsaved changes on " + ref.Name}
		}
	}

	content, nodeFiles, err := readNodeTestFiles(ctx, ciRepo, ref.Commit, opts, step)
	if err != nil {
		return nil, err
	}
	g, _ := pipeline.ParseGraph(opts.File, content)
	var node *pipeline.Node
	if g != nil {
		if i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == opts.NodeID }); i >= 0 {
			node = &g.Nodes[i]
		}
	}
	if node == nil {
		return nil, testErr("%s isn't in %s any more", opts.NodeID, opts.File)
	}
	g.ResolveNodeFiles(func(p string) ([]byte, error) {
		if c, ok := nodeFiles[p]; ok {
			return []byte(c), nil
		}
		return nil, util.NewNotExistErrorf("%s isn't used", p)
	})
	if off := nodeTestOff(node); off != "" {
		return nil, testErr("%s can't be tested: %s", opts.NodeID, map[string]string{
			NodeTestOffApproval: "an approval waits for people", NodeTestOffWorkflow: "test the nodes of its file on their own page",
			NodeTestOffUnknown: "it names no node Anorak runs",
		}[off])
	}
	workflow, err := pipeline.TestWorkflow(content, opts.NodeID, step)
	if err != nil {
		return nil, testErr("%v", err)
	}
	if _, err := jobparser.Parse(workflow); err != nil {
		return nil, testErr("the test of %s doesn't parse: %v", opts.NodeID, err)
	}

	if !isWorkflowFile {
		if srcAction, err = RunActionRun(ctx, src); err != nil {
			return nil, err
		} else if srcAction == nil {
			return nil, testErr("run #%d has no Actions run: pick another run", src.ID)
		}
	}
	pinned, inputs, called, err := pinNodeInputs(ctx, srcAction, srcNumber, node)
	if err != nil {
		return nil, err
	}

	drafted := false
	for p := range opts.Drafts {
		_, used := nodeFiles[p]
		drafted = drafted || p == opts.File || used
	}
	actionRun := &actions_model.ActionRun{
		Title: fmt.Sprintf("Test of %s · pinned from run #%d", opts.NodeID, srcNumber), RepoID: codeRepo.ID, OwnerID: codeRepo.OwnerID,
		WorkflowID: opts.File, TriggerUserID: doer.ID, Ref: srcAction.Ref, CommitSHA: srcAction.CommitSHA, Event: srcAction.Event,
		EventPayload: srcAction.EventPayload, TriggerEvent: srcAction.TriggerEvent, Status: actions_model.StatusWaiting,
		WorkflowRepoID: ciRepo.ID, WorkflowCommitSHA: ref.Commit, IsScopedRun: true, IsForkPullRequest: srcAction.IsForkPullRequest,
		NeedApproval: true, // held until its row is in, so its job never runs with nothing pinned
	}
	test := &anorak_model.NodeTest{
		RepoID: codeRepo.ID, CIRepoID: ciRepo.ID, File: opts.File, NodeID: opts.NodeID, Kind: opts.Kind, Step: max(step, 0),
		TriggerID: trigger.ID, DoerID: doer.ID, CICommitSHA: ref.Commit,
		Drafted: drafted, Called: called, Pinned: pinned, Inputs: inputs, NodeFiles: nodeFiles,
	}
	if isWorkflowFile {
		test.SourceActionRunID = srcAction.ID
	} else {
		test.SourceRunID = src.ID
	}
	if err := anorak_model.InsertNodeTest(ctx, test); err != nil { // first, so holdNodeTestApproval knows the run is a test's
		return nil, err
	}
	if err := actions_service.PrepareRunAndInsert(ctx, workflow, actionRun, inputs); err != nil {
		if err := anorak_model.DeleteNodeTest(ctx, test.ID); err != nil {
			log.Error("Delete node test %d: %v", test.ID, err)
		}
		return nil, testErr("%s: %v", opts.File, err)
	}
	test.ActionRunID = actionRun.ID
	if err := anorak_model.SetNodeTestActionRun(ctx, test.ID, actionRun.ID); err != nil {
		cancelActionRun(ctx, actionRun.ID, codeRepo.ID) // the pending row stays, so the run stays held if this fails too
		return nil, err
	}
	if _, err := actions_service.ApproveRuns(ctx, codeRepo, doer, []int64{actionRun.ID}); err != nil || !approvedBy(ctx, actionRun, doer) {
		cancelActionRun(ctx, actionRun.ID, codeRepo.ID)
		return nil, cmp.Or(err, errors.New("the test's run couldn't be started"))
	}
	cancelOlderNodeTests(ctx, test)
	return test, nil
}

// readNodeTestFiles reads the file at the commit with the drafts over it, and the node files the tested steps use.
func readNodeTestFiles(ctx context.Context, ciRepo *repo_model.Repository, commitSHA string, opts NodeTestOptions, step int) ([]byte, map[string]string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, nil, err
	}
	read := overlayReader(pipelineFileReader(ctx, gitRepo, commit), opts.Drafts)
	content, err := read(opts.File)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil, testErr("%s isn't in %s or your unsaved changes", opts.File, ciRepo.FullName())
	} else if errors.Is(err, ErrPipelineFileTooLarge) {
		return nil, nil, testErr("%s: %v", opts.File, err)
	} else if err != nil {
		return nil, nil, err
	}
	g, _ := pipeline.ParseGraph(opts.File, content)
	files := map[string]string{}
	if g == nil {
		return content, files, nil
	}
	i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == opts.NodeID })
	if i < 0 {
		return content, files, nil
	}
	steps := g.Nodes[i].Steps
	if step >= 0 && step < len(steps) {
		steps = steps[:step+1]
	}
	size := 0
	for _, s := range steps {
		p, ok := pipeline.NodeFileUses(s.Uses)
		if !ok || files[p] != "" {
			continue
		}
		c, err := read(p)
		if errors.Is(err, util.ErrNotExist) || errors.Is(err, ErrPipelineFileTooLarge) {
			return nil, nil, testErr("%s isn't in %s or your unsaved changes", p, ciRepo.FullName())
		} else if err != nil {
			return nil, nil, err
		}
		if size += len(c); size > MaxChangesetSize || len(files) >= MaxChangesetFiles {
			return nil, nil, testErr("the node files %s uses are over the size a test takes", opts.NodeID)
		}
		files[p] = string(c)
	}
	return content, files, nil
}

// pinNodeInputs takes the needs and inputs the node's job had in the latest attempt of the source run: what its Input
// tab shows. The node must have run there, and every need it has now must be one the job had.
func pinNodeInputs(ctx context.Context, srcAction *actions_model.ActionRun, srcID int64, node *pipeline.Node) (map[string]*anorak_model.NodeTestNeed, map[string]any, bool, error) {
	jobs, err := nodeJobs(ctx, srcAction, node.ID)
	if err != nil {
		return nil, nil, false, err
	}
	i := slices.IndexFunc(jobs, func(j *actions_model.ActionRunJob) bool { return j.TaskID != 0 })
	if i < 0 {
		return nil, nil, false, testErr("%s didn't run in run #%d: pick a run where it ran", node.ID, srcID)
	}
	job := jobs[i]
	needs, err := actions_service.NeedsOfJob(ctx, job)
	if err != nil {
		return nil, nil, false, err
	}
	pinned := make(map[string]*anorak_model.NodeTestNeed, len(node.Needs))
	for _, id := range node.Needs {
		need, ok := needs[id]
		if !ok {
			return nil, nil, false, testErr("needs.%s isn't in run #%d: pick a run where it ran", id, srcID)
		}
		pinned[id] = &anorak_model.NodeTestNeed{Result: need.Result, Outputs: need.Outputs}
	}
	task, err := actions_model.GetTaskByID(ctx, job.TaskID)
	if err != nil {
		return nil, nil, false, err
	}
	inputs, err := actions_service.InputsForTask(ctx, task)
	if err != nil {
		return nil, nil, false, err
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	return pinned, inputs, job.ParentJobID != 0, nil
}

func cancelActionRun(ctx context.Context, actionRunID, repoID int64) {
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, repoID, actionRunID)
	if err == nil {
		var jobs []*actions_model.ActionRunJob
		if jobs, err = actions_model.GetLatestAttemptJobsByRun(ctx, actionRun); err == nil {
			_, err = actions_service.ForceCancelRun(ctx, actionRun, jobs)
		}
	}
	if err != nil {
		log.Error("%s cancel node test run %d: %v", logPrefix, actionRunID, err)
	}
}

// cancelOlderNodeTests cancels the tester's other running tests of the node started before test, so racing starts
// leave the newest.
func cancelOlderNodeTests(ctx context.Context, test *anorak_model.NodeTest) {
	running, err := anorak_model.ListRunningNodeTests(ctx, test.DoerID, test.CIRepoID, test.File, test.NodeID)
	if err != nil {
		log.Error("%s running tests of %s %s: %v", logPrefix, test.File, test.NodeID, err)
		return
	}
	for _, t := range running {
		if t.ID >= test.ID {
			continue
		}
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, t.RepoID, t.ActionRunID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			log.Error("%s node test %d: %v", logPrefix, t.ID, err)
			continue
		}
		jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, actionRun)
		if err == nil {
			_, err = actions_service.CancelRun(ctx, actionRun, jobs)
		}
		if err != nil {
			log.Error("%s cancel node test %d: %v", logPrefix, t.ID, err)
		}
	}
}

// NodeTestView is a test as the node page's Last run panel shows it.
type NodeTestView struct {
	Test      *anorak_model.NodeTest
	ActionRun *actions_model.ActionRun // nil once Actions history removed it
	Repo      *repo_model.Repository
	NodeRun   *NodeRun // nil before its job exists
	Pinned    string   // JSON: the needs and inputs it was given
}

// GetNodeTestView reads doer's test of a CI repo's node for its page, checking again that doer may test there. Anyone
// else's test, or one of another node, is util.ErrNotExist.
func GetNodeTestView(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, id int64, file, nodeID string) (*NodeTestView, error) {
	if doer == nil {
		return nil, util.ErrNotExist
	}
	t, err := anorak_model.GetNodeTest(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.DoerID != doer.ID || t.CIRepoID != ciRepo.ID || t.File != file || t.NodeID != nodeID {
		return nil, util.ErrNotExist
	}
	repo := ciRepo
	if t.SourceActionRunID != 0 {
		err = workflowTestAccess(ctx, doer, ciRepo)
	} else {
		repo, _, err = nodeTestAccess(ctx, doer, t.RepoID, t.TriggerID, t.SourceRunID)
	}
	if err != nil {
		return nil, err
	}
	v := &NodeTestView{Test: t, Repo: repo}
	v.ActionRun, err = actions_model.GetRunByRepoAndID(ctx, t.RepoID, t.ActionRunID)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	input := map[string]any{}
	if v.ActionRun != nil {
		input["github.sha"] = v.ActionRun.CommitSHA
	}
	for k, val := range t.Inputs {
		input["inputs."+k] = val
	}
	for id, need := range t.Pinned {
		input["needs."+id+".result"] = need.Result.String()
		for k, val := range need.Outputs {
			input["needs."+id+".outputs."+k] = val
		}
	}
	if v.Pinned, err = indentJSON(input); err != nil || v.ActionRun == nil {
		return v, err
	}
	v.NodeRun, err = GetNodeRun(ctx, v.ActionRun, t.NodeID, true)
	return v, err
}

// pinnedNeeds answers a node test's needs for its tested job, the top-level job of the node.
func pinnedNeeds(ctx context.Context, job *actions_model.ActionRunJob) (map[string]*actions_service.TaskNeed, bool, error) {
	if job.ParentJobID != 0 || len(job.Needs) > 0 {
		return nil, false, nil
	}
	t, err := anorak_model.GetNodeTestByActionRun(ctx, job.RunID)
	if err != nil || t == nil || t.NodeID != job.JobID {
		return nil, false, err
	}
	needs := make(map[string]*actions_service.TaskNeed, len(t.Pinned))
	for id, n := range t.Pinned {
		needs[id] = &actions_service.TaskNeed{Result: n.Result, Outputs: maps.Clone(n.Outputs)}
	}
	return needs, true, nil
}

// approvedBy reports whether doer's approval of the run took, theirs from this start or from its Actions page.
func approvedBy(ctx context.Context, run *actions_model.ActionRun, doer *user_model.User) bool {
	current, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, run.ID)
	return err == nil && !current.NeedApproval && current.ApprovedBy == doer.ID
}

// holdNodeTestApproval keeps a node test's run held until its row is in, and then lets only its tester start it, so it
// never runs unpinned or as anyone else.
func holdNodeTestApproval(ctx context.Context, run *actions_model.ActionRun, doer *user_model.User) (bool, error) {
	if run.WorkflowID == anorak_model.BeforePublishingWorkflow { // only as its attempt's person, once the attempt names it
		running, err := anorak_model.PublishAttemptRunning(ctx, run.RepoID, run.ID)
		return !running || doer.ID != run.TriggerUserID, err
	}
	if !run.IsScopedRun {
		return false, nil
	}
	if _, err := anorak_model.GetRunFileByActionRun(ctx, run.ID); err == nil {
		return false, nil
	} else if !errors.Is(err, util.ErrNotExist) {
		return false, err
	}
	t, err := anorak_model.GetNodeTestByActionRun(ctx, run.ID) // a workflow job's test is scoped to its own repo, so any scoped run is checked
	if err != nil {
		return false, err
	} else if t != nil {
		return t.DoerID != doer.ID, nil
	}
	return anorak_model.HasPendingNodeTest(ctx, run.RepoID, run.WorkflowRepoID, run.TriggerUserID, run.WorkflowID)
}

// pinnedInputs answers a node test's inputs for its tested job.
func pinnedInputs(ctx context.Context, run *actions_model.ActionRun, job *actions_model.ActionRunJob) (*actions_service.PinnedJobInputs, error) {
	if job.ParentJobID != 0 || !run.IsScopedRun {
		return nil, nil //nolint:nilnil // not a test's job
	}
	t, err := anorak_model.GetNodeTestByActionRun(ctx, run.ID)
	if err != nil || t == nil || t.NodeID != job.JobID {
		return nil, err
	}
	inputs := maps.Clone(t.Inputs)
	if inputs == nil {
		inputs = map[string]any{}
	}
	return &actions_service.PinnedJobInputs{Inputs: inputs, Called: t.Called}, nil
}

// readTestNodeFile reads a node file of a node test's run from what the test read when it started, ok false for any
// other run.
func readTestNodeFile(ctx context.Context, run *actions_model.ActionRun, p string) ([]byte, bool, error) {
	t, err := anorak_model.GetNodeTestByActionRun(ctx, run.ID)
	if err != nil || t == nil {
		return nil, false, err
	}
	if c, ok := t.NodeFiles[p]; ok {
		return []byte(c), true, nil
	}
	return nil, true, util.NewNotExistErrorf("%s isn't one of the node files the test read", p)
}
