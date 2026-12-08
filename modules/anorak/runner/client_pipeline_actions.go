// Copyright 2026 The Anorak Authors. All rights reserved.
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
