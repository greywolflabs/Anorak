// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	system_model "gitea.dev/models/system"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
)

// inboxFoldVersion is the fold applyInboxEvent makes; rows projected with an older one are backfilled.
const inboxFoldVersion = 3 // 2: the headline, and fix turns' messages; 3: notice_seq

const (
	activityRunes   = 200
	failReasonRunes = 64
	maxReplies      = 3
	replyRunes      = 120 // as suggest_replies limits them
)

var (
	suggestRepliesTool = regexp.MustCompile(`^(mcp__anorak__)?suggest_replies$`)
	notActivityTool    = regexp.MustCompile(`^(mcp__anorak__)?(suggest_replies|close_task|set_title|set_headline)$`)
)

// inboxCols are the columns applyInboxEvent and the status change fold.
var inboxCols = []string{
	"fold_version", "last_agent_text", "replies", "replies_seq", "replies_live", "asked_mode", "activity", "activity_unix",
	"turn_review", "turn_started_unix", "status_since", "fail_reason", "headline", "fold_seq", "notice_seq",
}

// noticeKinds are the events that mark a task unread for its driver, unless the driver did them: a turn's end rather
// than what streams during it.
var noticeKinds = []agent.Kind{
	agent.KindTurnCompleted, agent.KindTurnFailed, agent.KindLeaseLost, agent.KindApprovalRequested, agent.KindPlanRevised,
	agent.KindReviewCompleted, agent.KindReviewStalled, agent.KindComment, agent.KindMessageUser, agent.KindPROpened,
	agent.KindCIPullMerged, agent.KindTaskClosed, agent.KindTaskStopped,
}

// unreadSince is when unread marks began on this instance (unreadSinceKey): earlier events never mark a task, so neither
// a rebuild nor the backfill brings back activity from before. Zero until Init reads it, and in unit tests.
var unreadSince time.Time

const unreadSinceKey = "anorak_unread_since"

// loadUnreadSince reads unreadSince, saving now the first time: an insert, so of processes starting together the first
// one's time is every one's.
func loadUnreadSince(ctx context.Context) error {
	_, _ = db.GetEngine(ctx).Insert(&system_model.AppState{ID: unreadSinceKey, Content: strconv.FormatInt(time.Now().UnixMilli(), 10)}) // fails once it is there
	s, err := system_model.GetAppStateContent(ctx, unreadSinceKey)
	if err != nil {
		return err
	}
	ms, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("%s %q: %w", unreadSinceKey, s, err)
	}
	unreadSince = time.UnixMilli(ms)
	return nil
}

// notices says whether the event marks the task unread for its driver: activity the driver didn't cause. The server's
// own stop counts only when it tells the driver something (lost access, a retired host), not an archive's or transfer's
// that follows a person's action, and its own close never: it follows a merge or the agent's counted turn.
func notices(task *anorak_model.AgentTask, e *agent.Envelope) bool {
	if !slices.Contains(noticeKinds, e.Kind) || e.Time.Before(unreadSince) {
		return false
	}
	switch {
	case e.Actor.Type == agent.ActorUser:
		return e.Actor.UserID != task.DriverID
	case e.Actor.Type == agent.ActorSystem && e.Kind == agent.KindTaskStopped:
		var d agent.TaskStopped
		return json.Unmarshal(e.Data, &d) == nil && (d.Reason == anorak_model.StopAccessRevoked || d.Reason == anorak_model.StopHostRetired)
	case e.Actor.Type == agent.ActorSystem && e.Kind == agent.KindTaskClosed:
		return false
	}
	return true
}

