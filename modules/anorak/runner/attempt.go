// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

const (
	sendEvery    = 100 * time.Millisecond
	contextEvery = 2 * time.Second // between live reports of the context window
	batchEvents  = 240             // the journal's 256, less what the server adds after a turn's end
	batchBytes   = 4 * 1024 * 1024
	offsetBlock  = 1024 // delta offsets reserved in the spool at a time
)

// RenewEvery is how often an attempt renews its lease, which is also how soon it learns of a stop.
var RenewEvery = agent.LeaseRenew

// The other lease timings, which tests shorten.
var (
	leaseTTL      = agent.LeaseTTL
	approvalRenew = time.Second     // while an approval waits for the driver
	renewMargin   = 5 * time.Second // the engine stops this long before the lease would run out unconfirmed
)

type deltaKey struct {
	kind   agent.Kind
	callID string
}

// attempt runs one leased turn. Its goroutines are joined before run returns, and the engine has stopped by then:
//   - a watchdog ends the attempt when no renewal has been confirmed for the lease's time, by the runner's clock, from
//     the moment the poll was sent, whatever else is slow or stuck;
//   - the sender sends live text and durable events, the events until acknowledged;
//   - the renewer renews and queues the commands renewals bring, which a worker carries out in order, each once.
//
// A fenced call or a refusal that can't change drops what is unacknowledged; any other ending keeps it spooled.
type attempt struct {
	review  *agent.MemoryReview // the background memory review the server granted with the turn's end, under mu
	r       *Runner
	lease   *agent.Lease
	resumed bool // it resumes a previous run's spooled attempt after a restart
	log     *slog.Logger
	san     *agent.Sanitizer
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	asks    *approvals // of the turn's tools that ask

	wake     chan struct{} // something to send
	waited   chan struct{} // an approval request went out, so renewals speed up
	renewed  chan struct{} // the watchdog's deadline moved
	commands chan struct{} // renewals queued commands

	sendMu sync.Mutex // one send at a time, so a batch never goes twice at once

	mu         sync.Mutex
	sanGen     int // the rules generation san was built from
	delivering string
	uncertain  string // a command a previous run may have handed the engine
	session    Session
	pending    []agent.RunnerEvent // sanitized, in order, not acknowledged yet
	deltas     []agent.RunnerDelta
	streams    map[deltaKey]*agent.Stream
	offset     int64
	reserved   int64 // offsets below it are spooled as used
	queue      []*agent.RenewResponse
	ack        int64
	done       map[string]bool      // commands carried out
	waiting    bool                 // an approval request is out
	close      bool                 // the agent asked to close the task when the turn ends
	title      string               // the title the agent gave the task, sent with the turn's end
	headline   string               // the agent's one line for the task list, sent with the turn's end
	steps      []agent.Step         // the agent's last set_steps, sent with plan revisions after it and the turn's end
	publish    *agent.PublishAnswer // a Before each push task's answer_push, sent with the turn's end
	// tasksRecorded: the context.loaded for the lease's snapshot is queued; lookupsRecorded counts those for lookups
	tasksRecorded   bool
	issuesRecorded  bool // the context.loaded for the lease's linked issues is queued
	lookupsRecorded int
	engine          json.Value // the engine adapter's state, spooled with the attempt
	renewedAt       time.Time
	ended           bool               // the turn's end is queued, or held for its save
	held            *agent.RunnerEvent // a same-files Work turn's turn.completed, which its save sends
	save            *turnSave          // where that save stands
	parent          context.Context    // the runner's: once it ends, a turn that hasn't ended keeps its spool, so the next start resumes it
	dropped         bool               // a fence or a refusal stopped the attempt, which nothing resumes
	ownStop         bool               // the attempt stopped for its own reason before the runner did, so the lease runs out instead
	spent           bool               // a node or pull request turn's tool calls ran out, which ended it
	stopOnce        sync.Once

	branch branchWatch
	added  addedRepos // the agent's adds and the removals renewals bring
	wt     *Worktree  // the turn's workspace once prepared, under mu

	keeper SessionKeeper // the turn's folder, when its session is kept at the turn's end

	// told says the attempt records how its session started, why the codes of agent.SessionReasons it started new for
	told bool
	why  map[string]bool

	context     *agent.ContextWindow // the latest the engine reported
	contextDue  bool                 // it goes out with the next send
	contextSent time.Time
}

// newAttempt sets the attempt up, its context included, before anything can see it. recovered is the spool of a
// previous run, if any.
func newAttempt(parent context.Context, r *Runner, lease *agent.Lease, sentAt time.Time, recovered *spoolFile) (*attempt, error) {
	secrets := slices.DeleteFunc(leaseSecrets(lease), func(s string) bool { return s == "" })
	for _, s := range secrets {
		r.redact.register(s)
	}
	gen := r.redact.generation() // before the sanitizer, so a change in between is taken up later rather than missed
	san, err := r.redact.sanitizer()
	if err != nil {
		for _, s := range secrets {
			r.redact.unregister(s)
		}
		return nil, err
	}
	a := &attempt{
		r: r, lease: lease, resumed: recovered != nil, san: san, sanGen: gen,
		log:  r.log.With("attempt", lease.Attempt, "task", lease.Task, "repo", lease.Repo.Owner+"/"+lease.Repo.Name),
		wake: make(chan struct{}, 1), waited: make(chan struct{}, 1), renewed: make(chan struct{}, 1), commands: make(chan struct{}, 1),
		streams: map[deltaKey]*agent.Stream{}, done: map[string]bool{}, renewedAt: sentAt, branch: branchWatch{poke: make(chan struct{}, 1)},
		asks: newApprovals(), // before the command loop, which drops them
	}
	if recovered != nil {
		a.engine = recovered.EngineState
		a.close, a.title, a.headline, a.steps, a.tasksRecorded, a.issuesRecorded = recovered.Close, recovered.Title, recovered.Headline, recovered.Steps, recovered.TasksRecorded, recovered.IssuesRecorded
		a.publish = recovered.Publish
		if recovered.Held != nil && recovered.Save != nil {
			a.held, a.save, a.ended = recovered.Held, recovered.Save, true
		}
		a.pending = append([]agent.RunnerEvent{}, recovered.Events...)
		a.offset, a.reserved, a.ack, a.uncertain = recovered.NextOffset, recovered.NextOffset, recovered.Ack, recovered.Delivering
		for _, id := range recovered.Done {
			a.done[id] = true
		}
	}
	a.parent = parent
	a.ctx, a.cancel = context.WithCancel(parent)
	return a, nil
}

// leaseSecrets are the lease's values every sanitizer of the attempt hides.
func leaseSecrets(lease *agent.Lease) []string {
	secrets := []string{lease.GitToken, lease.ReadToken}
	if lease.ModelServer != nil {
		secrets = append(secrets, lease.ModelServer.Key)
	}
	return secrets
}

