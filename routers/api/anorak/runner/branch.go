// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"net/http"

	anorak_service "gitea.dev/services/anorak"

	"github.com/go-chi/chi/v5"
)

// leaseBranch answers where the task's branch stands, see agent.LeaseBranch.
func leaseBranch(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	branch, err := anorak_service.AgentLeaseBranch(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), gen)
	if err != nil {
		writeError(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, branch)
}
