// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/services/context"
)

// SetAgentMadeIssues gives an issue list the issues Anorak made among issues, which show a robot icon. It reports
// false once it has answered with an error.
func SetAgentMadeIssues(ctx *context.Context, issues issues_model.IssueList) bool {
	ids := make([]int64, len(issues))
	for i, issue := range issues {
		ids[i] = issue.ID
	}
	made, err := anorak_model.AgentMadeIssueIDs(ctx, ids)
	if err != nil {
		ctx.ServerError("AgentMadeIssueIDs", err)
		return false
	}
	ctx.Data["AgentMadeIssues"] = made
	return true
}