// refreshSanitizer takes up a change of the redaction rules at once. Open texts end without what their streams held
// back, which the old rules judged; events already queued keep their form, so a retry stays the same, and the server
// sanitizes them again with its rules. The caller holds a.mu.
func (a *attempt) refreshSanitizer() {
	gen := a.r.redact.generation()
	if gen == a.sanGen {
		return
	}
	san, err := a.r.redact.sanitizer()
	if err != nil {
		a.log.Error("new redaction rules", "err", err)
		return
	}
	a.san, a.sanGen = san, gen
	clear(a.streams)
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (a *attempt) run(start func(context.Context, *Turn) (Session, error)) {
	defer func() {
		a.cancel()
		a.wg.Wait()
		a.mu.Lock()
		left, dropped := len(a.pending), a.dropped
		if a.held != nil { // its save is still to come
			left++
		}
		keep := a.parent.Err() != nil && !dropped && !a.ownStop && !a.ended && !a.spent
		if keep {
			a.saveSpool() // with the engine's last state, also for a turn that queued nothing yet
		}
		a.mu.Unlock()
		if (left == 0 || dropped) && !keep {
			a.r.spool.remove(a.lease.Attempt)
		}
		a.r.redact.forget(a.lease)
	}()
	a.wg.Go(a.watchdog)
	a.wg.Go(a.sendLoop)
	a.wg.Go(a.renewLoop)
	a.wg.Go(a.commandLoop)

	if !a.drain() { // a previous run's events go first
		return
	}
	a.mu.Lock()
	held := a.held != nil
	a.mu.Unlock()
	if held { // the turn ended before a restart: only its save is left
		a.saveTurn()
		return
	}
	var worktree *Worktree
	var note *WorkspaceNote
	if a.noWorkspace() { // a prompt node's: no copy of the code, only an empty folder the sandbox makes per start
		sb, ok := a.r.sandbox.(ReviewSandbox)
		if !ok {
			a.log.Error("a node turn with no workspace on a sandbox that can't start an engine outside one")
			a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "node_unsupported"})
			a.drain()
			return
		}
		worktree = &Worktree{ws: reviewWorkspace{sb: sb, person: a.lease.CredentialOwner}, r: a.r.redact, log: a.log}
	} else if a.r.sandbox != nil {
		if a.resumed && a.lease.AddRepo && !a.rereadRepos() {
			return
		}
		ws, n, err := a.r.sandbox.Prepare(a.ctx, a.lease, a.resumed)
		if err != nil {
			if a.ctx.Err() == nil {
				a.prepareFailed(err)
			}
			return
		}
		worktree, note = &Worktree{ws: ws, r: a.r.redact, log: a.log}, n
		a.mu.Lock()
		a.wt = worktree
		a.mu.Unlock()
	}
	conversation, err := a.conversationPages(false)
	if err != nil {
		a.failed(err, "read the conversation")
		return
	}
	title := chatTitle(conversation) // before a summary drops the events that name it
	kept, unfit := a.takeSession(worktree, conversation)
	ok := true
	if kept == nil { // a kept session has the earlier turns
		conversation, ok = a.summarize(conversation)
	}
	if !ok {
		return
	}
	var memory *agent.MemorySnapshot
	var personal *agent.PersonalMCPListing
	var tools, later []Tool
	switch a.lease.Mode {
	case agent.PhaseNode:
		if a.lease.Node == nil || a.lease.Node.Check() != nil || worktree == nil {
			a.log.Error("a node turn without a valid node or a workspace")
			a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "node_unsupported"})
			a.drain()
			return
		}
		answered := slices.ContainsFunc(conversation, func(e agent.Envelope) bool { return e.Kind == agent.KindNodeCompleted && e.Turn == a.lease.Turn })
		submit := func(c agent.NodeCompleted) bool { return a.queueBeforeEnd(agent.KindNodeCompleted, c) }
		if a.lease.Node.NoWorkspace {
			if answered { // an earlier attempt's answer went in: nothing to ask the model again
				a.endTurn(agent.KindTurnCompleted, agent.TurnCompleted{})
				a.drain()
				return
			}
			tools = []Tool{submitOutputsTool(a.lease.Node, false, submit)}
			break
		}
		call := func(ctx context.Context, name string, c agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
			return a.r.client.NodeTool(ctx, a.lease.Attempt, a.lease.Gen, name, c)
		}
		var programs *turnPrograms
		if sb, ok := a.r.sandbox.(MCPSandbox); ok {
			programs = newTurnPrograms(a.ctx, sb, a.lease.CredentialOwner, func(ctx context.Context, server string) (*agent.MCPEnvResponse, error) {
				return a.r.client.NodeMCPEnv(ctx, a.lease.Attempt, a.lease.Gen, server)
			})
			defer programs.close()
		}
		node, err := nodeTools(a.lease.Node, worktree.Dir(), pipelineTools(a.lease, a.pipelineCalls()), a.lease.NodeTools, call, programs, answered, submit)
		if err != nil {
			a.log.Error("a node turn whose tools the lease doesn't describe", "err", err)
			a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "node_unsupported"})
			a.drain()
			return
		}
		tools = a.budgeted(node, a.lease.Node.MaxTurns, submitOutputs)
	case agent.PhaseReview: // its answer's tool alone, spent when an earlier attempt answered
		answered := slices.ContainsFunc(conversation, func(e agent.Envelope) bool {
			return (e.Kind == agent.KindReviewCompleted || e.Kind == agent.KindPullReplied) && e.Turn == a.lease.Turn
		})
		pull := pullTurn(a.lease)
		if pull == nil {
			tools = []Tool{submitReviewTool(nil, answered, func(r agent.ReviewCompleted) { a.queueEvent(agent.KindReviewCompleted, r) })}
			break
		}
		var diff DiffWorkspace
		if worktree != nil {
			diff, _ = worktree.ws.(DiffWorkspace)
		}
		if diff == nil || pull.Check() != nil || a.lease.BaseSHA != a.lease.Review.HeadSHA || len(a.lease.Repos) > 0 || a.lease.AddRepo ||
			pull.Reply != nil && !replyAsked(conversation, pull.Reply.CommentID) ||
			a.lease.Engine != agent.EngineClaude && a.lease.Engine != agent.EngineCodex {
			a.log.Error("a pull request turn on an engine, a host or a lease that can't run one", "engine", a.lease.Engine)
			a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "no_reviews"})
			a.drain()
			return
		}
		tools = a.budgeted(pullTools(worktree.Dir(), diff, a.lease.Review, answered,
			func(r agent.ReviewCompleted) { a.queueBeforeEnd(agent.KindReviewCompleted, r) },
			func(r agent.PullReplied) { a.queueBeforeEnd(agent.KindPullReplied, r) },
		), agent.MaxPullReviewCalls, "submit_review", "submit_reply")
	default:
		memory, err = a.r.client.Memory(a.ctx, a.lease.Attempt, a.lease.Gen)
		if err != nil && !errors.Is(err, ErrNoMemory) && a.ctx.Err() == nil {
			memory, err = a.r.client.Memory(a.ctx, a.lease.Attempt, a.lease.Gen) // once more, so a resumed session keeps its tool
		}
		if err != nil && !errors.Is(err, ErrNoMemory) {
			a.log.Warn("read the memory of the turn's person; the turn goes without it", "err", err)
		}
		lookups := taskLookups{
			list: func(ctx context.Context, after int64, limit int) (*agent.TaskPage, error) {
				return a.r.client.Tasks(ctx, a.lease.Attempt, a.lease.Gen, after, limit)
			},
			read: func(ctx context.Context, index, head, after int64, limit int) (*agent.TaskConversationPage, error) {
				return a.r.client.TaskConversation(ctx, a.lease.Attempt, a.lease.Gen, index, head, after, limit)
			},
			record: a.recordLookup,
		}
		tools = append(taskTools(lookups), closeTool(a.askClose), suggestTool(), headlineTool(a.setHeadline))
		if a.lease.Fix == nil && mayRetitle(conversation) {
			tools = append(tools, titleTool(a.setTitle))
		}
		if len(a.lease.Repos) > 0 || a.lease.AddRepo {
			tools = append(tools, mergeOrderTool(func(ctx context.Context, repos []string) (*agent.MergeOrderSet, error) {
				return a.r.client.SetMergeOrder(ctx, a.lease.Attempt, a.lease.Gen, &agent.MergeOrderSet{Repos: repos})
			}))
		}
		tools = append(tools, pipelineTools(a.lease, a.pipelineCalls())...)
		tools = append(tools, pipelineActionTools(a.lease, a.pipelineActionCalls())...)
		tools = append(tools, ciBranchTools(a.lease, a.cardCalls(), func(ctx context.Context, repo string) error {
			if wt := a.worktree(); wt != nil {
				return wt.AddPushRepo(ctx, repo)
			}
			return nil
		})...)
		tools = append(tools, unsavedTools(a.lease, a.cardCalls())...)
		tools = append(tools, addRepoTool(a.lease, a.cardCalls(), func(ctx context.Context, r agent.LeaseAddedRepo) (string, error) {
			return a.join(ctx, a.worktree(), r)
		})...)
		tools = append(tools, askPermissionTool(a.lease, permissionCalls{
			check: func(ctx context.Context, in agent.PermissionAskInput) (*agent.PermissionCheck, error) {
				return a.r.client.CheckPermissionAsk(ctx, a.lease.Attempt, a.lease.Gen, in)
			},
			call: func(ctx context.Context, call agent.PermissionCall) (*agent.PermissionResult, error) {
				return a.r.client.PermissionAsk(ctx, a.lease.Attempt, a.lease.Gen, call)
			},
		})...)
		tools = append(tools, fleetTools(a.lease, a.fleetCalls())...)
		tools = append(tools, docsTools(a.lease, driveCalls{
			list: func(ctx context.Context, mine bool, task, source int64, folder, after string) (*agent.DriveList, error) {
				return a.r.client.DriveList(ctx, a.lease.Attempt, a.lease.Gen, mine, task, source, driveSourcesOffered(a.lease), folder, after)
			},
			deleted: func(ctx context.Context, mine bool) ([]agent.DriveDeletedFile, error) {
				return a.r.client.DriveDeleted(ctx, a.lease.Attempt, a.lease.Gen, mine)
			},
			read: func(ctx context.Context, mine bool, task, source, issue int64, path, pages, next string) (*agent.DriveText, error) {
				return a.r.client.DriveText(ctx, a.lease.Attempt, a.lease.Gen, mine, task, source, issue, path, pages, next)
			},
			search: func(ctx context.Context, mine bool, source int64, in, query string, after int) (*agent.DriveSearch, error) {
				return a.r.client.DriveSearch(ctx, a.lease.Attempt, a.lease.Gen, mine, source, in, query, after, a.lease.DocsArtifacts, driveSourcesOffered(a.lease), a.lease.DocsHistory)
			},
			searchRepos: func(ctx context.Context, repo, in, query string, after int) (*agent.DriveSearch, error) {
				return a.r.client.DriveSearchRepos(ctx, a.lease.Attempt, a.lease.Gen, repo, in, query, after)
			},
			readRepos: func(ctx context.Context, repo string, task int64, pages, next string) (*agent.DriveText, error) {
				return a.r.client.DriveTextRepos(ctx, a.lease.Attempt, a.lease.Gen, repo, task, pages, next)
			},
			fetch: a.driveFetch(),
		})...)
		tools = append(tools, artifactTools(a.lease, a.artifactCalls())...)
		tools = append(tools, appTools(a.lease, a.appCalls())...)
		tools = append(tools, stepsTool(a.lease, a.setSteps)...)
		tools = append(tools, answerPushTool(a.lease, a.setPublish)...)
		tools = append(tools, createIssueTool(a.lease, func(ctx context.Context, in *agent.IssueCreate) (*agent.IssueCreatedAnswer, error) {
			return a.r.client.CreateIssue(ctx, a.lease.Attempt, a.lease.Gen, in)
		})...)
		tools = append(tools, driveWriteTools(a.lease, a.artifactCalls())...)
		if _, ok := a.r.sandbox.(SavedWorkImporter); ok {
			tools = append(tools, savedTools(savedLookups{
				list: func(ctx context.Context, before int64, limit int) (*agent.SavedWorkPage, error) {
					return a.r.client.ListSavedWork(ctx, a.lease.Attempt, a.lease.Gen, before, limit)
				},
				fetch: func(ctx context.Context, id int64) ([]agent.SavedRef, error) {
					return a.r.ImportSavedWork(ctx, a.lease.Attempt, a.lease.Gen, id)
				},
			})...)
		}
		if f := a.lease.Fix; f != nil {
			tools = append(tools, disputeTool(f.Findings, func(d agent.ReviewDisputed) { a.queueEvent(agent.KindReviewDisputed, d) }))
		} else if a.lease.Mode == agent.PhaseBuild {
			later = append(later, notHere(disputeTool(0, nil), errNoFindings))
		}
		if a.lease.PersonalMCP {
			personal = a.personalMCP()
			tools = append(tools, personalMCPTools(personal, a.cardCalls(), func(ctx context.Context, name string, call agent.PersonalMCPCall) (*agent.NodeToolAnswer, error) {
				return a.r.client.PersonalMCPCall(ctx, a.lease.Attempt, a.lease.Gen, name, call)
			})...)
		}
	}
	if memory != nil {
		tools = append(tools, memoryTool(func(ctx context.Context, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
			req.Gen = a.lease.Gen
			return a.r.client.MemoryCall(ctx, a.lease.Attempt, req)
		}, memory.Shared))
	}
	tasks := a.lease.Tasks
	if a.lease.Mode == agent.PhaseNode || pullTurn(a.lease) != nil { // reads no other task
		tasks = nil
	}
	tools = a.asks.guard(applyGroups(tools, taskPermissions(conversation)))
	a.startBranchWatch()
	turn := &Turn{
		Lease: a.lease, Conversation: conversation, Worktree: worktree, Workspace: note, State: &EngineState{a: a}, Tools: tools, Later: later,
		Memory: memory, Attachments: a.attachments(conversation), Tasks: tasks, PersonalMCP: personal, Kept: kept, Keep: a.keeper != nil, Log: a.log,
	}
	began, how, why := time.Now(), "new", unfit
	session, err := start(a.ctx, turn)
	switch {
	case kept == nil:
		if why != "" {
			how = "new, not continued"
		}
	case err == nil:
		how = "continued"
	case a.ctx.Err() == nil && (errors.Is(err, ErrNoContinue) || errors.Is(err, ErrContinueUnsent)): // nothing of the turn ran: it starts a new session, with the summary it went without
		var no *NoContinue
		if how = "new, not continued"; errors.As(err, &no) {
			why = strings.Join(no.Why, ",")
			a.addWhy(adapterReasons(no.Why)...)
		} else if !errors.Is(err, ErrNoContinue) {
			how = "new after a failed continue"
			a.log.Warn("continue the folder's kept session; the turn starts a new one", "err", err)
			if errors.Is(err, ErrSessionGone) {
				a.addWhy("gone")
			} else {
				a.addWhy("continue_failed")
			}
		}
		if conversation, ok = a.summarize(conversation); !ok {
			return
		}
		turn.Kept, turn.Conversation = nil, conversation
		session, err = start(a.ctx, turn)
	}
	if errors.Is(err, ErrResumeUnsupported) {
		a.log.Info("the engine can't resume; the lease will run out, and the turn's next attempt carries on")
		return
	}
	if err != nil {
		if a.ctx.Err() == nil {
			a.log.Error("start the engine", "err", err)
			if errors.Is(err, ErrEffortUnsupported) {
				a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "effort_unsupported"})
			} else if errors.Is(err, ErrPullReviewUnsupported) {
				a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "no_reviews"})
			} else if errors.Is(err, ErrNodeUnsupported) {
				a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "node_unsupported"})
			} else if errors.Is(err, ErrModeUnsupported) {
				a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "mode_unsupported"})
			} else if errors.Is(err, ErrLoginRequired) {
				a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: "login_required"})
			} else {
				failed := agent.TurnFailed{Reason: "engine_failed", Retryable: true}
				if worktree != nil {
					failed.Detail = a.r.programNote(worktree.LauncherSaid())
				}
				a.queueEvent(agent.KindTurnFailed, failed)
			}
			a.drain()
		}
		return
	}
	a.mu.Lock()
	a.session = session
	if a.spent { // its turns ran out while it started
		a.wg.Go(func() { _ = session.Stop() })
	}
	delivered := a.lease.Tasks != nil && (len(a.lease.Tasks.Tasks) > 0 || a.lease.Tasks.LeftOut > 0) // as the prompt gives it
	sealed := a.lease.Mode == agent.PhaseNode || pullTurn(a.lease) != nil                            // given no reference block
	first := a.lease.TaskReferences && delivered && !a.tasksRecorded && pullTurn(a.lease) == nil
	issues := a.lease.IssueReferences && !sealed && len(a.lease.Issues) > 0 && !a.issuesRecorded // as the prompt gives them
	a.mu.Unlock()
	var items []agent.ContextItem // as delivered: the engine doesn't say it read them
	var keptBlocks []string       // the reference blocks a continued session had, which its turn didn't give again
	if a.told && a.lease.KeptSessions {
		items = append(items, a.sessionItem(turn.Kept != nil))
		if c, ok := session.(ContinuedSession); ok && turn.Kept != nil {
			keptBlocks = c.KeptBlocks()
		}
	}
	if first {
		item := agent.ContextItem{Kind: agent.ContextTasksSnapshot}
		if a.lease.ContextItems {
			item.Count, item.LeftOut = len(a.lease.Tasks.Tasks), a.lease.Tasks.LeftOut
		}
		if slices.Contains(keptBlocks, "tasks") {
			item.Reason = agent.ContextKept
		}
		items = append(items, item)
	}
	if a.lease.HistorySummary != nil && a.r.history != nil && !a.resumed && turn.Kept == nil { // a resumed attempt's session may not start from the replay, a kept one doesn't
		items = append(items, a.r.history.ReplayItems(conversation)...)
	}
	if issues {
		for _, issue := range a.lease.Issues[:min(len(a.lease.Issues), agent.MaxContextItems-len(items))] {
			item := agent.ContextItem{Kind: agent.ContextIssue, Issue: issue.IssueID}
			if slices.Contains(keptBlocks, "issues") {
				item.Reason = agent.ContextKept
			}
			items = append(items, item)
		}
	}
	if len(items) > 0 {
		a.queueMarked(agent.KindContextLoaded, agent.ContextLoaded{Items: items}, false, func() {
			a.tasksRecorded, a.issuesRecorded = a.tasksRecorded || first, a.issuesRecorded || issues
		})
	}
	signal(a.commands) // commands that came before the engine did
	a.wg.Go(func() {
		<-a.ctx.Done() // whatever ends the attempt stops the engine, and run waits for it
		if err := session.Stop(); err != nil {
			a.log.Error("stop the engine", "err", err)
		}
	})
	silent := true
	for out := range session.Output() {
		if silent {
			if why != "" {
				a.log.Info("the engine's first output", "after", time.Since(began).Round(time.Millisecond), "session", how, "why", why)
			} else {
				a.log.Info("the engine's first output", "after", time.Since(began).Round(time.Millisecond), "session", how)
			}
		}
		silent = false
		switch {
		case a.turnSpent(): // what the engine says while it stops
		case out.Event != nil && (out.Event.Kind == agent.KindTurnCompleted || out.Event.Kind == agent.KindTurnFailed):
			a.asks.drop()
			done, completed := out.Event.Data.(agent.TurnCompleted)
			if completed {
				a.keepSession(done) // before its end goes out, so the folder's next turn finds it
			}
			if completed && a.savesTurn() {
				a.holdEnd(done, title)
			} else {
				a.endTurn(out.Event.Kind, out.Event.Data)
			}
		case out.Event != nil && out.Event.Kind == agent.KindApprovalVoided:
			if a.lease.WithdrawApprovals { // an older server refuses it
				a.queueBeforeEnd(out.Event.Kind, out.Event.Data)
			}
		case out.Event != nil:
			a.queueBeforeEnd(out.Event.Kind, out.Event.Data) // a turn whose calls ran out may end meanwhile
			if out.Event.Kind == agent.KindToolResult {      // a push happens in a tool call
				signal(a.branch.poke)
			}
		case out.Delta != nil:
			a.queueDelta(out.Delta)
		case out.Context != nil:
			a.mu.Lock()
			a.context, a.contextDue = out.Context, true
			a.mu.Unlock()
		case out.Limits != nil:
			if a.lease.Login == agent.LoginSubscription && a.lease.ModelServer == nil {
				a.r.setLimits(connKey{a.lease.CredentialOwner, a.lease.Engine}, out.Limits, time.Now())
			}
		}
	}
	a.mu.Lock()
	ended := a.ended
	a.mu.Unlock()
	if !ended && a.ctx.Err() == nil {
		select { // a service stop signals the engine and the runner at once: the engine ending first isn't a failed turn
		case <-a.parent.Done():
		case <-time.After(engineExitGrace):
		}
	}
	if !ended && a.ctx.Err() == nil {
		a.endTurn(agent.KindTurnFailed, agent.TurnFailed{Reason: "engine_exited", Retryable: true})
	}
	a.flushStreams()
	if a.drain() {
		a.mu.Lock()
		held := a.held != nil
		a.mu.Unlock()
		if held {
			a.saveTurn()
		}
	}
}

