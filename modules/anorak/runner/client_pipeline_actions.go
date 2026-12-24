// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"gitea.dev/modules/anorak/agent"
)

// NodeTest reads one of the driver's node tests.
func (c *Client) NodeTest(ctx context.Context, attempt string, gen, id int64) (*agent.NodeTest, error) {
	var t agent.NodeTest
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/node-tests/"+strconv.FormatInt(id, 10)+"?gen="+strconv.FormatInt(gen, 10), nil, &t)
	return &t, err
}

// CreateIssue sends a create_issue call, and answers the issue it made, or the one the same call made before.
func (c *Client) CreateIssue(ctx context.Context, attempt string, gen int64, in *agent.IssueCreate) (*agent.IssueCreatedAnswer, error) {
	var answer agent.IssueCreatedAnswer
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/issues?gen="+strconv.FormatInt(gen, 10), in, &answer)
	return &answer, err
}

// SetMergeOrder sends a set_merge_order call, and answers the task's merge order as it stands.
func (c *Client) SetMergeOrder(ctx context.Context, attempt string, gen int64, in *agent.MergeOrderSet) (*agent.MergeOrderSet, error) {
	var answer agent.MergeOrderSet
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/merge-order?gen="+strconv.FormatInt(gen, 10), in, &answer)
	return &answer, err
}

// LeaseRepos answers the attempt's added repos as the server holds them, with those the agent added in its turn.
func (c *Client) LeaseRepos(ctx context.Context, attempt string, gen int64) ([]agent.LeaseAddedRepo, error) {
	var answer []agent.LeaseAddedRepo
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/repos?gen="+strconv.FormatInt(gen, 10), nil, &answer)
	return answer, err
}

// ReportApp tells the server how a run start_app made stands on the host, and answers the stop it wants, if any.
func (c *Client) ReportApp(ctx context.Context, attempt string, gen int64, run string, rep agent.AppReport) (*agent.AppReportAnswer, error) {
	var answer agent.AppReportAnswer
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/apps/"+url.PathEscape(run)+"?gen="+strconv.FormatInt(gen, 10), rep, &answer)
	return &answer, err
}

// AppStatus answers the task's app run as the server has it.
func (c *Client) AppStatus(ctx context.Context, attempt string, gen int64) (*agent.AppStatusAnswer, error) {
	var answer agent.AppStatusAnswer
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/apps?gen="+strconv.FormatInt(gen, 10), nil, &answer)
	return &answer, err
}
