// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import "gitea.dev/modules/json"

// The server makes the card of every runner tool that asks (docs/anorak/agents.md, "Runner tools";
// issue 850): POST /leases/<attempt>/cards answers the card's words and the
// exact lease request the call sends, pinned and sealed, and the write route uses up only the allowed card it matches.

// MaxCardSummary is the longest a card's words may be: the driver allows all of them or nothing.
const MaxCardSummary = 1024

// CardContentSHA256 is the query parameter of the lease routes whose body is a file (docs/file, artifacts): the body's
// SHA-256, hex, which the server checks before the write commits.
const CardContentSHA256 = "sha256"

// ToolCardAsk asks for a tool's card: the tool, the input the engine gave, and for a tool whose body is a file of the
// host's (docs_write's file, publish_artifact's path) that file as the host read it.
type ToolCardAsk struct {
	Tool    string       `json:"tool"`
	Input   json.Value   `json:"input"`
	Content *CardContent `json:"content,omitzero"`
}

// CardContent is a file the call sends as its body.
type CardContent struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// LeaseRequest is a lease call as the card pins it: the method, the escaped path below /leases/<attempt>, the query
// without gen, and the JSON body, if any. A route whose body is a file names its digest in the query instead.
type LeaseRequest struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Query  map[string]string `json:"query,omitzero"`
	Body   json.Value        `json:"body,omitzero"`
}

// ToolCard is a tool's card: its words, the request the call sends, the request's pin and the server's seal, which
// approval.requested carries.
type ToolCard struct {
	Summary string       `json:"summary"`
	Request LeaseRequest `json:"request"`
	Pin     string       `json:"pin"`
	Seal    string       `json:"seal"`
	// Edit is the name an add_repo card shows a more open repo's branch and pull request by, which the page offers to
	// change; sealed with the words when set.
	Edit string `json:"edit,omitzero"`
	// Granted is a card the driver's Always for this task already covers (ServerGranted tools): the call sends the
	// request without asking.
	Granted bool `json:"granted,omitzero"`
}