// takeSession takes the session the folder's last turn kept, whatever this turn is, so that none outlasts a turn that
// keeps none of its own, and answers it when this turn continues it
//, else why a kept one doesn't fit, by name, for the log.
func (a *attempt) takeSession(wt *Worktree, conv []agent.Envelope) (*KeptSession, string) {
	if wt == nil {
		return nil, ""
	}
	keeper, ok := wt.ws.(SessionKeeper)
	if !ok {
		return nil, ""
	}
	kept, err := keeper.TakeSession()
	if err != nil {
		a.log.Warn("take the folder's kept session; the turn starts a new one and keeps none", "err", err)
	}
	if !a.r.cfg.keepsSessions(a.lease) || !continuing(a.r.engineMap()[a.lease.Engine]) || a.r.history == nil || a.lease.Mode != agent.PhasePlan && a.lease.Mode != agent.PhaseBuild {
		return nil, ""
	}
	var journal []string
	if !a.resumed { // a resumed attempt goes on in its own session, which its first start recorded
		a.told, a.why = true, map[string]bool{}
		var ref string
		if kept != nil && kept.Task == a.lease.Task {
			ref = kept.Turn
		}
		journal = a.r.history.Unfit(conv, a.lease.Mode, ref, a.lease.Turn)
		a.addWhy(journal...)
	}
	if err != nil {
		a.addWhy("state")
		return nil, "state"
	}
	a.keeper = keeper
	if a.resumed {
		return nil, ""
	}
	if kept == nil {
		if len(a.why) == 0 && keeper.Made() {
			a.addWhy("folder")
		}
		return nil, ""
	}
	var why []string
	if kept.Engine != a.lease.Engine {
		why = append(why, "engine")
		a.addWhy("engine")
	}
	if kept.ModelServer != modelServerOf(a.lease) {
		why = append(why, "model_server")
		a.addWhy("model_server")
	}
	if kept.Task != a.lease.Task {
		why = append(why, "task")
		a.addWhy("other_task")
	}
	if len(why) == 0 && len(journal) > 0 {
		why = append(why, "conversation")
	}
	if len(why) > 0 {
		return nil, strings.Join(why, ",")
	}
	return kept, ""
}

