// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/mailer"
)

const mailRetryInterval = time.Minute // after a failed pass, while the approval waits

// mailApprovers mails each approver of the waiting approval who wasn't mailed yet and can decide on it now; false when
// it should try again. A person is marked only once their mail is on the mail queue, so a retry or the next start
// mails the rest and may repeat one.
func mailApprovers(ctx context.Context, job *builtin.Job, a *anorak_model.NodeApproval) bool {
	if setting.MailService == nil {
		return true
	}
	if err := mailApproversNow(ctx, job, a); err != nil {
		log.Error("Anorak approval %d: mail the approvers: %v", a.ID, err)
		return false
	}
	return true
}

func mailApproversNow(ctx context.Context, job *builtin.Job, a *anorak_model.NodeApproval) error {
	rows, err := anorak_model.NodeApproversOf(ctx, a.ID)
	if err != nil {
		return err
	}
	entries := map[int64][]*anorak_model.NodeApprover{}
	var people []int64
	mailed := map[int64]bool{}
	for _, p := range rows {
		if _, seen := entries[p.UserID]; !seen {
			people = append(people, p.UserID)
		}
		entries[p.UserID] = append(entries[p.UserID], p)
		mailed[p.UserID] = mailed[p.UserID] || p.NotifiedUnix != 0
	}
	var mail *mailer.AnorakApproval
	for _, id := range people {
		if mailed[id] {
			continue
		}
		u, err := user_model.GetUserByID(ctx, id)
		if user_model.IsErrUserNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if !u.IsMailable() {
			continue
		}
		if mail == nil {
			repo, err := repo_model.GetRepositoryByID(ctx, a.RepoID)
			if err != nil {
				return err
			}
			if !repo.UnitEnabled(ctx, unit_model.TypeActions) {
				return nil
			}
			if mail, err = approvalMail(ctx, job, a, repo); err != nil {
				return err
			}
		}
		if why, err := decisionRefusal(ctx, u, a, mail.Repo, entries[id]); err != nil {
			return err
		} else if why != "" { // the card wouldn't let them decide, so the mail mustn't show the message either
			continue
		}
		pref, err := user_model.GetUserSetting(ctx, u.ID, user_model.SettingsKeyEmailNotificationGiteaActions, user_model.SettingEmailNotificationGiteaActionsFailureOnly)
		if err != nil {
			return err
		}
		if pref == user_model.SettingEmailNotificationGiteaActionsDisabled {
			continue
		}
		if cur, err := anorak_model.GetNodeApprovalByID(ctx, a.ID); err != nil {
			return err
		} else if cur == nil || cur.Status != anorak_model.ApprovalWaiting || !time.Now().Before(cur.DeadlineUnix.AsTime()) {
			return nil // decided or timed out meanwhile
		}
		if err := mailer.MailAnorakApproval(u, mail); err != nil {
			return err
		}
		if err := anorak_model.MarkNodeApproverNotified(ctx, a.ID, u.ID, timeutil.TimeStampNow()); err != nil {
			return err
		}
	}
	return nil
}

// approvalMail is what the approval's mails say.
func approvalMail(ctx context.Context, job *builtin.Job, a *anorak_model.NodeApproval, repo *repo_model.Repository) (*mailer.AnorakApproval, error) {
	runJob, err := actions_model.GetRunJobByRunAndID(ctx, a.RunID, a.JobID)
	if err != nil {
		return nil, err
	}
	return &mailer.AnorakApproval{
		ID: a.ID, Repo: repo, Run: job.Run, Node: cmp.Or(runJob.Name, runJob.JobID), Message: a.Message,
		Deadline: a.DeadlineUnix.AsTime(), ThenSkip: a.ThenSkip, Link: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", repo.HTMLURL(ctx), a.RunID, a.JobID),
	}, nil
}
