// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"net/http"
	"net/url"
	"strings"

	anorak_service "gitea.dev/services/anorak"

	"github.com/go-chi/chi/v5"
)

// leaseListUnsaved lists the driver's unsaved changes in a pipeline repository.
func leaseListUnsaved(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	list, err := anorak_service.AgentLeaseListUnsaved(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("repo"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// leaseReadUnsaved reads the driver's unsaved changes to one pipeline.
func leaseReadUnsaved(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	gen, ok := queryInt(q, "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	u, err := anorak_service.AgentLeaseReadUnsaved(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, q.Get("repo"), q.Get("path"))
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// leaseCheckUnsaved says what saving some of the driver's unsaved changes would do.
func leaseCheckUnsaved(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	var body anorak_service.UnsavedLeaseBody
	if !decodeUpTo(w, req, &body, 64*1024) {
		return
	}
	c, err := anorak_service.AgentLeaseCheckUnsaved(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// leaseUnsavedWrite is one of the unsaved-change writes, by its path, once the driver's settings or card let it.
func leaseUnsavedWrite(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	_, path, _ := strings.Cut(req.URL.EscapedPath(), "/leases/"+url.PathEscape(chi.URLParam(req, "attempt")))
	tool, ok := anorak_service.UnsavedWriteTool(path)
	if !ok {
		http.NotFound(w, req)
		return
	}
	var body anorak_service.UnsavedLeaseBody
	if !decodeUpTo(w, req, &body, anorak_service.MaxUnsavedBody) {
		return
	}
	out, err := anorak_service.AgentLeaseUnsavedWrite(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen, tool, &body)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