func (a *attempt) addWhy(codes ...string) {
	if a.why == nil { // an attempt that records none
		return
	}
	for _, code := range codes {
		a.why[code] = true
	}
}

// sessionItem is how the attempt's session started, for the record of a turn's session: first alone, and none when
// no other code says why a new one did.
func (a *attempt) sessionItem(continued bool) agent.ContextItem {
	if continued {
		return agent.ContextItem{Kind: agent.ContextSession, Reason: agent.SessionContinued}
	}
	why := slices.DeleteFunc(slices.Clone(agent.SessionReasons), func(code string) bool { return !a.why[code] })
	switch {
	case a.why["first"]:
		why = []string{"first"}
	case len(why) == 0:
		why = []string{"none"}
	}
	return agent.ContextItem{Kind: agent.ContextSession, Reason: agent.SessionNew, Why: why}
}

// adapterReasons are the record's codes for the names an engine's NoContinue gives the log.
func adapterReasons(names []string) []string {
	codes := make([]string, 0, len(names))
	for _, name := range names {
		switch {
		case name == "rules.instructions":
			codes = append(codes, "instructions")
		case strings.HasPrefix(name, "rules."), name == "tools":
			codes = append(codes, "rules")
		case strings.HasPrefix(name, "block."):
			codes = append(codes, "references")
		case name == "pause" || name == "compacted":
			codes = append(codes, name)
		case name == "conversation": // the journal's, which the attempt named before
		default: // state, cost, or a name the host doesn't know
			codes = append(codes, "state")
		}
	}
	return codes
}

