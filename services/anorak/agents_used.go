// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"

	"xorm.io/builder"
)

// The roles an agent had in a task, in the order answers list them.
const (
	RoleCoding   = "coding"
	RoleReviewer = "reviewer"
	RoleNode     = "node"
)

const (
	// SubAgentsFirstPage is how many of the main agent's finished sub-agents the task's state gives
	SubAgentsFirstPage = 20
	// MaxSubAgentsPage bounds a page of them
	MaxSubAgentsPage = 50
	// MaxSubAgentEvents bounds a page of one sub-agent's events
	MaxSubAgentEvents = 200
)

var errNoSuchSubAgent = agentErr(http.StatusNotFound, "not_found", "no sub-agent of the task started at that seq")

// UsedAgent is an agent that ran turns of a task, by its latest turn's copy. LastActive is a Unix time.
type UsedAgent struct {
	Copy       agent.Copy // without its instructions
	Roles      []string
	Turns      int
	Worked     int64
	LastActive int64
	Running    bool
	Reviews    int
	Answer     *agent.ReviewCompleted // its latest review's answer
}

// SubAgentNode is a sub-agent with the ones it started, under the number and agent of its turn.
type SubAgentNode struct {
	Row       *anorak_model.AgentSubAgent
	Turn      int
	TurnMode  agent.Phase
	TurnAgent agent.Copy // without its instructions
	Children  []*SubAgentNode
}

// AgentsUsed is who worked on a task: its agents, and its sub-agents as Running and a page of Previous.
type AgentsUsed struct {
	Agents        []*UsedAgent
	Live          container.Set[int64] // the agents among them that still exist
	Running       []*SubAgentNode
	Previous      []*SubAgentNode
	PreviousTotal int64
	Total         int64
}

// TaskAgentsUsed reads who worked on the task, with page (from 1) of the main agent's finished sub-agents at limit a
// page. now is a Unix time, the end of a running turn.
func TaskAgentsUsed(ctx context.Context, task *anorak_model.AgentTask, page, limit int, now int64) (*AgentsUsed, error) {
	var turns []*anorak_model.AgentTurn
	if err := db.GetEngine(ctx).Where("task_id = ?", task.ID).Cols("id", "task_id", "turn_id", "mode", "identity", "seq", "started_unix", "ended_unix", "waits", "answer", "fix").
		OrderBy("seq").Find(&turns); err != nil {
		return nil, err
	}
	used := &AgentsUsed{Agents: usedAgents(turns, task.Reviewers, now)}
	ids := container.Set[int64]{}
	for _, a := range used.Agents {
		if a.Copy.ID != 0 {
			ids.Add(a.Copy.ID)
		}
	}
	for _, t := range turns {
		if c := turnCopy(t); c.ID != 0 {
			ids.Add(c.ID)
		}
	}
	var err error
	if used.Live, err = liveAgentIDs(ctx, ids); err != nil {
		return nil, err
	}
	if err := subAgentLists(ctx, task, turns, used, page, limit); err != nil {
		return nil, err
	}
	return used, nil
}

// turnCopy is the agent a turn ran as: its copy, or for a turn from before agents a one-off pick of what it ran on.
func turnCopy(t *anorak_model.AgentTurn) agent.Copy {
	if t.Identity.Agent != nil {
		return t.Identity.Agent.Named()
	}
	id := t.Identity
	return agent.Copy{AIModel: agent.AIModel{Engine: id.Engine, Model: id.ModelRequested, Effort: id.EffortRequested, Server: id.ModelServer, ServerSource: id.ModelServerSource}}
}

// agentKey tells the task's agents apart: by ID, and a one-off pick by everything it runs on.
func agentKey(c agent.Copy) string {
	if c.ID != 0 {
		return fmt.Sprintf("id:%d", c.ID)
	}
	return fmt.Sprintf("pick:%q %q %q %q %q", c.Engine, c.Model, c.Effort, c.Server, c.ServerSource)
}

