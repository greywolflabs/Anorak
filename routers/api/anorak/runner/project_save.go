// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"

	"github.com/go-chi/chi/v5"
)

// leaseSaveTurn takes a same-files Work turn's save, which ends the turn (docs/anorak/agents.md, "Same files: the save").
func leaseSaveTurn(w http.ResponseWriter, req *http.Request) {
	gen, ok := queryInt(req.URL.Query(), "gen", true)
	if !ok {
		writeInvalidQuery(w)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(anorak_service.AgentSaveUploadDeadline))
	size, _ := strconv.ParseInt(req.Header.Get(agent.SaveSizeHeader), 10, 64)
	call := anorak_service.TurnSaveCall{
		Gen:      gen,
		Size:     size,
		Checksum: req.Header.Get(agent.SaveChecksumHeader),
		Parts: func() ([]byte, []byte, io.Reader, error) {
			req.Body = http.MaxBytesReader(w, req.Body, min(size, setting.AnorakAgents.SavedWorkMaxSize)+agent.MaxTurnSaveMetaBytes+agent.MaxEventBytes+64*1024)
			mr, err := req.MultipartReader()
			if err != nil {
				return nil, nil, nil, err
			}
			read := func(name string, limit int64) ([]byte, error) {
				part, err := mr.NextPart()
				if err != nil || part.FormName() != name {
					return nil, errors.New("the body's parts are metadata, completed and bundle, in that order")
				}
				b, err := io.ReadAll(io.LimitReader(part, limit+1))
				if err == nil && int64(len(b)) > limit {
					err = errors.New("the " + name + " part is over its size limit")
				}
				return b, err
			}
			metadata, err := read(agent.SavePartMetadata, agent.MaxTurnSaveMetaBytes)
			if err != nil {
				return nil, nil, nil, err
			}
			completed, err := read(agent.SavePartCompleted, agent.MaxEventBytes)
			if err != nil {
				return nil, nil, nil, err
			}
			part, err := mr.NextPart()
			if err != nil || part.FormName() != agent.SavePartBundle {
				return nil, nil, nil, errors.New("the body's third part is the bundle")
			}
			return metadata, completed, part, nil
		},
	}
	result, err := anorak_service.SaveProjectTurn(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), call)
	if err != nil {
		writeError(w, req, err)
		return
	}
	ended := &agent.EventBatch{Gen: gen, Events: []agent.RunnerEvent{{Kind: agent.KindTurnCompleted}}} // the save ended the turn, as its batch would
	result.Review = anorak_service.AgentMemoryReview(req.Context(), runnerOf(req), chi.URLParam(req, "attempt"), ended)
	writeJSON(w, http.StatusOK, result)
}