// keepSession keeps the turn's session with its folder as the turn completes, for the folder's next turn to continue.
func (a *attempt) keepSession(done agent.TurnCompleted) {
	a.mu.Lock()
	state := slices.Clone(a.engine)
	a.mu.Unlock()
	if a.keeper == nil || len(state) == 0 {
		return
	}
	kept := &KeptSession{Engine: a.lease.Engine, ModelServer: modelServerOf(a.lease), Task: a.lease.Task, Turn: a.lease.Turn, State: state}
	if done.Claims != nil {
		kept.Version = done.Claims.EngineVersion
	}
	if err := a.keeper.KeepSession(kept); err != nil {
		a.log.Warn("keep the turn's session; the folder's next turn starts a new one", "err", err)
	}
}

// modelServerOf names the model server the lease's turn runs on, "" for the engine's own.
func modelServerOf(l *agent.Lease) string {
	if l.ModelServer == nil {
		return ""
	}
	return l.ModelServer.Source + " " + l.ModelServer.Name + " " + l.ModelServer.URL
}

// engineExitGrace is how long an engine that ended mid-turn waits for the runner's own stop before the turn fails.
var engineExitGrace = 500 * time.Millisecond

// budgeted makes a node or pull request turn's tools refuse a call past limit, which ends the turn and stops its
// engine; the answer's tools, free, count for none, so a turn can always answer.
func (a *attempt) budgeted(tools []Tool, limit int, free ...string) []Tool {
	var calls atomic.Int64
	for i, t := range tools {
		call := t.Call
		tools[i].Call = func(ctx context.Context, input json.Value) (string, error) {
			if a.turnSpent() || !slices.Contains(free, t.Name) && calls.Add(1) > int64(limit) {
				a.spend()
				return "", errTurnsSpent
			}
			return call(ctx, input)
		}
	}
	return tools
}

var errTurnsSpent = errors.New("the turn's tool calls are used up")

func (a *attempt) turnSpent() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spent
}

// spend ends a node or pull request turn whose tool calls ran out, once, and stops its engine.
func (a *attempt) spend() {
	a.mu.Lock()
	if a.spent {
		a.mu.Unlock()
		return
	}
	a.spent = true
	session := a.session
	a.mu.Unlock()
	a.endTurn(agent.KindTurnFailed, agent.TurnFailed{Reason: "turns_spent"})
	if session != nil {
		a.wg.Go(func() { // the engine's output is read on while it stops
			if err := session.Stop(); err != nil {
				a.log.Error("stop the engine", "err", err)
			}
		})
	}
}

// driveFetch is docs_fetch's call when the server streams Drive files and the host's sandbox can put them beside a
// workspace, nil otherwise.
func (a *attempt) driveFetch() func(ctx context.Context, task int64, path string) (string, *agent.DriveFileMeta, error) {
	if _, ok := a.r.sandbox.(DriveFetcher); !ok || !a.lease.DocsFetch {
		return nil
	}
	return func(ctx context.Context, task int64, path string) (string, *agent.DriveFileMeta, error) {
		return a.r.FetchDriveFile(ctx, a.lease.Attempt, a.lease.Gen, task, path)
	}
}

// cardCalls ask the server for the runner tools' cards, when it makes them, and send what the cards pinned.
func (a *attempt) cardCalls() cardCalls {
	c := cardCalls{send: func(ctx context.Context, req agent.LeaseRequest, size int64, body io.Reader, out any) error {
		return a.r.client.SendCard(ctx, a.lease.Attempt, a.lease.Gen, req, size, body, out)
	}}
	if a.lease.ToolCards {
		c.ask = func(ctx context.Context, ask agent.ToolCardAsk) (*agent.ToolCard, error) {
			return a.r.client.ToolCard(ctx, a.lease.Attempt, a.lease.Gen, ask)
		}
	}
	return c
}

// artifactCalls are publish_artifact's and the Drive write tools' calls: by path only when the host's sandbox reads
// files as the person.
func (a *attempt) artifactCalls() artifactCalls {
	c := artifactCalls{cardCalls: a.cardCalls()}
	if reader, ok := a.r.sandbox.(ArtifactReader); ok && a.lease.ArtifactMaxSize > 0 {
		c.read = func(ctx context.Context, path string, send func(size int64, body io.Reader) error) error {
			return reader.ReadArtifact(ctx, a.lease, path, a.lease.ArtifactMaxSize, send)
		}
	}
	return c
}

// appCalls are the app tools' calls, when the host's sandbox runs the task's app.
func (a *attempt) appCalls() appCalls {
	c := appCalls{
		cardCalls: a.cardCalls(), lease: a.lease,
		report: func(ctx context.Context, run string, rep agent.AppReport) (*agent.AppReportAnswer, error) {
			return a.r.client.ReportApp(ctx, a.lease.Attempt, a.lease.Gen, run, rep)
		},
		status: func(ctx context.Context) (*agent.AppStatusAnswer, error) {
			return a.r.client.AppStatus(ctx, a.lease.Attempt, a.lease.Gen)
		},
		redact: func(text string) string {
			a.mu.Lock()
			san := a.san
			a.mu.Unlock()
			return san.String(text)
		},
	}
	if apps, ok := a.r.sandbox.(TaskApps); ok && a.r.apps() != nil {
		c.apps = apps
	}
	return c
}

// pipelineCalls answer the pipeline tools through the lease.
func (a *attempt) pipelineCalls() pipelineCalls {
	return pipelineCalls{
		cardCalls: a.cardCalls(),
		list: func(ctx context.Context) (*agent.PipelineList, error) {
			return a.r.client.Pipelines(ctx, a.lease.Attempt, a.lease.Gen)
		},
		read: func(ctx context.Context, id int64) (*agent.Pipeline, error) {
			return a.r.client.Pipeline(ctx, a.lease.Attempt, a.lease.Gen, id)
		},
		runs: func(ctx context.Context, id int64, limit int) (*agent.PipelineRunList, error) {
			return a.r.client.PipelineRuns(ctx, a.lease.Attempt, a.lease.Gen, id, limit)
		},
		run: func(ctx context.Context, runID int64) (*agent.PipelineRunDetail, error) {
			return a.r.client.PipelineRun(ctx, a.lease.Attempt, a.lease.Gen, runID)
		},
	}
}

func (a *attempt) pipelineActionCalls() pipelineActionCalls {
	return pipelineActionCalls{
		cardCalls: a.cardCalls(),
		readTest: func(ctx context.Context, id int64) (*agent.NodeTest, error) {
			return a.r.client.NodeTest(ctx, a.lease.Attempt, a.lease.Gen, id)
		},
	}
}

// fleetCalls answer the runner template tools through the lease.
func (a *attempt) fleetCalls() fleetCalls {
	return fleetCalls{
		cardCalls: a.cardCalls(),
		list: func(ctx context.Context, template string, draft bool) (*agent.RunnerFleet, error) {
			return a.r.client.RunnerTemplates(ctx, a.lease.Attempt, a.lease.Gen, template, draft)
		},
		draft: func(ctx context.Context, in *agent.RunnerDraftWrite) (*agent.RunnerDraft, error) {
			return a.r.client.WriteRunnerDraft(ctx, a.lease.Attempt, a.lease.Gen, in)
		},
	}
}

// noWorkspace reports whether the turn runs with no workspace: a prompt node's, which keeps no engine session either,
// so a later attempt starts the call over.
func (a *attempt) noWorkspace() bool {
	return a.lease.Mode == agent.PhaseNode && a.lease.Node != nil && a.lease.Node.NoWorkspace
}

