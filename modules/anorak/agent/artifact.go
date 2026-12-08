// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// Artifacts a task publishes: files kept in the repo's Drive
// store under the task's own paths, outside git.

// ArtifactSizeHeader gives the size of the artifact POST /leases/<attempt>/artifacts carries as its body.
const ArtifactSizeHeader = "X-Anorak-Artifact-Size"

// ArtifactPublishesMax is how many times an attempt publishes; the host counts them.
const ArtifactPublishesMax = 30

// ArtifactAnswer is what a publish answers: the artifact as it now is, and its latest revision's number. Unchanged says
// the content was its latest revision's, so no revision was added.
type ArtifactAnswer struct {
	Path      string `json:"path"`
	Title     string `json:"title,omitzero"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	Revision  int    `json:"revision"`
	Unchanged bool   `json:"unchanged,omitzero"`
}

// ArtifactPublished says a task published a revision of one of its artifacts: written by the server, a note for the
// task's readers that changes no status.
type ArtifactPublished struct {
	DocID      int64  `json:"doc_id"`
	RevisionID int64  `json:"revision_id"`
	Number     int    `json:"number"`
	Path       string `json:"path"`
	Title      string `json:"title,omitzero"`
	MediaType  string `json:"media_type"`
	Size       int64  `json:"size"`
}

// ArtifactDeleted says a person deleted one of the task's artifacts, with all its revisions.
type ArtifactDeleted struct {
	DocID int64  `json:"doc_id"`
	Path  string `json:"path"`
	Title string `json:"title,omitzero"`
}
