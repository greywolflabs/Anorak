// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package runner serves the agent runner API at agent.RunnerAPIPrefix. It is separate from the task API and from
// the Actions runner API, and answers 404 while agents are off.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/web"
	"gitea.dev/modules/web/routing"
	anorak_service "gitea.dev/services/anorak"

	"github.com/go-chi/chi/v5"
)

const (
	maxBodyBytes      = 64 * 1024
	maxNodeToolBytes  = 1024 * 1024                           // a comment's or issue's body
	maxNodeStepBytes  = maxNodeToolBytes + agent.MCPAnswerCap // and a program's answer, which a finish brings
	maxHeartbeatBytes = agent.MaxHeartbeatBytes               // a format-3 inventory and the people the host maps
	maxBatchBytes     = 16 * 1024 * 1024                      // a batch of 256 events or deltas, each within its limits
	// savedCheckTimeout bounds the check, after a fetched bundle, that the attempt may still have it.
	savedCheckTimeout = 3 * time.Second
	// artifactUploadDeadline bounds reading a published artifact's body, at most [anorak.docs] MAX_FILE_SIZE.
	artifactUploadDeadline = 10 * time.Minute
)

type runnerKey struct{}

func Routes() *web.Router {
	m := web.NewRouter()
	m.Group("", func() { m.Post("/register", register) }, agentsOn)
	// what a retiring host still does to finish, also once its organization or repo is gone and while agents are off
	m.Group("", func() {
		m.Post("/heartbeat", heartbeat)
		m.Delete("/runner", unregister)
		m.Put("/saves/{operation}", uploadSave)
		m.Put("/saves/{operation}/tasks", freezeSaveTasks)
		m.Post("/saves/{operation}/empty", emptySave)
		m.Post("/retirement", retirementPage)
		m.Post("/retirement/removed", retirementRemoved)
	}, authenticateCleanup)
	// work, which a retiring host never gets
	m.Group("", func() {
		m.Get(agent.TerminalControlPath, routing.MarkLongPolling(), terminalControl)
		m.Get(agent.TerminalStreamPath+"{attachment}", routing.MarkLongPolling(), terminalStream)
		m.Get(agent.PreviewStreamPath+"{conn}", routing.MarkLongPolling(), previewStream)
		m.Get(agent.PictureStreamPath+"{conn}", routing.MarkLongPolling(), pictureStream)
		m.Get(agent.PreviewOutputPath+"{conn}", routing.MarkLongPolling(), previewStream)
		m.Post("/poll", poll)
		m.Post("/titles/{id}", titleResult)
		m.Post("/model-servers/checks/{id}", modelServerCheckResult)
		m.Post("/acp-agents/checks/{id}", acpCheckResult)
		m.Post("/mcp-jobs/{id}", mcpJobResult)
		m.Post("/mcp-jobs/{id}/env", mcpJobEnv)
		m.Post("/mcp-jobs/{id}/ready", mcpJobReady)
		m.Post("/mcp-jobs/{id}/alive", mcpJobAlive)
		m.Group("/leases/{attempt}", func() {
			m.Post("/renew", renew)
			m.Post("/events", events)
			m.Post(agent.LeaseSavePath, leaseSaveTurn)
			m.Post("/deltas", deltas)
			m.Get("/conversation", conversation)
			m.Get("/branch", leaseBranch)
			m.Get("/tasks", leaseTasks)
			m.Get("/tasks/{index}/conversation", leaseTaskConversation)
			m.Get("/saved", savedWork)
			m.Get("/saved/{id}", fetchSavedWork)
			m.Get("/attachments/{uuid}", leaseAttachment)
			m.Get("/memory", memorySnapshot)
			m.Post("/memory", memoryCall)
			m.Get("/docs", leaseDriveList)
			m.Get("/docs/text", leaseDriveText)
			m.Get("/docs/search", leaseDriveSearch)
			m.Get("/docs/file", leaseDriveFile)
			m.Put("/docs/file", leaseDriveWrite)
			m.Get("/docs/state", leaseDriveState)
			m.Get("/docs/deleted", leaseDriveDeleted)
			m.Post("/docs/change", leaseDriveChange)
			m.Post("/artifacts", leasePublishArtifact)
			m.Post("/apps", leaseStartApp)
			m.Get("/apps", leaseAppStatus)
			m.Post("/apps/{run}", leaseReportApp)
			m.Post("/issues", leaseCreateIssue)
			m.Post("/merge-order", leaseSetMergeOrder)
			m.Post("/repos", leaseAddRepo)
			m.Get("/repos", leaseRepos)
			m.Get("/pipelines", leasePipelines)
			m.Get("/pipelines/{id}", leasePipeline)
			m.Get("/pipelines/{id}/runs", leasePipelineRuns)
			m.Get("/pipelines/{id}/run-preview", leasePipelineRunPreview)
			m.Post("/pipelines/{id}/runs", leaseRunPipeline)
			m.Get("/draft-runs/preview", leaseDraftRunPreview)
			m.Post("/draft-runs", leaseRunDraft)
			m.Get("/pipelines/runs/{run_id}", leasePipelineRun)
			m.Post("/node-tools/{name}", leaseNodeTool)
			m.Post("/mcp-env/{server}", leaseNodeMCPEnv)
			m.Get("/personal-mcp", leasePersonalMCP)
			m.Post("/personal-mcp/{name}", leasePersonalMCPCall)
			m.Post("/pipelines", leaseCreatePipeline)
			m.Post("/ci-branches", leaseStartCIBranch)
			m.Post("/ci-changes", leaseProposeCIChange)
			m.Post("/ci-merges", leaseMergeCIChange)
			m.Get("/runner-templates", leaseRunnerTemplates)
			m.Post("/runner-templates/draft", leaseWriteRunnerDraft)
			m.Post("/runner-changes", leaseProposeRunnerChange)
			m.Post("/permission-asks", leasePermissionAsk)
			m.Post("/cards", leaseToolCard)
			m.Get("/node-tests/preview", leaseNodeTestPreview)
			m.Post("/node-tests", leaseStartNodeTest)
			m.Get("/node-tests/{id}", leaseNodeTest)
			m.Get("/mcp-test/preview", leaseMCPTestPreview)
			m.Post("/mcp-test", leaseTestMCPServer)
			m.Get("/pipeline-links", leasePipelineLinks)
			m.Post("/pipeline-links", leaseLinkPipelineRepo)
			m.Get("/unsaved", leaseListUnsaved)
			m.Get("/unsaved/file", leaseReadUnsaved)
			m.Post("/unsaved/check", leaseCheckUnsaved)
			for _, p := range []string{"/unsaved/file", "/unsaved/discard", "/unsaved/try", "/unsaved/save", "/unsaved/ask", "/unsaved/undo"} {
				m.Post(p, leaseUnsavedWrite)
			}
			m.Patch("/pipelines/{id}", leaseUpdatePipeline)
			m.Post("/pipelines/{id}/triggers", leaseAddPipelineTrigger)
			m.Patch("/pipelines/{id}/triggers/{type}", leaseUpdatePipelineTrigger)
			m.Delete("/pipelines/{id}/triggers/{type}", leaseRemovePipelineTrigger)
			m.Get("/review/conversation", reviewConversation)
			m.Get("/review/memory", reviewMemory)
			m.Post("/review/memory", reviewMemoryCall)
			m.Post("/review/done", reviewDone)
		}, leaseApproval)
	}, agentsOn, authenticate, activeHost)
	return m
}

