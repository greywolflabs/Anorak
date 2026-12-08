// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"net/http"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	anorak_service "gitea.dev/services/anorak"

	"github.com/go-chi/chi/v5"
)

// leaseNodeTestPreview reads what a test_pipeline_node card shows.
func leaseNodeTestPreview(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	run, okRun := queryInt(q, "run", false)
	actionsRun, okActions := queryInt(q, "actions_run", false)
	step, okStep := queryInt(q, "step", false)
	if !ok || !okRun || !okActions || !okStep {
		writeInvalidQuery(w)
		return
	}
	in := agent.NodeTestStart{Run: run, ActionsRun: actionsRun, File: q.Get("file"), Node: q.Get("node"), CIRef: q.Get("ci_ref"), Kind: q.Get("kind"), Step: int(step)}
	p, err := anorak_service.AgentLeaseNodeTestPreview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// leaseStartNodeTest starts the node test the driver approved through test_pipeline_node's card.
func leaseStartNodeTest(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body agent.NodeTestStart
	if !decodeUpTo(w, req, &body, 16*1024) {
		return
	}
	test, err := anorak_service.AgentLeaseStartNodeTest(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, test)
}

// leaseNodeTest reads one of the driver's node tests in the task's repository.
func leaseNodeTest(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	test, err := anorak_service.AgentLeaseNodeTest(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, test)
}

// leaseMCPTestPreview reads what a test_mcp_server card shows.
func leaseMCPTestPreview(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	p, err := anorak_service.AgentLeaseMCPTestPreview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("ci_repo"), q.Get("file"), q.Get("ci_ref"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// mcpTestBody is the test a test_mcp_server card read: the server file of the linked pipeline repository at its commit.
type mcpTestBody struct {
	CIRepo string `json:"ci_repo"`
	File   string `json:"file"`
	CISHA  string `json:"ci_sha"`
}

// leaseTestMCPServer runs the Test connection the driver approved through test_mcp_server's card.
func leaseTestMCPServer(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body mcpTestBody
	if !decodeUpTo(w, req, &body, 4*1024) {
		return
	}
	check, err := anorak_service.AgentLeaseTestMCPServer(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, body.CIRepo, body.File, body.CISHA)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, check)
}

// pipelineLinksAnswer is the task's repository's links, and with ?repo= that pipeline repository as a card reads it.
type pipelineLinksAnswer struct {
	*agent.PipelineLinks
	State *agent.PipelineLinkState `json:"state,omitempty"`
}

// leasePipelineLinks lists the task's repository's pipeline links for link_pipeline_repo.
func leasePipelineLinks(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	links, state, err := anorak_service.AgentLeasePipelineLinks(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("repo"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, pipelineLinksAnswer{PipelineLinks: links, State: state})
}

// leaseLinkPipelineRepo links or unlinks the pipeline repository the driver approved through link_pipeline_repo's card.
func leaseLinkPipelineRepo(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body agent.PipelineLinkChange
	if !decodeUpTo(w, req, &body, 4*1024) {
		return
	}
	links, err := anorak_service.AgentLeaseLinkPipelineRepo(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, links)
}