// prepareFailed ends an attempt whose workspace couldn't be prepared. An abandoned one ends without turn.failed: its
// lease runs out, and the turn's next attempt starts in a new folder.
func (a *attempt) prepareFailed(err error) {
	reason, retryable := "workspace_failed", true
	var blocker agent.BlockerCode
	refused, isRefused := errors.AsType[*RefusedError](err)
	switch {
	case isRefused:
		reason, retryable = refused.Reason, false
	case errors.Is(err, ErrWorkspaceAbandoned):
		a.log.Warn("the lease will run out, and the turn's next attempt starts in a new folder", "err", err)
		return
	case errors.Is(err, ErrWorkspaceBlocked):
		reason, retryable = agent.FailWorkspaceBlocked, false
		if b, ok := errors.AsType[*BlockedError](err); ok {
			blocker = b.Code
		}
	case errors.Is(err, ErrWorkspaceBusy):
		reason, retryable = "workspace_busy", false
	case errors.Is(err, ErrWorkspaceSaving):
		reason = "workspace_saving" // retryable: the person tries again once the save is done
	case errors.Is(err, ErrWorkspaceHeld):
		reason = "workspace_held"
	}
	a.log.Error("prepare the workspace", "err", err)
	a.queueEvent(agent.KindTurnFailed, agent.TurnFailed{Reason: reason, Retryable: retryable, Blocker: blocker})
	a.drain()
}

// reviewGrant is the review the server granted the turn, if any.
func (a *attempt) reviewGrant() *agent.MemoryReview {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.review
}

// setHeadline keeps the agent's latest headline for the turn's end.
func (a *attempt) setHeadline(headline string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.headline != headline {
		a.headline = headline
		a.saveSpool()
	}
}

// setSteps keeps the agent's latest steps for the plan revisions after it and the turn's end.
func (a *attempt) setSteps(steps []agent.Step) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.steps = steps
	a.saveSpool()
}

// setPublish keeps the agent's latest answer_push for the turn's end.
func (a *attempt) setPublish(answer agent.PublishAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.publish = &answer
	a.saveSpool()
}

// setTitle keeps the title the agent gave the task for the turn's end.
func (a *attempt) setTitle(title string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.title != title {
		a.title = title
		a.saveSpool()
	}
}

// mayRetitle reports whether the task is still named from its instruction: created so, and renamed by no one yet.
func mayRetitle(conversation []agent.Envelope) bool {
	auto := false
	for _, e := range conversation {
		switch e.Kind {
		case agent.KindTaskCreated:
			var d agent.TaskCreated
			auto = json.Unmarshal(e.Data, &d) == nil && d.AutoTitle
		case agent.KindTurnCompleted:
			var d agent.TurnCompleted
			if json.Unmarshal(e.Data, &d) == nil && agent.ShortTitle(d.Title) != "" { // as the projection takes it
				auto = false
			}
		case agent.KindTaskRenamed:
			auto = false
		}
	}
	return auto
}

// askClose keeps the agent's request to close the task when the turn ends.
func (a *attempt) askClose() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.close {
		a.close = true
		a.saveSpool()
	}
}

// withContext puts the latest context window the engine reported into a turn's end that has none. The caller holds
// a.mu.
func (a *attempt) withContext(data any) any {
	if a.context == nil {
		return data
	}
	switch d := data.(type) {
	case agent.TurnFailed:
		if d.ContextWindow == nil {
			d.ContextWindow = a.context
		}
		return d
	case agent.TurnCompleted:
		if d.Claims == nil {
			d.Claims = &agent.RunnerClaims{}
		}
		if d.Claims.ContextWindow == nil {
			claims := *d.Claims
			claims.ContextWindow = a.context
			d.Claims = &claims
		}
		return d
	}
	return data
}

// drain waits until the server has every queued event, and reports false when the attempt ended first.
func (a *attempt) drain() bool {
	for {
		a.mu.Lock()
		left := len(a.pending) + len(a.deltas)
		a.mu.Unlock()
		if left == 0 {
			return true
		}
		signal(a.wake)
		select {
		case <-a.ctx.Done():
			return false
		case <-time.After(sendEvery):
		}
	}
}

// stop ends the attempt. drop discards what the server hasn't acknowledged, for a fence or a refusal that can't change;
// otherwise it stays spooled for the next start.
func (a *attempt) stop(why string, drop bool) {
	a.mu.Lock()
	if drop { // also after another stop: a fence or refusal that comes later still drops
		a.pending, a.deltas, a.dropped = nil, nil, true
	}
	a.ownStop = a.ownStop || a.parent.Err() == nil // a call failing on the runner's own stop isn't a reason of the attempt's
	a.mu.Unlock()
	a.stopOnce.Do(func() {
		a.log.Info("stopping the attempt", "why", why)
		a.cancel()
	})
}

// failed ends the attempt on a call's error: a fence or a refusal drops the unacknowledged events, and a network
// error or a busy server keeps them.
func (a *attempt) failed(err error, what string) {
	switch {
	case IsFenced(err):
		a.stop("the lease ended", true)
	case permanent(err):
		a.log.Error(what, "err", err)
		a.stop(what+" was refused", true)
	default:
		if a.ctx.Err() == nil {
			a.log.Warn(what, "err", err)
		}
		a.stop(what+" failed", false)
	}
}

func permanent(err error) bool {
	e, ok := errors.AsType[*APIError](err)
	return ok && e.Status < 500 && e.Status != http.StatusTooManyRequests
}

// attachments fetches the files the turn's message sent, for the engine; one it can't fetch goes by name only. Where
// the sandbox keeps files beside the workspace, it also keeps those and the task's earlier ones there, within one time
// budget so a slow server can't hold the turn up for long.
func (a *attempt) attachments(conv []agent.Envelope) []Attachment {
	ctx, cancel := context.WithTimeout(a.ctx, keepAttachmentsTimeout)
	defer cancel()
	refs := turnAttachments(conv)
	atts := make([]Attachment, 0, len(refs))
	images := 0
	for _, ref := range refs {
		data, whole, path := a.keepAttachment(ctx, ref)
		var err error
		if path == "" {
			data, whole, err = a.r.client.Attachment(a.ctx, a.lease.Attempt, a.lease.Gen, ref.ID, maxAttachmentImage)
			if err != nil && !permanent(err) && a.ctx.Err() == nil {
				data, whole, err = a.r.client.Attachment(a.ctx, a.lease.Attempt, a.lease.Gen, ref.ID, maxAttachmentImage) // once more
			}
			if err != nil {
				a.log.Warn("fetch an attachment; the engine gets its name only", "err", err)
			}
		}
		att := newAttachment(ref.Name, data, whole && err == nil)
		att.Path = path
		if att.MediaType != "" {
			if images+len(att.Data) > maxAttachmentImages {
				att = Attachment{Name: ref.Name, Path: path}
			}
			images += len(att.Data)
		}
		atts = append(atts, att)
	}
	for _, ref := range earlierAttachments(conv, refs) { // a build turn's workspace isn't its plan's
		if ref.Size > maxKeptEarlier {
			continue
		}
		if _, _, path := a.keepAttachment(ctx, ref); path != "" {
			atts = append(atts, Attachment{Name: ref.Name, Path: path, Earlier: true})
		}
	}
	return atts
}