// usedAgents are the agents that ran the turns, given in seq order: coding agents by first turn, then reviewers in
// the task's order, the others after them by first turn, then a node's.
func usedAgents(turns []*anorak_model.AgentTurn, reviewers []agent.Copy, now int64) []*UsedAgent {
	type entry struct {
		UsedAgent
		first                  int64
		coding, reviewer, node bool
	}
	byKey := map[string]*entry{}
	var all []*entry
	for _, t := range turns {
		c := turnCopy(t)
		e := byKey[agentKey(c)]
		if e == nil {
			e = &entry{first: t.Seq}
			byKey[agentKey(c)] = e
			all = append(all, e)
		}
		e.Copy = c
		e.Turns++
		e.Worked += TurnSeconds(t, now)
		switch t.Mode {
		case agent.PhaseReview:
			e.reviewer = true
			if t.Answer != nil {
				e.Reviews++
				e.Answer = t.Answer
			}
		case agent.PhaseNode:
			e.node = true
		default:
			e.coding = true
		}
		if t.StartedUnix > 0 && t.EndedUnix == 0 {
			e.Running = true
		}
		e.LastActive = max(e.LastActive, cmp.Or(t.EndedUnix, t.StartedUnix))
	}
	reviewerAt := func(e *entry) int {
		for i, r := range reviewers {
			if agentKey(r) == agentKey(e.Copy) {
				return i
			}
		}
		return len(reviewers)
	}
	group := func(e *entry) int {
		switch {
		case e.coding:
			return 0
		case e.reviewer:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(all, func(a, b *entry) int {
		if c := cmp.Compare(group(a), group(b)); c != 0 {
			return c
		}
		if group(a) == 1 {
			if c := cmp.Compare(reviewerAt(a), reviewerAt(b)); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.first, b.first)
	})
	out := make([]*UsedAgent, 0, len(all))
	for _, e := range all {
		for _, r := range []struct {
			on   bool
			name string
		}{{e.coding, RoleCoding}, {e.reviewer, RoleReviewer}, {e.node, RoleNode}} {
			if r.on {
				e.Roles = append(e.Roles, r.name)
			}
		}
		if e.Running {
			e.LastActive = now
		}
		out = append(out, &e.UsedAgent)
	}
	return out
}

// subAgentLists fills used's sub-agents: the running ones under their starters, and a page of the main agent's
// sub-agents that have a finished one under them (themselves included), with the finished ones under their starters.
// Only the rows shown are read, a level of the trees a query.
func subAgentLists(ctx context.Context, task *anorak_model.AgentTask, turns []*anorak_model.AgentTurn, used *AgentsUsed, page, limit int) error {
	numbers := make(map[string]int, len(turns))
	copies := make(map[string]agent.Copy, len(turns))
	modes := make(map[string]agent.Phase, len(turns))
	for i, t := range turns {
		numbers[t.TurnID], copies[t.TurnID], modes[t.TurnID] = i+1, turnCopy(t), t.Mode
	}
	node := func(row *anorak_model.AgentSubAgent) *SubAgentNode {
		return &SubAgentNode{Row: row, Turn: numbers[row.TurnID], TurnMode: modes[row.TurnID], TurnAgent: copies[row.TurnID]}
	}
	sess := func() db.Engine { return db.GetEngine(ctx) }
	var err error
	if used.Total, err = sess().Where("task_id = ?", task.ID).Count(new(anorak_model.AgentSubAgent)); err != nil || used.Total == 0 {
		return err
	}

	// running: the running rows and their starters
	var running []*anorak_model.AgentSubAgent
	if err := sess().Where("task_id = ? AND status = ?", task.ID, anorak_model.SubAgentRunning).Omit("open_steps").Find(&running); err != nil {
		return err
	}
	shown := map[int64]*anorak_model.AgentSubAgent{}
	for _, r := range running {
		shown[r.Seq] = r
	}
	for level := running; len(level) > 0; {
		var want []int64
		for _, r := range level {
			if r.ParentSeq != 0 && shown[r.ParentSeq] == nil {
				want = append(want, r.ParentSeq)
			}
		}
		if level = nil; len(want) > 0 {
			if err := sess().Where("task_id = ?", task.ID).In("seq", want).Omit("open_steps").Find(&level); err != nil {
				return err
			}
			for _, r := range level {
				shown[r.Seq] = r
			}
		}
	}
	used.Running = subAgentTrees(shown, node)

	// previous: the main agent's sub-agents with a finished one in their tree; a running one only shows a finished one
	// under it once it has one, which only the running trees can tell
	var runningTops []int64
	for _, top := range used.Running {
		if top.Row.Status == anorak_model.SubAgentRunning { // a finished top is a previous one anyway
			runningTops = append(runningTops, top.Row.Seq)
		}
	}
	busyTops, err := withFinishedBelow(ctx, task.ID, runningTops)
	if err != nil {
		return err
	}
	topCond := builder.Eq{"anorak_agent_sub_agent.task_id": task.ID, "anorak_agent_sub_agent.parent_seq": 0}.
		And(builder.Neq{"anorak_agent_sub_agent.status": anorak_model.SubAgentRunning}.Or(builder.In("anorak_agent_sub_agent.seq", busyTops)))
	if used.PreviousTotal, err = sess().Table("anorak_agent_sub_agent").Where(topCond).Count(); err != nil {
		return err
	}
	limit = min(max(limit, 1), MaxSubAgentsPage)
	page = max(page, 1)
	var tops []*anorak_model.AgentSubAgent
	if err := sess().Table("anorak_agent_sub_agent").Select("anorak_agent_sub_agent.*").
		Join("INNER", "anorak_agent_turn", "anorak_agent_turn.turn_id = anorak_agent_sub_agent.turn_id").Where(topCond).
		OrderBy("anorak_agent_turn.seq DESC, anorak_agent_sub_agent.seq ASC").Limit(limit, (page-1)*limit).Find(&tops); err != nil {
		return err
	}
	below := map[int64]*anorak_model.AgentSubAgent{}
	for _, r := range tops {
		below[r.Seq] = r
	}
	for level := tops; len(level) > 0; {
		seqs := make([]int64, 0, len(level))
		for _, r := range level {
			seqs = append(seqs, r.Seq)
		}
		level = nil
		if err := sess().Where("task_id = ?", task.ID).In("parent_seq", seqs).Omit("open_steps").Find(&level); err != nil {
			return err
		}
		for _, r := range level {
			below[r.Seq] = r
		}
	}
	trees := subAgentTrees(below, node)
	byTop := make(map[int64]*SubAgentNode, len(trees))
	for _, t := range trees {
		byTop[t.Row.Seq] = keepFinished(t)
	}
	for _, r := range tops { // in the page's order
		used.Previous = append(used.Previous, byTop[r.Seq])
	}
	return nil
}

// withFinishedBelow are those of the sub-agents that started one no longer running, at any depth: a query a level
// for all of them together.
func withFinishedBelow(ctx context.Context, taskID int64, seqs []int64) ([]int64, error) {
	top := make(map[int64]int64, len(seqs)) // a row's top among seqs
	level := make([]int64, 0, len(seqs))
	for _, seq := range seqs {
		top[seq] = seq
		level = append(level, seq)
	}
	found := container.Set[int64]{}
	for len(level) > 0 {
		var rows []*anorak_model.AgentSubAgent
		if err := db.GetEngine(ctx).Where("task_id = ?", taskID).In("parent_seq", level).Cols("seq", "parent_seq", "status").Find(&rows); err != nil {
			return nil, err
		}
		level = level[:0]
		for _, r := range rows {
			t := top[r.ParentSeq]
			if found.Contains(t) {
				continue
			}
			if r.Status != anorak_model.SubAgentRunning {
				found.Add(t)
				continue
			}
			top[r.Seq] = t
			level = append(level, r.Seq)
		}
	}
	out := found.Values()
	slices.Sort(out)
	return out, nil
}

// subAgentTrees puts the rows under their starters, each list by start; rows whose starter isn't among them are tops.
func subAgentTrees(rows map[int64]*anorak_model.AgentSubAgent, node func(*anorak_model.AgentSubAgent) *SubAgentNode) []*SubAgentNode {
	seqs := make([]int64, 0, len(rows))
	for seq := range rows {
		seqs = append(seqs, seq)
	}
	slices.Sort(seqs)
	nodes := make(map[int64]*SubAgentNode, len(rows))
	var tops []*SubAgentNode
	for _, seq := range seqs {
		n := node(rows[seq])
		nodes[seq] = n
		if p := nodes[n.Row.ParentSeq]; p != nil { // a starter's seq is always lower
			p.Children = append(p.Children, n)
		} else {
			tops = append(tops, n)
		}
	}
	return tops
}

// keepFinished leaves the finished sub-agents of a tree under their starters; the top always stays.
func keepFinished(n *SubAgentNode) *SubAgentNode {
	var kept []*SubAgentNode
	for _, c := range n.Children {
		if c = keepFinished(c); c.Row.Status != anorak_model.SubAgentRunning || len(c.Children) > 0 {
			kept = append(kept, c)
		}
	}
	n.Children = kept
	return n
}

// SubAgentView is one sub-agent: its tree, the events that started and ended it, and a page of its events.
type SubAgentView struct {
	Node   *SubAgentNode
	Live   container.Set[int64] // whether its turn's agent still exists
	Call   *agent.Envelope
	Result *agent.Envelope // nil until it has one
	Events []agent.Envelope
	Next   int64
}

// SubAgentOf reads the task's sub-agent started at seq and its events after seq after, at most MaxSubAgentEvents.
// Its events are found by their parent chain: one pass over its turn from its call on, matching results as the list's
// projection does (projectSubAgents), so a step's result that comes after the sub-agent's own is still its. The pass
// ends where the next turn starts: a task runs one lease at a time, a fenced attempt sends nothing more, an approval is
// answered only while it waits and voided when its lease ends, so nothing of a turn comes after that.
func SubAgentOf(ctx context.Context, repo *repo_model.Repository, index, seq, after int64) (*SubAgentView, error) {
	task, j, err := getAgentTask(ctx, repo, index)
	if err != nil {
		return nil, err
	}
	var row anorak_model.AgentSubAgent
	if has, err := db.GetEngine(ctx).Where("task_id = ? AND seq = ?", task.ID, seq).Get(&row); err != nil {
		return nil, err
	} else if !has || seq <= 0 {
		return nil, errNoSuchSubAgent
	}
	rows, err := anorak_model.AgentSubAgentsOfTurn(ctx, task.ID, row.TurnID)
	if err != nil {
		return nil, err
	}
	end := task.HeadSeq
	turn, has, err := anorak_model.GetAgentTurn(ctx, row.TurnID)
	if err != nil {
		return nil, err
	}
	var turnCopyOf agent.Copy
	var mode agent.Phase
	number := 0
	if has {
		turnCopyOf, mode = turnCopy(turn), turn.Mode
		var next anorak_model.AgentTurn
		if found, err := db.GetEngine(ctx).Where("task_id = ? AND seq > ?", task.ID, turn.Seq).OrderBy("seq").Cols("seq").Get(&next); err != nil {
			return nil, err
		} else if found {
			end = next.Seq - 1
		}
		n, err := db.GetEngine(ctx).Where("task_id = ? AND seq <= ?", task.ID, turn.Seq).Count(new(anorak_model.AgentTurn))
		if err != nil {
			return nil, err
		}
		number = int(n)
	}

	ids := container.Set[int64]{}
	if turnCopyOf.ID != 0 {
		ids.Add(turnCopyOf.ID)
	}
	live, err := liveAgentIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	w := newSubAgentWalk(rows, row.Seq)
	view := &SubAgentView{Live: live, Node: w.tree(func(r *anorak_model.AgentSubAgent) *SubAgentNode {
		return &SubAgentNode{Row: r, Turn: number, TurnMode: mode, TurnAgent: turnCopyOf}
	})}
	after = max(after, row.Seq-1)
	// from the turn's first sub-agent call, which no step under a sub-agent comes before, so results pair as the
	// projection pairs them also when a call ID was used again
	for cur := rows[0].Seq - 1; cur < end && len(view.Events) <= MaxSubAgentEvents; {
		events, _, err := listAgentEventsUntil(ctx, j, task, cur, end, maxAgentEventPage)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			break
		}
		for i := range events {
			e := &events[i]
			if !w.member(e) {
				continue
			}
			switch kept := *e; e.Seq {
			case row.Seq:
				view.Call = &kept
			case row.ResultSeq:
				view.Result = &kept
			}
			if e.Seq > after && len(view.Events) <= MaxSubAgentEvents {
				view.Events = append(view.Events, *e)
			}
		}
		cur = events[len(events)-1].Seq
	}
	if len(view.Events) > MaxSubAgentEvents {
		view.Events = view.Events[:MaxSubAgentEvents]
		view.Next = view.Events[MaxSubAgentEvents-1].Seq
	}
	if view.Call == nil {
		return nil, fmt.Errorf("sub-agent %d of task %d: its call isn't in the journal", seq, task.ID)
	}
	if row.ResultSeq > 0 && view.Result == nil { // the walk stopped before it
		events, _, err := listAgentEventsUntil(ctx, j, task, row.ResultSeq-1, row.ResultSeq, 1)
		if err != nil {
			return nil, err
		}
		if len(events) == 1 {
			view.Result = &events[0]
		}
	}
	return view, nil
}

// subAgentWalk tells which events of a turn, read in seq order from a sub-agent's call on, are the sub-agent's.
type subAgentWalk struct {
	seq      int64
	turn     string
	rows     []*anorak_model.AgentSubAgent // the turn's, by seq
	byCall   map[string]*anorak_model.AgentSubAgent
	ours     container.Set[int64]  // the sub-agent and those it started, at any depth, by seq
	results  container.Set[int64]  // their results' seqs
	open     map[string][]int64    // a step's call ID to the sub-agents it is open under, by seq
	latest   map[string]bool       // whether the turn's latest call with an ID was its
	requests container.Set[string] // the request IDs of its events' approvals
}

func newSubAgentWalk(rows []*anorak_model.AgentSubAgent, seq int64) *subAgentWalk {
	w := &subAgentWalk{
		seq: seq, rows: rows, byCall: map[string]*anorak_model.AgentSubAgent{}, ours: container.SetOf(seq),
		results: container.Set[int64]{}, open: map[string][]int64{}, latest: map[string]bool{}, requests: container.Set[string]{},
	}
	for _, r := range rows { // by seq, so a parent comes before the ones it started
		if _, has := w.byCall[r.CallID]; !has {
			w.byCall[r.CallID] = r
		}
		if r.Seq == seq {
			w.turn = r.TurnID
		}
		if w.ours.Contains(r.ParentSeq) {
			w.ours.Add(r.Seq)
		}
		if w.ours.Contains(r.Seq) && r.ResultSeq > 0 {
			w.results.Add(r.ResultSeq)
		}
	}
	return w
}

// tree is the sub-agent with those it started.
func (w *subAgentWalk) tree(node func(*anorak_model.AgentSubAgent) *SubAgentNode) *SubAgentNode {
	shown := map[int64]*anorak_model.AgentSubAgent{}
	for _, r := range w.rows {
		if w.ours.Contains(r.Seq) {
			shown[r.Seq] = r
		}
	}
	return subAgentTrees(shown, node)[0]
}

// parent is the sub-agent of the turn a parent call ID names, started before seq, as the projection resolves it.
func (w *subAgentWalk) parent(callID string, seq int64) *anorak_model.AgentSubAgent {
	if p := w.byCall[callID]; p != nil && p.Seq < seq {
		return p
	}
	return nil
}

// member takes the next event of the walk and reports whether it is the sub-agent's.
func (w *subAgentWalk) member(e *agent.Envelope) bool {
	if e.Turn != w.turn {
		switch e.Kind { // a person's answer and the server's void carry no turn
		case agent.KindApprovalAnswered:
			var d agent.ApprovalAnswered
			return e.Turn == "" && json.Unmarshal(e.Data, &d) == nil && w.requests.Contains(d.RequestID)
		case agent.KindApprovalVoided:
			var d agent.ApprovalVoided
			return e.Turn == "" && json.Unmarshal(e.Data, &d) == nil && w.requests.Contains(d.RequestID)
		}
		return false
	}
	switch e.Kind {
	case agent.KindToolCall:
		var c agent.ToolCall
		if json.Unmarshal(e.Data, &c) != nil {
			return false
		}
		in := e.Seq == w.seq
		if p := w.parent(c.Parent, e.Seq); p != nil {
			w.open[c.CallID] = append(w.open[c.CallID], p.Seq)
			in = in || w.ours.Contains(p.Seq)
		}
		w.latest[c.CallID] = in
		return in
	case agent.KindToolResult:
		var r agent.ToolResult
		if json.Unmarshal(e.Data, &r) != nil {
			return false
		}
		in := w.results.Contains(e.Seq)
		if under := w.open[r.CallID]; len(under) > 0 { // the step open under the earliest-started sub-agent
			first := slices.Index(under, slices.Min(under))
			in = in || w.ours.Contains(under[first])
			w.open[r.CallID] = slices.Delete(under, first, first+1)
		}
		return in
	case agent.KindApprovalRequested:
		var d agent.ApprovalRequested
		if json.Unmarshal(e.Data, &d) != nil {
			return false
		}
		p := w.parent(d.Parent, e.Seq)
		in := p != nil && w.ours.Contains(p.Seq) || p == nil && w.latest[d.CallID] // an approval follows its call
		if in {
			w.requests.Add(d.RequestID)
		}
		return in
	case agent.KindApprovalAnswered:
		var d agent.ApprovalAnswered
		return json.Unmarshal(e.Data, &d) == nil && w.requests.Contains(d.RequestID)
	case agent.KindApprovalVoided:
		var d agent.ApprovalVoided
		return json.Unmarshal(e.Data, &d) == nil && w.requests.Contains(d.RequestID)
	}
	return false
}