// authenticateCleanup is authenticate for the calls a retiring host still makes: while agents are off, they exist only
// for a retiring host, and answer 404 to anyone else, as the whole API does, but for the heartbeat of a host that
// runs apps, which hears what to stop.
func authenticateCleanup(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		runner, err := anorak_service.AuthenticateRunner(req.Context(), req.Header.Get(agent.RunnerUUIDHeader), token)
		if (err != nil || runner.Active()) && !anorak_service.AgentsOn(req.Context()) {
			if err != nil || req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/heartbeat") || !anorak_service.HostRunsApps(runner) {
				http.NotFound(w, req)
				return
			}
		}
		if err != nil {
			writeError(w, req, err)
			return
		}
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), runnerKey{}, runner)))
	})
}

func activeHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !runnerOf(req).Active() {
			writeJSON(w, http.StatusForbidden, agent.ProtocolError{Code: "retiring", Message: "the host is retiring: it takes no new work"})
			return
		}
		next.ServeHTTP(w, req)
	})
}

// leaseApproval passes on the card a tool's call says it runs under, and the call's request as a card pins it, for the
// check of the tool's group.
func leaseApproval(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		prefix := "/leases/" + url.PathEscape(chi.URLParam(req, "attempt"))
		_, path, cut := strings.Cut(req.URL.EscapedPath(), prefix)
		if id := req.Header.Get(agent.ApprovalHeader); id != "" || grantRoutes[req.Method+" "+path] {
			if !cut {
				writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "the lease path is malformed"})
				return
			}
			pinned, err := anorak_service.WithLeaseRequest(req, path)
			if err != nil {
				writeError(w, req, err)
				return
			}
			req = pinned
			if id != "" {
				req = req.WithContext(anorak_service.WithLeaseApproval(req.Context(), id))
			}
		}
		next.ServeHTTP(w, req)
	})
}

// grantRoutes are the lease routes a driver's Always for this task may let through without a card, by the pin of
// their request.
var grantRoutes = map[string]bool{"POST /apps": true}

func agentsOn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !anorak_service.AgentsOn(req.Context()) {
			http.NotFound(w, req)
			return
		}
		next.ServeHTTP(w, req)
	})
}

func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		runner, err := anorak_service.AuthenticateRunner(req.Context(), req.Header.Get(agent.RunnerUUIDHeader), token)
		if err != nil {
			writeError(w, req, err)
			return
		}
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), runnerKey{}, runner)))
	})
}

func runnerOf(req *http.Request) *anorak_model.AgentRunner {
	runner, _ := req.Context().Value(runnerKey{}).(*anorak_model.AgentRunner) // set by authenticate
	return runner
}

func decode(w http.ResponseWriter, req *http.Request, v any) bool {
	return decodeUpTo(w, req, v, maxBodyBytes)
}

func decodeUpTo(w http.ResponseWriter, req *http.Request, v any, limit int64) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, limit))
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "the body must be JSON within its size limit"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, req *http.Request, err error) {
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		writeJSON(w, ae.Status, agent.ProtocolError{Code: ae.Code, Message: ae.Msg})
		return
	}
	if !errors.Is(err, context.Canceled) {
		log.Error("anorak runner API %s: %v", req.URL.Path, err)
	}
	writeJSON(w, http.StatusInternalServerError, agent.ProtocolError{Code: "internal", Message: "internal server error"})
}

