// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// A pull request's review and reply turns (docs/anorak/agents.md, "The pull request review turn") run with the node
// turn's file reads, the sandbox's read_diff and their answer's tool, nothing else.

// ErrPullReviewUnsupported is a pull request turn its engine, or the engine's version, may not run: no mechanism keeps the
// pull request's instruction files and skills from it. The turn fails no_reviews.
var ErrPullReviewUnsupported = errors.New("this engine can't review pull requests")

// DiffRequest is what read_diff asks the sandbox: the range of a review turn, whole (base...head) or since the
// reviewer's last review (base..head), optionally of one file.
type DiffRequest struct {
	Base string `json:"base"`
	Head string `json:"head"`
	Full bool   `json:"full,omitempty"`
	File string `json:"file,omitempty"`
}

// DiffAnswer is read_diff's answer: the diff cut at MaxDiffBytes, the files it changes and the range's commits.
type DiffAnswer struct {
	Diff      string   `json:"diff"`
	Files     []string `json:"files"`
	Log       string   `json:"log"`
	Truncated bool     `json:"truncated"`
}

// MaxDiffBytes is where read_diff cuts a diff, as the pipeline tool does.
const MaxDiffBytes = 256 * 1024

// DiffWorkspace is a workspace whose sandbox reads a range of its mirror with its own git, never in the engine's.
type DiffWorkspace interface {
	Diff(ctx context.Context, req DiffRequest) (*DiffAnswer, error)
}

// PullReviewSandbox is a sandbox that runs pull request turns: its workspaces read diffs, and it starts their engines
// in a private folder with none of the repository's instruction files or skills.
type PullReviewSandbox interface {
	PullReviews() bool
}

// pullTurn is the lease's pull request when it is a pull request's review or reply turn.
func pullTurn(lease *agent.Lease) *agent.PullReview {
	if lease.Mode != agent.PhaseReview || lease.Review == nil {
		return nil
	}
	return lease.Review.Pull
}

// CleanDiffFile reports whether a file read_diff is asked for is a clean path in the repository, outside .git.
func CleanDiffFile(p string) bool {
	return p == "" || filepath.IsLocal(p) && filepath.ToSlash(filepath.Clean(p)) == p && !isGitPath(p) && !strings.HasPrefix(p, "-")
}

// readDiffTool reads the turn's range through the sandbox.
func readDiffTool(ws DiffWorkspace, rng *agent.ReviewRange) Tool {
	return Tool{
		Name:        "read_diff",
		Description: "Reads the pull request's change you review: its unified diff, cut at 256 KiB, the files it changes and its commits. With file, only that file's part.",
		InputSchema: json.Value(`{"type":"object","properties":{"file":{"type":"string","description":"a path in the repository, to read only its part"}},"additionalProperties":false}`),
		Call: func(ctx context.Context, input json.Value) (string, error) {
			var in struct {
				File string `json:"file"`
			}
			if json.Unmarshal(input, &in) != nil || !CleanDiffFile(in.File) {
				return "", errors.New("give an optional file as a clean path in the repository, outside .git")
			}
			answer, err := ws.Diff(ctx, DiffRequest{Base: rng.BaseSHA, Head: rng.HeadSHA, Full: rng.Pull.Full && rng.Pull.Reply == nil, File: in.File})
			if err != nil {
				return "", err
			}
			out, err := json.Marshal(answer)
			if err != nil {
				return "", err
			}
			return nodeToolReference + string(out), nil
		},
	}
}

// replyAsked reports whether the conversation holds the request of the comment a reply turn answers.
func replyAsked(conv []agent.Envelope, comment int64) bool {
	return slices.ContainsFunc(conv, func(e agent.Envelope) bool {
		var d agent.PullReplyRequested
		return e.Kind == agent.KindPullReplyRequested && json.Unmarshal(e.Data, &d) == nil && d.CommentID == comment
	})
}

// pullTools are a pull request turn's tools: the workspace's reads, read_diff, and the answer's tool, spent when an
// earlier attempt answered.
func pullTools(root string, ws DiffWorkspace, rng *agent.ReviewRange, answered bool, review func(agent.ReviewCompleted), reply func(agent.PullReplied)) []Tool {
	tools := append(workspaceTools(root), readDiffTool(ws, rng))
	if rng.Pull.Reply != nil {
		return append(tools, submitReplyTool(answered, reply))
	}
	return append(tools, submitReviewTool(rng.Pull, answered, review))
}