// keepAttachment puts the whole of a file one of the task's messages sent into the Drive folder beside the
// workspace, so the agent can use the file itself, answering its first bytes for the engine and where it is; "" when
// the sandbox keeps no files there or the fetch failed.
func (a *attempt) keepAttachment(ctx context.Context, ref agent.AttachmentRef) ([]byte, bool, string) {
	fetcher, ok := a.r.sandbox.(DriveFetcher)
	if !ok || a.noWorkspace() || ctx.Err() != nil {
		return nil, false, ""
	}
	var head headWriter
	path, _, err := fetcher.FetchDriveFile(ctx, a.lease, func(w io.Writer) (*agent.DriveFileMeta, error) {
		if d, ok := w.(SizeDeclared); ok {
			if err := d.Declared(ref.Size); err != nil {
				return nil, err
			}
		}
		head = headWriter{}
		sum, err := a.r.client.FetchAttachment(ctx, a.lease.Attempt, a.lease.Gen, ref.ID, ref.Size, io.MultiWriter(w, &head))
		if err != nil {
			return nil, err
		}
		return &agent.DriveFileMeta{Path: "attachments/" + ref.ID + "/" + attachmentFileName(ref.Name), Size: ref.Size, SHA256: sum}, nil
	})
	if err != nil {
		a.log.Warn("keep an attachment beside the workspace; the agent gets no file of it", "err", err)
		return nil, false, ""
	}
	return head.b, len(head.b) <= maxAttachmentImage, path
}

// conversationPages reads the conversation the attempt starts from; public reads it as the journal keeps it.
func (a *attempt) conversationPages(public bool) ([]agent.Envelope, error) {
	var events []agent.Envelope
	for after := int64(0); ; {
		page, err := a.r.client.Conversation(a.ctx, a.lease.Attempt, a.lease.Gen, after, public)
		if err != nil {
			return nil, err
		}
		events = append(events, page.Events...)
		if after = page.Next; after == 0 {
			return events, nil
		}
	}
}

// saveSpool writes the attempt's spool. The caller holds a.mu.
func (a *attempt) saveSpool() {
	if err := a.writeSpool(a.reserved); err != nil {
		a.log.Error("spool", "err", err)
	}
}

// writeSpool writes the spool with the given reservation. A recovered uncertain command stays in it until another is
// handed over, which can only follow once the uncertain one is behind the cursor, so a second restart still won't
// hand it over again. The caller holds a.mu.
func (a *attempt) writeSpool(reserved int64) error {
	done := slices.Sorted(maps.Keys(a.done))
	return a.r.spool.save(&spoolFile{Lease: *a.lease, Events: a.pending, NextOffset: reserved, Ack: a.ack, Done: done, Delivering: cmp.Or(a.delivering, a.uncertain), EngineState: a.engine, Close: a.close, Title: a.title, Headline: a.headline, Steps: a.steps, Publish: a.publish, TasksRecorded: a.tasksRecorded, IssuesRecorded: a.issuesRecorded, Held: a.held, Save: a.save})
}

// lookupsRecordedMax bounds an attempt's context.loaded for lookups, so a model paging one event at a time can't flood
// the journal.
const lookupsRecordedMax = 100

// recordLookup queues a context.loaded for a lookup the agent asked for, when the server takes task items.
func (a *attempt) recordLookup(item agent.ContextItem) {
	if !a.lease.TaskReferences {
		return
	}
	a.mu.Lock()
	a.lookupsRecorded++
	n := a.lookupsRecorded
	a.mu.Unlock()
	if n <= lookupsRecordedMax {
		item.Confirmed = true
		a.queueEvent(agent.KindContextLoaded, agent.ContextLoaded{Items: []agent.ContextItem{item}})
	}
}

func (a *attempt) queueEvent(kind agent.Kind, data any) {
	a.queueIf(kind, data, false)
}

// queueBeforeEnd queues an event unless the turn's end is already queued, and reports whether it did.
func (a *attempt) queueBeforeEnd(kind agent.Kind, data any) bool {
	return a.queueIf(kind, data, true)
}

func (a *attempt) queueIf(kind agent.Kind, data any, beforeEnd bool) bool {
	return a.queueMarked(kind, data, beforeEnd, nil)
}

// queueMarked queues an event as queueIf does, running mark under the lock with it, so the spool that holds the event
// is the first to hold what mark records.
func (a *attempt) queueMarked(kind agent.Kind, data any, beforeEnd bool, mark func()) bool {
	a.mu.Lock()
	if a.ctx.Err() != nil || a.dropped || beforeEnd && (a.ended || a.spent) {
		a.mu.Unlock()
		return false
	}
	data, raw, err := a.encode(data)
	if r, ok := data.(agent.ApprovalRequested); ok && err == nil && r.Seal != "" && !sameCard(r, raw) {
		a.log.Warn("redaction changed a card the server made; it goes unsealed and approves nothing", "tool", r.Tool)
		a.asks.hidden(r.RequestID)
		r.Pin, r.Seal, r.Edit = "", "", ""
		if raw, err = json.Marshal(r); err == nil {
			raw, _, err = a.san.SanitizeData(raw, true)
		}
	}
	if err != nil {
		a.mu.Unlock()
		a.log.Error("an engine event could not be encoded", "kind", kind, "err", err)
		return false
	}
	a.pending = append(a.pending, agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: a.lease.Turn, Data: raw})
	a.ended = a.ended || kind == agent.KindTurnCompleted || kind == agent.KindTurnFailed
	a.waiting = kind == agent.KindApprovalRequested || a.waiting && kind != agent.KindApprovalVoided
	if mark != nil {
		mark()
	}
	a.saveSpool()
	a.mu.Unlock()
	signal(a.wake)
	if kind == agent.KindApprovalRequested {
		signal(a.waited)
	}
	return true
}

// encode gives an event's data with what rides on it, and its sanitized JSON. The caller holds a.mu.
func (a *attempt) encode(data any) (any, json.Value, error) {
	data = a.withCalls(a.withContext(data))
	a.refreshSanitizer()
	raw, err := json.Marshal(data)
	if err == nil {
		raw, _, err = a.san.SanitizeData(raw, true)
	}
	return data, raw, err
}

// withCalls adds what the agent's runner tools kept to the event they ride on: close_task, set_title, set_headline and
// set_steps to the turn's end, set_steps to each plan revision after it. The caller holds a.mu.
func (a *attempt) withCalls(data any) any {
	switch d := data.(type) {
	case agent.TurnCompleted:
		if a.close || a.title != "" || a.headline != "" || a.steps != nil || a.publish != nil {
			d.Close, d.Title, d.Headline, d.Steps, d.Publish = a.close, a.title, a.headline, a.steps, a.publish
		}
		return d
	case agent.PlanRevised:
		if a.steps != nil {
			d.Steps = a.steps
		}
		return d
	}
	return data
}

// sameCard reports whether redaction left a card's words and content as the server sealed them.
func sameCard(r agent.ApprovalRequested, redacted json.Value) bool {
	var got agent.ApprovalRequested
	if json.Unmarshal(redacted, &got) != nil || got.Summary != r.Summary || got.Edit != r.Edit {
		return false
	}
	canon := func(c *agent.PermissionCard) string { // its body is raw JSON, so key order alone isn't a change
		b, _ := json.Marshal(c)
		b, _ = agent.CanonicalJSON(b)
		return string(b)
	}
	return canon(r.Permission) == canon(got.Permission)
}

// queueDelta streams a text through its own sanitizer stream, which holds back what a secret could still start in,
// and flushes the stream's tail, scanned, when the text ends.
func (a *attempt) queueDelta(d *Delta) {
	key := deltaKey{d.Kind, d.CallID}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx.Err() != nil {
		return
	}
	a.refreshSanitizer()
	stream := a.streams[key]
	start := d.Start || stream == nil
	if start {
		if stream != nil {
			a.appendDelta(key, false, stream.Flush())
		}
		stream = a.san.Stream()
		a.streams[key] = stream
	}
	if text := stream.Write([]byte(d.Text)); len(text) > 0 || start {
		a.appendDelta(key, start, text)
	}
	if d.End {
		a.appendDelta(key, false, stream.Flush())
		delete(a.streams, key)
	}
	signal(a.wake)
}