// applyInboxEvent folds what Home shows of a task by one event, matching suggestedReplies and askedMode in
// web_src/js/features/agents/chat-model.ts. A payload it can't read is skipped, never damage.
func applyInboxEvent(task *anorak_model.AgentTask, e *agent.Envelope) {
	if task.FoldSeq == task.HeadSeq { // a row an older process advanced stays behind until the backfill replays it
		task.FoldSeq = e.Seq
	}
	if notices(task, e) {
		task.NoticeSeq = e.Seq
	}
	switch e.Kind {
	case agent.KindTaskCreated:
		task.FoldVersion = inboxFoldVersion
		task.AskedMode = askedModeOf(e.Data)
		clearReplies(task)
		clearLine(task)
	case agent.KindMessageUser:
		task.AskedMode = askedModeOf(e.Data)
		clearReplies(task)
		clearLine(task)
	case agent.KindPlanApproved:
		task.AskedMode = agent.PhaseBuild
		clearReplies(task)
		clearLine(task)
	case agent.KindAttemptStarted:
		clearReplies(task)
		clearActivity(task)
		if !task.TurnReview { // a review's own lease keeps the line of the turn it reviews
			clearLine(task)
		}
		task.FailReason = ""
	case agent.KindTaskClosed, agent.KindTaskStopped, agent.KindTaskTakeover:
		clearReplies(task)
		clearLine(task)
		if e.Kind == agent.KindTaskTakeover { // the new driver took it over from what they saw
			task.NoticeSeq = 0
		}
	case agent.KindCIPullMerged: // suggests carrying on, as the task page does, without waiting for a turn
		task.Replies, task.RepliesSeq, task.RepliesLive = []string{agent.CIPullMergedReply}, e.Seq, true
	case agent.KindTurnStarted:
		var d agent.TurnStarted
		_ = json.Unmarshal(e.Data, &d)
		task.TurnReview = d.Mode == agent.PhaseReview
		task.TurnStartedUnix = timeutil.TimeStamp(e.Time.Unix())
		if !task.TurnReview { // a review keeps the line of the turn it reviews
			clearLine(task)
		}
	case agent.KindTurnCompleted:
		task.RepliesLive = task.RepliesLive || task.RepliesSeq != 0
		clearActivity(task)
		var d agent.TurnCompleted
		if !task.TurnReview && json.Unmarshal(e.Data, &d) == nil {
			task.Headline = agent.ShortHeadline(d.Headline)
		}
	case agent.KindTurnFailed:
		clearActivity(task)
		if !task.TurnReview {
			clearLine(task)
		}
		var d agent.TurnFailed
		if json.Unmarshal(e.Data, &d) == nil {
			task.FailReason = oneLine(d.Reason, failReasonRunes)
		}
	case agent.KindMessageAgent:
		var d agent.MessageAgent
		if json.Unmarshal(e.Data, &d) != nil || task.TurnReview {
			return
		}
		if !agent.IsOmitted(strings.TrimSpace(d.Text)) {
			if text := agent.CleanLine(agent.TitleFromText(d.Text, "")); text != "" {
				task.LastAgentText = text
			}
		}
	case agent.KindToolCall:
		var d struct {
			Tool  any `json:"tool"`
			Title any `json:"title"`
			Input any `json:"input"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return
		}
		tool, _ := d.Tool.(string)
		if suggestRepliesTool.MatchString(tool) {
			suggestReplies(task, e.Seq, d.Input)
			return
		}
		if tool != "" && !notActivityTool.MatchString(tool) {
			title, _ := d.Title.(string)
			if title == "" {
				title = tool
			}
			task.Activity, task.ActivityUnix = oneLine(title, activityRunes), timeutil.TimeStamp(e.Time.Unix())
		}
	}
}

// suggestReplies takes the latest suggest_replies call, which shows once its turn completes: a call without a list
// shows none, and its entries are trimmed, cut, deduplicated and capped as the task page does.
func suggestReplies(task *anorak_model.AgentTask, seq int64, input any) {
	clearReplies(task)
	in, _ := input.(map[string]any)
	list, ok := in["replies"].([]any)
	if !ok {
		return
	}
	replies := []string{}
	for _, r := range list {
		s, ok := r.(string)
		if !ok {
			continue
		}
		if s = jsTrim(s); s == "" {
			continue
		}
		if s = string([]rune(s)[:min(utf8.RuneCountInString(s), replyRunes)]); !slices.Contains(replies, s) {
			replies = append(replies, s)
		}
	}
	task.Replies, task.RepliesSeq = replies[:min(len(replies), maxReplies)], seq
}

func clearReplies(task *anorak_model.AgentTask) {
	task.Replies, task.RepliesSeq, task.RepliesLive = nil, 0, false
}

// clearLine drops the row's line of conversation, which belongs to the turn that wrote it.
func clearLine(task *anorak_model.AgentTask) {
	task.Headline, task.LastAgentText = "", ""
}

func clearActivity(task *anorak_model.AgentTask) {
	task.Activity, task.ActivityUnix = "", 0
}

// askedModeOf is a message's or creation's mode, plan when it names none or one a send would refuse.
func askedModeOf(data json.Value) agent.Phase {
	var d struct {
		Mode agent.Phase `json:"mode"`
	}
	if json.Unmarshal(data, &d) != nil || !d.Mode.Valid() {
		return agent.PhasePlan
	}
	return d.Mode
}

// oneLine folds a text's whitespace and cuts it to n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// jsTrim trims as JavaScript's String.prototype.trim does.
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == 0xFEFF || unicode.IsSpace(r) && r != 0x85 })
}
