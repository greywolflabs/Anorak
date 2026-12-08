// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/mailer"
	sender_service "gitea.dev/services/mailer/sender"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMailApprovers: each approver who can decide is mailed once, a failed queue push is tried again, and
// people who can't decide or turned Actions email off get no mail.
func TestMailApprovers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	defer test.MockVariableValue(&setting.Langs, []string{"en-US"})()
	defer test.MockVariableValue(&setting.Names, []string{"English"})()
	translation.InitLocales(ctx)
	defer test.MockVariableValue(&setting.MailService, &setting.Mailer{FromEmail: "anorak@localhost"})()
	var sent []*sender_service.Message
	var pushErr error
	defer test.MockVariableValue(&mailer.SendQueued, func(msg *sender_service.Message) error {
		if pushErr == nil {
			sent = append(sent, msg)
		}
		return pushErr
	})()

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2's, Actions on; user4 only reads it
	taskID := int64(92000)
	start := func() (*builtin.Job, *anorak_model.NodeApproval) {
		taskID++
		run := &actions_model.ActionRun{
			Title: "deploy", RepoID: repo.ID, OwnerID: repo.OwnerID, Index: taskID, WorkflowID: "deploy.yaml", TriggerUserID: 2,
			Ref: "refs/heads/master", CommitSHA: "abc", Event: "push", TriggerEvent: "push", Status: actions_model.StatusRunning,
		}
		require.NoError(t, db.Insert(ctx, run))
		job := &actions_model.ActionRunJob{RunID: run.ID, RepoID: repo.ID, OwnerID: repo.OwnerID, JobID: "approve", Name: "Approve deploy", TaskID: taskID, Status: actions_model.StatusRunning}
		require.NoError(t, db.Insert(ctx, job))
		a, err := anorak_model.ReserveNodeApproval(ctx, &anorak_model.NodeApproval{
			ActionsTaskID: taskID, RunID: run.ID, JobID: job.ID, RepoID: repo.ID, Approvers: "user2, user4", Message: "Ship <it>?",
			DeadlineUnix: timeutil.TimeStamp(time.Now().Add(time.Hour).Unix()), Status: anorak_model.ApprovalWaiting,
		}, []*anorak_model.NodeApprover{{UserID: 2}, {UserID: 2, TeamID: 1}, {UserID: 4}}) // user4 lost write since it started
		require.NoError(t, err)
		return &builtin.Job{Run: run}, a
	}
	// notified reports whether every entry naming the person is marked
	notified := func(a *anorak_model.NodeApproval, userID int64) bool {
		entries, err := anorak_model.NodeApproverEntries(ctx, userID, []int64{a.ID})
		require.NoError(t, err)
		require.NotEmpty(t, entries[a.ID])
		for _, e := range entries[a.ID] {
			if e.NotifiedUnix == 0 {
				return false
			}
		}
		return true
	}

	job, a := start()
	pushErr = errors.New("queue full")
	assert.False(t, mailApprovers(ctx, job, a), "tried again later")
	assert.Empty(t, sent)
	assert.False(t, notified(a, 2), "a mail that wasn't queued stays unsent")

	pushErr = nil
	assert.True(t, mailApprovers(ctx, job, a))
	require.Len(t, sent, 1, "only user2 can decide, named twice but mailed once")
	assert.Equal(t, "user2@example.com", sent[0].To)
	assert.Equal(t, "[user2/repo1] Approval needed: Approve deploy", sent[0].Subject)
	assert.Contains(t, sent[0].Body, "Ship &lt;it&gt;?")
	assert.Contains(t, sent[0].Body, repo.HTMLURL(ctx)+"/actions/runs/")
	assert.True(t, notified(a, 2))
	assert.False(t, notified(a, 4))

	mailApprovers(ctx, job, a)
	assert.Len(t, sent, 1, "once per person")

	job, a = start()
	_, err := anorak_model.CancelNodeApproval(ctx, a.ID) // ended after the wait last read it
	require.NoError(t, err)
	assert.True(t, mailApprovers(ctx, job, a))
	assert.Len(t, sent, 1, "an approval that ended mails no one")

	require.NoError(t, user_model.SetUserSetting(ctx, 2, user_model.SettingsKeyEmailNotificationGiteaActions, user_model.SettingEmailNotificationGiteaActionsDisabled))
	t.Cleanup(func() { _ = user_model.DeleteUserSetting(ctx, 2, user_model.SettingsKeyEmailNotificationGiteaActions) })
	job, a = start()
	mailApprovers(ctx, job, a)
	assert.Len(t, sent, 1, "Actions email disabled stops approval mail")
	assert.False(t, notified(a, 2))
}