// appendDelta queues a delta with the next offset, reserving offsets in the spool before any is sent, so a resumed
// attempt never reuses one the server has seen. The caller holds a.mu.
func (a *attempt) appendDelta(key deltaKey, start bool, text []byte) {
	if len(text) == 0 && !start {
		return
	}
	if a.offset >= a.reserved {
		// a block is used only once its reservation is on disk, so no offset the server sees is ever handed out again
		if err := a.writeSpool(a.offset + offsetBlock); err != nil {
			a.log.Error("live text dropped: delta offsets could not be reserved", "err", err)
			return
		}
		a.reserved = a.offset + offsetBlock
	}
	a.deltas = append(a.deltas, agent.RunnerDelta{Kind: key.kind, Turn: a.lease.Turn, Offset: a.offset, Start: start, CallID: key.callID, Text: string(text)})
	a.offset++
}

// flushStreams scans and queues the tails of texts the engine never ended, as when it stops mid-text. Rules that came
// since the last output end those texts without their tails instead.
func (a *attempt) flushStreams() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshSanitizer()
	for key, stream := range a.streams {
		a.appendDelta(key, false, stream.Flush())
		delete(a.streams, key)
	}
}

func (a *attempt) sendLoop() {
	tick := time.NewTicker(sendEvery)
	defer tick.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
		case <-a.wake:
		}
		a.send()
	}
}

// send sends the queued deltas, which are live-only and dropped on failure, then a batch of the queued events, which
// stay queued until acknowledged.
func (a *attempt) send() {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	a.mu.Lock()
	deltas := a.deltas
	a.deltas = nil
	var report *agent.ContextWindow
	if a.lease.ContextReports && a.contextDue && time.Since(a.contextSent) >= contextEvery {
		report, a.contextDue, a.contextSent = a.context, false, time.Now()
	}
	a.mu.Unlock()
	if report != nil && len(deltas) == 0 {
		if err := a.r.client.Deltas(a.ctx, a.lease.Attempt, &agent.DeltaBatch{Gen: a.lease.Gen, Context: report}); IsFenced(err) {
			a.stop("the lease ended", true)
			return
		} else if err != nil && a.ctx.Err() == nil {
			a.log.Warn("live context dropped", "err", err)
		}
	}
	for len(deltas) > 0 {
		n := min(len(deltas), batchEvents+1) // deltas aren't journaled
		batch := &agent.DeltaBatch{Gen: a.lease.Gen, Deltas: deltas[:n], Context: report}
		report = nil
		if err := a.r.client.Deltas(a.ctx, a.lease.Attempt, batch); err != nil {
			if IsFenced(err) {
				a.stop("the lease ended", true)
				return
			}
			if a.ctx.Err() == nil {
				a.log.Warn("live text dropped", "err", err)
			}
			break
		}
		deltas = deltas[n:]
	}

	a.mu.Lock()
	var batch []agent.RunnerEvent
	size := 0
	for _, e := range a.pending {
		if len(batch) == batchEvents || len(batch) > 0 && size+len(e.Data) > batchBytes {
			break
		}
		batch = append(batch, e)
		size += len(e.Data)
	}
	a.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	acks, err := a.r.client.Events(a.ctx, a.lease.Attempt, &agent.EventBatch{Gen: a.lease.Gen, Events: batch})
	if err != nil {
		if IsFenced(err) || permanent(err) {
			a.failed(err, "send events")
		} else if a.ctx.Err() == nil {
			a.log.Warn("send events, will retry", "err", err)
		}
		return
	}
	acked := map[string]bool{}
	for _, ack := range acks.Acks {
		acked[ack.ID] = true
	}
	a.mu.Lock()
	if acks.Review != nil {
		a.review = acks.Review
	}
	kept := a.pending[:0]
	for _, e := range a.pending {
		if !acked[e.ID] {
			kept = append(kept, e)
		}
	}
	a.pending = kept
	a.saveSpool()
	a.mu.Unlock()
}

func (a *attempt) deadline() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.renewedAt.Add(leaseTTL - renewMargin)
}

// watchdog ends the attempt once the lease could run out unconfirmed, by the runner's own clock, wherever the attempt
// is: reading the conversation, starting the engine, carrying out a command or sending.
func (a *attempt) watchdog() {
	for {
		wait := time.Until(a.deadline())
		if wait <= 0 {
			a.stop("the lease could not be renewed in time", false)
			return
		}
		select {
		case <-a.ctx.Done():
			return
		case <-a.renewed:
		case <-time.After(wait):
		}
	}
}

// renewLoop renews the lease every RenewEvery, every second while an approval waits, and queues what renewals bring.
// It never waits on the engine.
func (a *attempt) renewLoop() {
	for {
		a.mu.Lock()
		every, ack := RenewEvery, a.ack
		if a.waiting {
			every = approvalRenew
		}
		a.mu.Unlock()
		select {
		case <-a.ctx.Done():
			return
		case <-a.waited:
			continue // pick up the faster pace
		case <-time.After(every):
		}
		sent := time.Now()
		ctx, cancel := context.WithDeadline(a.ctx, a.deadline())
		resp, err := a.r.client.Renew(ctx, a.lease.Attempt, &agent.RenewRequest{Gen: a.lease.Gen, Ack: ack})
		cancel()
		if IsFenced(err) {
			a.stop("the lease ended", true)
			return
		}
		if err != nil {
			if a.ctx.Err() == nil {
				a.log.Warn("renew", "err", err)
			}
			continue
		}
		a.mu.Lock()
		a.renewedAt = sent
		a.queue = append(a.queue, resp)
		a.contextDue = a.context != nil // again with each renewal, for a page that opened since
		a.mu.Unlock()
		signal(a.renewed)
		signal(a.commands)
	}
}

// commandLoop carries out the commands renewals bring, in order and each once. A command is acknowledged, through the
// next renewal's ack, only after it was carried out; one the engine fails ends the attempt, so a lost answer never
// leaves the engine waiting.
func (a *attempt) commandLoop() {
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.commands:
		}
		for {
			a.mu.Lock()
			if len(a.queue) == 0 || a.session == nil {
				a.mu.Unlock()
				break
			}
			resp, session := a.queue[0], a.session
			a.queue = a.queue[1:]
			a.mu.Unlock()
			for _, cmd := range resp.Commands {
				a.mu.Lock()
				seen, uncertain := a.done[cmd.ID], cmd.ID == a.uncertain
				a.mu.Unlock()
				if seen {
					continue
				}
				if uncertain {
					a.stop("a command may have reached the engine before the restart; the lease will run out and the next attempt carries on", false)
					return
				}
				// recorded first, so a restart knows the engine may have it
				a.mu.Lock()
				a.delivering, a.uncertain = cmd.ID, ""
				err := a.writeSpool(a.reserved)
				a.mu.Unlock()
				if err != nil {
					a.log.Error("record a command", "err", err)
					a.stop("a command could not be recorded", false)
					return
				}
				switch cmd.Op {
				case agent.CommandAnswer:
					err = session.Answer(a.ctx, cmd.RequestID, cmd.Decision)
				case agent.CommandInterrupt:
					a.asks.drop() // before the engine stops, so a call racing the interrupt is refused
					err = session.Interrupt(a.ctx)
				case agent.CommandRepoRemoved:
					if err := a.leftTask(a.worktree(), cmd.RepoID, cmd.Seq); err != nil { // the server refuses its pushes either way
						a.log.Warn("stop pushing to a repo that left the task", "repo", cmd.RepoID, "err", err)
					}
				default:
					a.log.Warn("a command this runner doesn't know", "op", cmd.Op)
				}
				if err != nil {
					if a.ctx.Err() == nil {
						a.log.Error("carry out a command", "op", cmd.Op, "err", err)
					}
					a.stop("the engine could not carry out "+string(cmd.Op), false)
					return
				}
				a.mu.Lock()
				a.done[cmd.ID], a.delivering = true, ""
				if cmd.Op == agent.CommandAnswer {
					a.waiting = false
				}
				a.mu.Unlock()
			}
			a.mu.Lock()
			a.ack = max(a.ack, resp.Cursor)
			a.saveSpool()
			a.mu.Unlock()
		}
	}
}
