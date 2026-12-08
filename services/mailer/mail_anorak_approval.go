// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package mailer

import (
	"bytes"
	"fmt"
	"time"

	actions_model "gitea.dev/models/actions"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/translation"
	sender_service "gitea.dev/services/mailer/sender"
)

const tplAnorakApproval templates.TplName = "mail/anorak/approval"

// AnorakApproval is a pipeline approval node waiting for a decision.
type AnorakApproval struct {
	ID       int64
	Repo     *repo_model.Repository // the run's code repo
	Run      *actions_model.ActionRun
	Node     string
	Message  string // already masked
	Deadline time.Time
	ThenSkip bool
	Link     string // the approval job's page, which shows the card
}

// MailAnorakApproval queues a mail asking recipient to decide on the approval; the caller checks they may decide it
// and want the mail.
func MailAnorakApproval(recipient *user_model.User, a *AnorakApproval) error {
	locale := translation.NewLocale(recipient.Language)
	subject := locale.TrString("mail.anorak.approval.subject", a.Repo.FullName(), a.Node)
	var body bytes.Buffer
	if err := LoadedTemplates().BodyTemplates.ExecuteTemplate(&body, string(tplAnorakApproval), map[string]any{
		"Subject":  subject,
		"Repo":     a.Repo.FullName(),
		"Workflow": a.Run.WorkflowID,
		"Node":     a.Node,
		"Message":  a.Message,
		"Deadline": a.Deadline.UTC().Format("2006-01-02 15:04 MST"),
		"ThenSkip": a.ThenSkip,
		"Link":     a.Link,
		"locale":   locale,
	}); err != nil {
		return err
	}
	msg := sender_service.NewMessage(recipient.Email, subject, body.String())
	msg.Info = subject
	for key, value := range generateSenderRecipientHeaders(recipient, recipient) {
		msg.SetHeader(key, value)
	}
	for key, value := range generateMetadataHeaders(a.Repo) {
		msg.SetHeader(key, value)
	}
	for key, value := range generateReasonHeaders("approval_requested") {
		msg.SetHeader(key, value)
	}
	msg.SetHeader("Message-ID", fmt.Sprintf("<%s/actions/runs/%d/approval/%d@%s>", a.Repo.FullName(), a.Run.Index, a.ID, setting.AppDomain))
	return SendQueued(msg)
}