func register(w http.ResponseWriter, req *http.Request) {
	var body agent.RegisterRequest
	if !decode(w, req, &body) {
		return
	}
	resp, err := anorak_service.RegisterRunner(req.Context(), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func heartbeat(w http.ResponseWriter, req *http.Request) {
	var body agent.HeartbeatRequest
	if !decodeUpTo(w, req, &body, maxHeartbeatBytes) {
		return
	}
	cfg, err := anorak_service.RunnerHeartbeat(req.Context(), runnerOf(req), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// unregister retires the host, which then saves or removes what it holds; the server deletes it once that is done.
func unregister(w http.ResponseWriter, req *http.Request) {
	progress, err := anorak_service.RetireAgentHostProgress(req.Context(), runnerOf(req))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusAccepted, progress)
}

func poll(w http.ResponseWriter, req *http.Request) {
	var body agent.PollRequest
	var b []byte
	var err error
	if req.Body != nil {
		b, err = io.ReadAll(http.MaxBytesReader(w, req.Body, maxBodyBytes))
	}
	if err == nil && len(bytes.TrimSpace(b)) > 0 { // an older host sends none
		err = json.Unmarshal(b, &body)
	}
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "the body must be JSON within its size limit"})
		return
	}
	lease, err := anorak_service.PollAgentHost(req.Context(), runnerOf(req), &body)
	if errors.Is(err, anorak_service.ErrNoAgentWork) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, lease)
}

