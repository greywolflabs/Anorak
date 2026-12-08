// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"slices"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	notify_service "gitea.dev/services/notify"
)

// ClearLabels clears all of an issue's labels
func ClearLabels(ctx context.Context, issue *issues_model.Issue, doer *user_model.User) error {
	if err := issues_model.ClearIssueLabels(ctx, issue, doer); err != nil {
		return err
	}

	notify_service.IssueClearLabels(ctx, doer, issue)

	return nil
}

// AddLabel adds a new label to the issue.
func AddLabel(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, label *issues_model.Label) error {
	return AddLabels(ctx, issue, doer, []*issues_model.Label{label})
}

// AddLabels adds a list of new labels to the issue. It notifies what changed: not the labels it already had, and the
// ones of the same exclusive scope that the new ones took the place of.
func AddLabels(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, labels []*issues_model.Label) error {
	before, err := issues_model.GetLabelsByIssueID(ctx, issue.ID)
	if err != nil {
		return err
	}
	if err := issues_model.NewIssueLabels(ctx, issue, labels, doer); err != nil {
		return err
	}

	added, removed := LabelChanges(before, issue.Labels)
	if len(added)+len(removed) > 0 {
		notify_service.IssueChangeLabels(ctx, doer, issue, added, removed)
	}
	return nil
}

// LabelChanges are the labels in after but not before, and in before but not after.
func LabelChanges(before, after []*issues_model.Label) (added, removed []*issues_model.Label) {
	in := func(labels []*issues_model.Label) func(*issues_model.Label) bool {
		return func(l *issues_model.Label) bool {
			return slices.ContainsFunc(labels, func(o *issues_model.Label) bool { return o.ID == l.ID })
		}
	}
	return slices.DeleteFunc(slices.Clone(after), in(before)), slices.DeleteFunc(slices.Clone(before), in(after))
}

// RemoveLabel removes a label from issue by given ID.
func RemoveLabel(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, label *issues_model.Label) error {
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := issue.LoadRepo(ctx); err != nil {
			return err
		}

		perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, doer)
		if err != nil {
			return err
		}
		if !perm.CanWriteIssuesOrPulls(issue.IsPull) {
			if label.OrgID > 0 {
				return issues_model.ErrOrgLabelNotExist{}
			}
			return issues_model.ErrRepoLabelNotExist{}
		}

		return issues_model.DeleteIssueLabel(ctx, issue, label, doer)
	}); err != nil {
		return err
	}

	notify_service.IssueChangeLabels(ctx, doer, issue, nil, []*issues_model.Label{label})
	return nil
}

// ReplaceLabels removes all current labels and add new labels to the issue.
func ReplaceLabels(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, labels []*issues_model.Label) error {
	old, err := issues_model.GetLabelsByIssueID(ctx, issue.ID)
	if err != nil {
		return err
	}

	if err := issues_model.ReplaceIssueLabels(ctx, issue, labels, doer); err != nil {
		return err
	}

	notify_service.IssueChangeLabels(ctx, doer, issue, labels, old)
	return nil
}