// titleResult takes a host's answer to one of its title jobs.
func titleResult(w http.ResponseWriter, req *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	var body agent.TitleResult
	if !decode(w, req, &body) {
		return
	}
	if err := anorak_service.AgentTitleResult(req.Context(), runnerOf(req), id, &body); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// modelServerCheckResult takes a host's end of a model server check it was handed.
func modelServerCheckResult(w http.ResponseWriter, req *http.Request) {
	id, ok := mcpJobID(w, req)
	var body agent.ModelServerCheckResult
	if !ok || !decode(w, req, &body) {
		return
	}
	if err := anorak_service.ApplyModelServerCheck(req.Context(), runnerOf(req), id, &body); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func acpCheckResult(w http.ResponseWriter, req *http.Request) {
	id, ok := mcpJobID(w, req)
	var body agent.ACPCheckResult
	if !ok || !decode(w, req, &body) {
		return
	}
	if err := anorak_service.ApplyACPCheck(req.Context(), runnerOf(req), id, &body); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func mcpJobID(w http.ResponseWriter, req *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeInvalidQuery(w)
		return 0, false
	}
	return id, true
}

// mcpJobEnv answers the program's environment to the host about to start its MCP job.
func mcpJobEnv(w http.ResponseWriter, req *http.Request) {
	id, ok := mcpJobID(w, req)
	var body agent.MCPClaimRequest
	if !ok || !decode(w, req, &body) {
		return
	}
	resp, err := anorak_service.MCPJobEnv(req.Context(), runnerOf(req), id, &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// mcpJobReady takes the tool an MCP job's program listed, and says whether to call it.
func mcpJobReady(w http.ResponseWriter, req *http.Request) {
	id, ok := mcpJobID(w, req)
	var body agent.MCPReady
	if !ok || !decodeUpTo(w, req, &body, agent.MCPAnswerCap) {
		return
	}
	resp, err := anorak_service.MCPJobReady(req.Context(), runnerOf(req), id, &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// mcpJobAlive tells the host whether its MCP job is still its own.
func mcpJobAlive(w http.ResponseWriter, req *http.Request) {
	id, ok := mcpJobID(w, req)
	var body agent.MCPClaimRequest
	if !ok || !decode(w, req, &body) {
		return
	}
	if err := anorak_service.MCPJobAlive(req.Context(), runnerOf(req), id, &body); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mcpJobResult takes the end of a host's MCP job.
func mcpJobResult(w http.ResponseWriter, req *http.Request) {
	id, ok := mcpJobID(w, req)
	var body agent.MCPResult
	if !ok || !decodeUpTo(w, req, &body, agent.MCPAnswerCap+64*1024) {
		return
	}
	if err := anorak_service.MCPJobResult(req.Context(), runnerOf(req), id, &body); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func renew(w http.ResponseWriter, req *http.Request) {
	var body agent.RenewRequest
	if !decode(w, req, &body) {
		return
	}
	resp, err := anorak_service.RenewAgentLease(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func events(w http.ResponseWriter, req *http.Request) {
	var body agent.EventBatch
	if !decodeUpTo(w, req, &body, maxBatchBytes) {
		return
	}
	acks, err := anorak_service.IngestAgentLease(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, agent.EventAcks{Acks: acks, Review: anorak_service.AgentMemoryReview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), &body)})
}

func deltas(w http.ResponseWriter, req *http.Request) {
	var body agent.DeltaBatch
	if !decodeUpTo(w, req, &body, maxBatchBytes) {
		return
	}
	if err := anorak_service.PublishAgentLeaseDeltas(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), &body); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func conversation(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, _ := strconv.ParseInt(q.Get("gen"), 10, 64)
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := anorak_service.AgentLeaseConversation(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, after, limit, q.Get("view") == "public")
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// leaseTasks pages through the repo's other tasks, for the engine's lookup.
func leaseTasks(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	after, _ := queryInt(q, "after", false)
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := anorak_service.AgentLeaseTasks(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, after, limit)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// leaseTaskConversation pages through another task's conversation, for the engine's lookup.
func leaseTaskConversation(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	index, okIndex := strconv.ParseInt(chi.URLParam(req, "index"), 10, 64)
	if !ok || okIndex != nil || index <= 0 {
		writeInvalidQuery(w)
		return
	}
	head, _ := queryInt(q, "head", false)
	after, _ := queryInt(q, "after", false)
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := anorak_service.AgentLeaseTaskConversation(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, index, head, after, limit)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// leaseDriveList lists a page of one of the attempt's repo's Drive folders, for the engine's docs tools.
func leaseDriveList(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	task, okTask := queryInt(q, "task", false)
	if !ok || !okTask {
		writeInvalidQuery(w)
		return
	}
	source, ok := querySource(w, q)
	if !ok {
		return
	}
	list, err := anorak_service.AgentLeaseDriveList(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"), task, source, q.Get("sources") == "1", q.Get("folder"), q.Get("after"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// leaseDriveText reads a stretch of one of the attempt's repo's Drive files' text, for the engine's docs tools.
func leaseDriveText(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	task, okTask := queryInt(q, "task", false)
	issue, okIssue := queryInt(q, "issue", false)
	if !ok || !okTask || !okIssue || q.Get("path") == "" && task == 0 && issue == 0 { // past work is read by task or issue alone
		writeInvalidQuery(w)
		return
	}
	source, ok := querySource(w, q)
	if !ok {
		return
	}
	var t *agent.DriveText
	var err error
	if q.Get("scope") == agent.DriveScopeRepos || q.Get("repo") != "" { // another repo's past task
		t, err = anorak_service.AgentLeaseHistoryReposText(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"), q.Get("repo"), task, source, issue, q.Get("history") == "1", q.Get("path"), q.Get("pages"), q.Get("next"))
	} else {
		t, err = anorak_service.AgentLeaseDriveText(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"), task, source, issue, q.Get("sources") == "1", q.Get("history") == "1", q.Get("path"), q.Get("pages"), q.Get("next"))
	}
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// leaseDriveFile streams the latest revision of one of the attempt's repo's Drive files, or of a task's artifact, for
// the engine's docs_fetch.
func leaseDriveFile(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	task, okTask := queryInt(q, "task", false)
	if !ok || !okTask || q.Get("path") == "" || q.Has("scope") && q.Get("scope") != "repo" || q.Has("source") { // a person's own Drive and outside sources are never fetched
		writeInvalidQuery(w)
		return
	}
	doc, rev, f, err := anorak_service.OpenAgentLeaseDriveFile(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, task, q.Get("path"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	h.Set(agent.DriveFileSizeHeader, strconv.FormatInt(rev.Size, 10))
	h.Set(agent.DriveFileSHA256Header, rev.SHA256)
	h.Set(agent.DriveFileRevisionHeader, strconv.FormatInt(rev.ID, 10))
	h.Set(agent.DriveFileTypeHeader, rev.MediaType)
	h.Set(agent.DriveFilePathHeader, url.PathEscape(doc.Path().String()))
	w.WriteHeader(http.StatusOK)
	if n, err := io.Copy(w, io.LimitReader(f, rev.Size)); err != nil || n != rev.Size {
		return // a cut body: the host keeps nothing without the end
	}
	if anorak_service.AgentLeaseDriveStillReadable(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, task) == nil {
		_, _ = io.WriteString(w, agent.DriveFileEnd)
	}
}

// leasePublishArtifact takes one of the turn's artifacts, its bytes as the body, for the engine's publish_artifact.
func leasePublishArtifact(w http.ResponseWriter, req *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(artifactUploadDeadline))
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	size, err := strconv.ParseInt(req.Header.Get(agent.ArtifactSizeHeader), 10, 64)
	if !ok || err != nil || size < 0 || q.Get("name") == "" {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "give gen, name and the body's size in bytes as " + agent.ArtifactSizeHeader})
		return
	}
	answer, err := anorak_service.AgentLeasePublishArtifact(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, anorak_service.AgentArtifactPublish{
		Name: q.Get("name"), Title: q.Get("title"), Size: size, Body: req.Body, SHA256: q.Get(agent.CardContentSHA256),
	})
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseDriveState reads what a path of the Drive holds, for the card of a Drive write tool.
func leaseDriveState(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	task, okTask := queryInt(q, "task", false)
	deleted, okDeleted := queryInt(q, "deleted", false)
	if !ok || !okTask || !okDeleted || q.Get("path") == "" && deleted == 0 {
		writeInvalidQuery(w)
		return
	}
	state, err := anorak_service.AgentLeaseDriveState(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"), task, deleted, q.Get("path"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

// leaseDriveDeleted lists the Drive's Deleted files, for docs_list.
func leaseDriveDeleted(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	list, err := anorak_service.AgentLeaseDriveDeleted(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// leaseDriveWrite takes a Drive file's new content, its bytes as the body, for the engine's docs_write.
func leaseDriveWrite(w http.ResponseWriter, req *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(artifactUploadDeadline))
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	base, okBase := queryInt(q, "base_revision", false)
	size, err := strconv.ParseInt(req.Header.Get(agent.DriveFileSizeHeader), 10, 64)
	if !ok || !okBase || err != nil || size < 0 || q.Get("path") == "" {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "give gen, path and the body's size in bytes as " + agent.DriveFileSizeHeader})
		return
	}
	answer, err := anorak_service.AgentLeaseDriveWrite(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, anorak_service.AgentDriveWrite{
		Scope: q.Get("scope"), Path: q.Get("path"), BaseRevision: base, CreateOnly: q.Get("new") == "1", Size: size, Body: req.Body, SHA256: q.Get(agent.CardContentSHA256),
	})
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseDriveChange makes one of the turn's Drive changes, for the engine's Drive write tools.
func leaseDriveChange(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var c agent.DriveChange
	if !decode(w, req, &c) {
		return
	}
	answer, err := anorak_service.AgentLeaseDriveChange(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, c)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseCreateIssue creates an issue for the engine's create_issue, as the turn's driver.
func leaseCreateIssue(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "give gen"})
		return
	}
	var in agent.IssueCreate
	if !decodeUpTo(w, req, &in, 8*agent.MaxNewIssueBody) { // room for the body's JSON escapes
		return
	}
	answer, err := anorak_service.AgentLeaseCreateIssue(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseSetMergeOrder sets the task's merge order, for the agent's set_merge_order.
func leaseSetMergeOrder(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.MergeOrderSet
	if !decodeUpTo(w, req, &in, 16*1024) {
		return
	}
	answer, err := anorak_service.AgentLeaseSetMergeOrder(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseAddRepo adds a repo to the task, for the agent's add_repo the driver allowed on its card.
func leaseAddRepo(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.AddRepoCall
	if !decodeUpTo(w, req, &in, 16*1024) {
		return
	}
	answer, err := anorak_service.AgentLeaseAddRepo(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseRepos answers the attempt's added repos as the server holds them, for a host resuming it.
func leaseRepos(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	answer, err := anorak_service.AgentLeaseRepos(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseDriveSearch searches the attempt's repo's Drive, for the engine's docs tools.
func leaseDriveSearch(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	after, okAfter := queryInt(q, "after", false)
	if !ok || !okAfter {
		writeInvalidQuery(w)
		return
	}
	source, ok := querySource(w, q)
	if !ok {
		return
	}
	var res *agent.DriveSearch
	var err error
	if q.Get("scope") == agent.DriveScopeRepos || q.Get("repo") != "" { // past tasks of other repos
		res, err = anorak_service.AgentLeaseHistoryReposSearch(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"), q.Get("repo"), source, q.Get("in"), q.Get("q"), int(after), q.Get("history") == "1")
	} else {
		res, err = anorak_service.AgentLeaseDriveSearch(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("scope"), source, q.Get("in"), q.Get("q"), int(after), q.Get("artifacts") == "1", q.Get("sources") == "1", q.Get("history") == "1")
	}
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// leasePipelines lists the attempt's repo's pipelines, for the engine's pipeline tools.
func leasePipelines(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	list, err := anorak_service.AgentLeasePipelines(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// leasePipeline reads one of the attempt's repo's pipelines, for the engine's pipeline tools.
func leasePipeline(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	p, err := anorak_service.AgentLeasePipeline(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// leasePipelineRuns lists one of the attempt's repo's pipelines' latest runs, for the engine's pipeline tools.
func leasePipelineRuns(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	limit, limitOK := queryInt(q, "limit", false)
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !ok || !limitOK || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	list, err := anorak_service.AgentLeasePipelineRuns(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, int(limit))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// leasePipelineRun reads one of the attempt's repo's runs, for the engine's pipeline tools.
func leasePipelineRun(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	id, err := strconv.ParseInt(chi.URLParam(req, "run_id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	run, err := anorak_service.AgentLeasePipelineRun(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// leaseNodeTool answers one call of a node turn's Anorak tool.
func leaseNodeTool(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body agent.NodeToolCall
	if !decodeUpTo(w, req, &body, maxNodeStepBytes) {
		return
	}
	answer, err := anorak_service.AgentLeaseNodeTool(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, chi.URLParam(req, "name"), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leasePersonalMCP lists the tools of the attempt's driver's own MCP connections.
func leasePersonalMCP(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	listing, err := anorak_service.AgentLeasePersonalMCP(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, listing)
}

// leasePersonalMCPCall answers a call of one of those tools, as the driver.
func leasePersonalMCPCall(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body agent.PersonalMCPCall
	if !decodeUpTo(w, req, &body, maxNodeStepBytes) {
		return
	}
	answer, err := anorak_service.AgentLeasePersonalMCPCall(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, chi.URLParam(req, "name"), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseNodeMCPEnv answers a host starting one of its node turn's program servers with the program's environment.
func leaseNodeMCPEnv(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	resp, err := anorak_service.AgentLeaseNodeMCPEnv(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, chi.URLParam(req, "server"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// leasePipelineRunPreview answers what a manual run of a pipeline would run now, for run_pipeline's approval card.
func leasePipelineRunPreview(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	p, err := anorak_service.AgentLeasePipelineRunPreview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, q.Get("ref"), q.Get("ci_ref"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// leaseRunPipeline starts the manual run the driver approved through run_pipeline's card.
func leaseRunPipeline(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	var body agent.PipelineRunRequest
	if !decodeUpTo(w, req, &body, 64*1024) {
		return
	}
	started, err := anorak_service.AgentLeaseRunPipeline(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, started)
}

// leaseDraftRunPreview answers what trying a pipeline of the task's draft would run, for run_pipeline's card.
func leaseDraftRunPreview(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	p, err := anorak_service.AgentLeaseDraftRunPreview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("repo"), q.Get("file"), q.Get("ref"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// leaseRunDraft tries the pipeline of the task's draft the driver approved through run_pipeline's card.
func leaseRunDraft(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body agent.DraftRunRequest
	if !decodeUpTo(w, req, &body, 64*1024) {
		return
	}
	started, err := anorak_service.AgentLeaseRunDraft(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, started)
}

// pipelineChangeQuery is the attempt's generation, the version the driver approved the change at and the pipeline's id.
func pipelineChangeQuery(w http.ResponseWriter, req *http.Request) (gen, expect, id int64, ok bool) {
	q := req.URL.Query()
	gen, okGen := queryInt(q, "gen", true)
	expect, okExpect := queryInt(q, "expect", false) // a new pipeline is at version 0
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !okGen || !okExpect || !q.Has("expect") || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return 0, 0, 0, false
	}
	return gen, expect, id, true
}

func writePipeline(w http.ResponseWriter, req *http.Request, p *agent.Pipeline, err error) {
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// leaseRemovePipelineTrigger removes one of a pipeline's triggers, for the engine's pipeline tool the driver approved
// with the pipeline at version expect, as the other changes below.
func leaseRemovePipelineTrigger(w http.ResponseWriter, req *http.Request) {
	if gen, expect, id, ok := pipelineChangeQuery(w, req); ok {
		p, err := anorak_service.AgentLeaseRemovePipelineTrigger(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, chi.URLParam(req, "type"), expect)
		writePipeline(w, req, p, err)
	}
}

func leaseAddPipelineTrigger(w http.ResponseWriter, req *http.Request) {
	var body agent.PipelineTriggerAddition
	if gen, expect, id, ok := pipelineChangeQuery(w, req); ok && decodeUpTo(w, req, &body, 64*1024) {
		p, err := anorak_service.AgentLeaseAddPipelineTrigger(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, body, expect)
		writePipeline(w, req, p, err)
	}
}

func leaseUpdatePipelineTrigger(w http.ResponseWriter, req *http.Request) {
	var settings map[string]json.Value
	if gen, expect, id, ok := pipelineChangeQuery(w, req); ok && decodeUpTo(w, req, &settings, 64*1024) {
		p, err := anorak_service.AgentLeaseUpdatePipelineTrigger(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, chi.URLParam(req, "type"), settings, expect)
		writePipeline(w, req, p, err)
	}
}

func leaseUpdatePipeline(w http.ResponseWriter, req *http.Request) {
	var fields map[string]json.Value
	if gen, expect, id, ok := pipelineChangeQuery(w, req); ok && decodeUpTo(w, req, &fields, 64*1024) {
		p, err := anorak_service.AgentLeaseUpdatePipeline(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id, fields, expect)
		writePipeline(w, req, p, err)
	}
}

// leaseCreatePipeline validates (check=1) or creates the pipeline create_pipeline was given, a creation only from the CI
// repository expect_repo its approval card named.
func leaseCreatePipeline(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	check, expectRepo := q.Get("check") == "1", q.Get("expect_repo")
	if !ok || !check && expectRepo == "" {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "gen must be a positive integer, and a creation needs expect_repo"})
		return
	}
	var raw map[string]json.Value
	if !decodeUpTo(w, req, &raw, 64*1024) {
		return
	}
	checked, p, err := anorak_service.AgentLeaseCreatePipeline(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, raw, check, expectRepo)
	switch {
	case err != nil:
		writeError(w, req, err)
	case check:
		writeJSON(w, http.StatusOK, checked)
	default:
		writeJSON(w, http.StatusCreated, p)
	}
}

// leaseStartCIBranch makes the task's branch in a linked CI repo, or answers the one it made before.
func leaseStartCIBranch(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in struct {
		Repo string `json:"repo"`
	}
	if !decodeUpTo(w, req, &in, 4*1024) {
		return
	}
	b, err := anorak_service.AgentLeaseStartCIBranch(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in.Repo)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// leaseProposeCIChange checks (check=1) or opens the pull request of the task's branch in a linked CI repo, which its
// approval card showed.
func leaseProposeCIChange(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in struct {
		Repo  string `json:"repo"`
		Title string `json:"title"`
		At    string `json:"at"`
	}
	if !decodeUpTo(w, req, &in, 8*1024) {
		return
	}
	check := q.Get("check") == "1"
	c, pr, err := anorak_service.AgentLeaseProposeCIChange(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in.Repo, in.Title, in.At, check)
	switch {
	case err != nil:
		writeError(w, req, err)
	case check:
		writeJSON(w, http.StatusOK, c)
	default:
		writeJSON(w, http.StatusCreated, pr)
	}
}

// leaseMergeCIChange checks (check=1) or merges the pull request of the task's branch in a linked CI repo, at the head
// its approval card showed.
func leaseMergeCIChange(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in struct {
		Repo string `json:"repo"`
		agent.CIMergeCard
	}
	if !decodeUpTo(w, req, &in, 4*1024) {
		return
	}
	check := q.Get("check") == "1"
	c, pr, err := anorak_service.AgentLeaseMergeCIChange(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in.Repo, in.CIMergeCard, check)
	switch {
	case err != nil:
		writeError(w, req, err)
	case check:
		writeJSON(w, http.StatusOK, c)
	default:
		writeJSON(w, http.StatusOK, pr)
	}
}

// leasePermissionAsk checks (check=1) an ask_permission request and answers its card, or makes the request the card
// allowed and answers its status and body.
func leasePermissionAsk(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.PermissionCall
	if !decodeUpTo(w, req, &in, 2*agent.MaxPermissionBody+16*1024) {
		return
	}
	if q.Get("check") == "1" {
		c, err := anorak_service.AgentLeaseCheckPermissionAsk(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in.PermissionAskInput)
		if err != nil {
			writeError(w, req, err)
			return
		}
		writeJSON(w, http.StatusOK, c)
		return
	}
	res, err := anorak_service.AgentLeasePermissionAsk(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// leaseToolCard makes the card of a runner tool's call: its words and the request the call sends, pinned and sealed.
func leaseToolCard(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var ask agent.ToolCardAsk
	if !decodeUpTo(w, req, &ask, maxNodeStepBytes) {
		return
	}
	card, err := anorak_service.AgentLeaseToolCard(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, ask)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, card)
}

// leaseRunnerTemplates answers list_runner_templates.
func leaseRunnerTemplates(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	fleet, err := anorak_service.AgentLeaseRunnerTemplates(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("template"), q.Get("draft") == "1")
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, fleet)
}

// leaseWriteRunnerDraft answers draft_runner_template: a write into the task's own fleet draft.
func leaseWriteRunnerDraft(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.RunnerDraftWrite
	if !decodeUpTo(w, req, &in, 1024*1024) {
		return
	}
	d, err := anorak_service.AgentLeaseWriteRunnerDraft(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, &in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// leaseProposeRunnerChange puts the task's fleet draft up for promotion at the head its approval card showed.
func leaseProposeRunnerChange(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.RunnerChange
	if !decodeUpTo(w, req, &in, 64*1024) {
		return
	}
	ready, err := anorak_service.AgentLeaseProposeRunnerChange(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, &in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, ready)
}

// leaseAttachment streams one of the attempt's task's attachments, for the engine.
func leaseAttachment(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	a, err := anorak_service.AgentLeaseAttachment(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, chi.URLParam(req, "uuid"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	f, err := storage.Attachments.Open(a.RelativePath())
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusNotFound, agent.ProtocolError{Code: "not_found", Message: "the attachment's file is gone"})
		return
	} else if err != nil {
		writeError(w, req, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

// memorySnapshot is the notes of the turn's person as the attempt starts, see agent.MemorySnapshot.
func memorySnapshot(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	snapshot, err := anorak_service.AgentLeaseMemory(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

// memoryCall answers the memory tool, see agent.MemoryRequest.
func memoryCall(w http.ResponseWriter, req *http.Request) {
	var body agent.MemoryRequest
	if !decodeUpTo(w, req, &body, 64*1024) {
		return
	}
	answer, err := anorak_service.AgentLeaseMemoryCall(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// reviewConversation pages through the attempt's turn for its background review, see agent.MemoryReview.
func reviewConversation(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, okAfter := queryInt(q, "after", false)
	limit, okLimit := queryInt(q, "limit", false)
	if !okAfter || !okLimit {
		writeInvalidQuery(w)
		return
	}
	page, err := anorak_service.AgentReviewConversation(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), after, int(limit))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func reviewMemory(w http.ResponseWriter, req *http.Request) {
	snapshot, err := anorak_service.AgentReviewMemory(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

// reviewMemoryCall answers the review's memory tool, see agent.MemoryRequest; its gen is ignored.
func reviewMemoryCall(w http.ResponseWriter, req *http.Request) {
	var body agent.MemoryRequest
	if !decodeUpTo(w, req, &body, 64*1024) {
		return
	}
	answer, err := anorak_service.AgentReviewMemoryCall(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

func reviewDone(w http.ResponseWriter, req *http.Request) {
	if err := anorak_service.EndAgentReview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt")); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// queryInt reads a query value that must be a non-negative integer, and positive when required; absent is 0.
func queryInt(q url.Values, name string, required bool) (int64, bool) {
	s := q.Get(name)
	if s == "" {
		return 0, !required
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0 && (n > 0 || !required)
}

// querySource reads a docs call's source, an outside source's number, 0 when it names none; anything else is refused.
func querySource(w http.ResponseWriter, q url.Values) (int64, bool) {
	if !q.Has("source") {
		return 0, true
	}
	n, err := strconv.ParseInt(q.Get("source"), 10, 64)
	if err != nil || n <= 0 {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "give source as an outside source's number a docs answer or the tool description gave"})
		return 0, false
	}
	return n, true
}

func writeInvalidQuery(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "gen must be a positive integer, and before, limit, expect and the ID non-negative integers"})
}

// savedWork lists the saved work an attempt's credential owner may see, see agent.SavedWork.
func savedWork(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, okGen := queryInt(q, "gen", true)
	before, okBefore := queryInt(q, "before", false)
	limit, okLimit := queryInt(q, "limit", false)
	if !okGen || !okBefore || !okLimit {
		writeInvalidQuery(w)
		return
	}
	page, err := anorak_service.AgentLeaseSavedWork(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, before, int(min(limit, 1024)))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// fetchSavedWork streams one saved work an attempt's credential owner may see, see serveSavedWork.
func fetchSavedWork(w http.ResponseWriter, req *http.Request) {
	gen, okGen := queryInt(req.URL.Query(), "gen", true)
	id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
	if !okGen || err != nil || id <= 0 {
		writeInvalidQuery(w)
		return
	}
	meta, bundle, still, err := anorak_service.OpenAgentLeaseSavedWork(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, id)
	if err != nil {
		writeError(w, req, err)
		return
	}
	defer bundle.Close()
	serveSavedWork(w, req, meta, bundle, still)
}

// serveSavedWork answers a fetched save, see agent.SavedWorkMetadata. Once the answer started, a failure, the
// deadline, or still not passing in time after the bundle cuts it without its closing boundary. The deadline is the
// connection's, which also ends a write blocked on a host that stopped reading; net/http clears it after the answer.
func serveSavedWork(w http.ResponseWriter, req *http.Request, meta *agent.SavedWorkMetadata, bundle io.Reader, still func(context.Context) error) {
	metadata, err := json.Marshal(meta)
	if err == nil {
		err = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(anorak_service.AgentSaveFetchDeadline))
	}
	if err != nil {
		writeError(w, req, err)
		return
	}
	mw := multipart.NewWriter(w)
	h := w.Header()
	h.Set("Content-Type", mw.FormDataContentType())
	h.Set(agent.SaveSizeHeader, strconv.FormatInt(meta.Size, 10))
	h.Set(agent.SaveChecksumHeader, meta.Checksum)
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Accept-Ranges", "none")
	w.WriteHeader(http.StatusOK)
	err = writeSavedWork(mw, metadata, meta, bundle)
	if err == nil {
		ctx, cancel := context.WithTimeout(req.Context(), savedCheckTimeout)
		err = still(ctx)
		cancel()
	}
	if err == nil {
		err = mw.Close()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Warn("anorak runner API %s: saved work %d cut: %v", req.URL.Path, meta.ID, err)
	}
}

func writeSavedWork(mw *multipart.Writer, metadata []byte, meta *agent.SavedWorkMetadata, bundle io.Reader) error {
	part, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="` + agent.SavePartMetadata + `"`},
		"Content-Type":        {"application/json"},
	})
	if err != nil {
		return err
	}
	if _, err := part.Write(metadata); err != nil {
		return err
	}
	if part, err = mw.CreateFormFile(agent.SavePartBundle, "saved-"+strconv.FormatInt(meta.ID, 10)+".bundle"); err != nil {
		return err
	}
	n, err := io.Copy(part, io.LimitReader(bundle, meta.Size+1))
	if err == nil && n != meta.Size {
		err = fmt.Errorf("the stored bundle has %d bytes, not %d", n, meta.Size)
	}
	return err
}

// uploadSave takes one save's manifest and bundle, see agent.SaveTokenHeader.
func uploadSave(w http.ResponseWriter, req *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(anorak_service.AgentSaveUploadDeadline))
	size, _ := strconv.ParseInt(req.Header.Get(agent.SaveSizeHeader), 10, 64)
	up := anorak_service.AgentSaveUpload{
		Token:    req.Header.Get(agent.SaveTokenHeader),
		Checksum: req.Header.Get(agent.SaveChecksumHeader),
		Size:     size,
		Parts: func() ([]byte, io.Reader, error) {
			req.Body = http.MaxBytesReader(w, req.Body, min(size, setting.AnorakAgents.SavedWorkMaxSize)+agent.MaxClearedManifestBytes+64*1024)
			mr, err := req.MultipartReader()
			if err != nil {
				return nil, nil, err
			}
			part, err := mr.NextPart()
			if err != nil || part.FormName() != agent.SavePartManifest {
				return nil, nil, errors.New("the body's first part is the manifest")
			}
			manifest, err := io.ReadAll(io.LimitReader(part, agent.MaxClearedManifestBytes+1)) // a cleared save's bound, the service checks the save's own
			if err != nil || len(manifest) > agent.MaxClearedManifestBytes {
				return nil, nil, errors.New("the manifest is at most 1 MiB")
			}
			if part, err = mr.NextPart(); err != nil || part.FormName() != agent.SavePartBundle {
				return nil, nil, errors.New("the body's second part is the bundle")
			}
			return manifest, part, nil
		},
	}
	receipt, err := anorak_service.UploadAgentSave(req.Context(), runnerOf(req), chi.URLParam(req, "operation"), up)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

// freezeSaveTasks takes the tasks a save names, see agent.SaveTasks.
func freezeSaveTasks(w http.ResponseWriter, req *http.Request) {
	var body agent.SaveTasks
	if !decodeUpTo(w, req, &body, agent.MaxClearedManifestBytes) { // a cleared save names more tasks
		return
	}
	if err := anorak_service.FreezeAgentSaveTasks(req.Context(), runnerOf(req), chi.URLParam(req, "operation"), req.Header.Get(agent.SaveTokenHeader), body.Tasks); err != nil {
		writeError(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// emptySave resolves a save as having nothing to save.
func emptySave(w http.ResponseWriter, req *http.Request) {
	receipt, err := anorak_service.EmptyAgentSave(req.Context(), runnerOf(req), chi.URLParam(req, "operation"), req.Header.Get(agent.SaveTokenHeader))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

// decodeRetirement decodes a retirement call, telling a body over its limit (413) from a malformed one (422).
func decodeRetirement(w http.ResponseWriter, req *http.Request, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxHeartbeatBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeJSON(w, http.StatusRequestEntityTooLarge, agent.ProtocolError{Code: "oversized", Message: "the body is over its size limit"})
		return false
	}
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, agent.ProtocolError{Code: "invalid", Message: "the body must be JSON"})
		return false
	}
	return true
}

func retirementPage(w http.ResponseWriter, req *http.Request) {
	var body agent.RetirementPage
	if !decodeRetirement(w, req, &body) {
		return
	}
	progress, err := anorak_service.ReceiveRetirementPage(req.Context(), runnerOf(req), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, progress)
}

func retirementRemoved(w http.ResponseWriter, req *http.Request) {
	var body agent.RetirementRemovals
	if !decodeRetirement(w, req, &body) {
		return
	}
	progress, err := anorak_service.AcknowledgeRetirementRemovals(req.Context(), runnerOf(req), &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, progress)
}

// leaseStartApp makes the run of the agent's start_app, which the host then starts.
func leaseStartApp(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.AppStartRequest
	if !decodeUpTo(w, req, &in, 4*agent.MaxAppCommand) { // room for the command's JSON escapes
		return
	}
	answer, err := anorak_service.AgentLeaseStartApp(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseReportApp takes the host's word on a run start_app made: how it stands, or how it ended.
func leaseReportApp(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var in agent.AppReport
	if !decodeUpTo(w, req, &in, 4*1024) {
		return
	}
	answer, err := anorak_service.AgentLeaseReportApp(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, chi.URLParam(req, "run"), in)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// leaseAppStatus answers the task's app run as the server has it, for app_status.
func leaseAppStatus(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	answer, err := anorak_service.AgentLeaseAppStatus(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}
