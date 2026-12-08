// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package webhook serves triggers' webhook URLs: a POST to one starts its trigger. The secret URL is the only
// credential, so there is no session, and every answer is JSON.
package webhook

import (
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"

	"github.com/go-chi/chi/v5"
)

func Routes() *web.Router {
	m := web.NewRouter()
	m.Post("/{token}", call)
	return m
}

type answer struct {
	Code    string               `json:"code,omitempty"`
	Message string               `json:"message,omitempty"`
	Errors  pipeline.FieldErrors `json:"errors,omitempty"`
	Started *bool                `json:"started,omitempty"`
	RunID   int64                `json:"run_id,omitempty"`
}

func call(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	addr := clientAddr(req)
	guess, ok, wait := anorak_service.TakeWebhookGuess(addr)
	if !ok {
		tooMany(w, wait)
		return
	}
	target, err := anorak_service.FindWebhookTarget(ctx, chi.URLParam(req, "token"))
	if !errors.Is(err, anorak_service.ErrWebhookNotFound) {
		guess.Right()
	}
	switch {
	case errors.Is(err, anorak_service.ErrWebhookNotFound):
		writeJSON(w, http.StatusNotFound, answer{Code: "not_found", Message: "no trigger has this webhook URL"})
		return
	case errors.Is(err, anorak_service.ErrWebhookDisabled):
		writeJSON(w, http.StatusConflict, answer{Code: "disabled", Message: err.Error()})
		return
	case errors.Is(err, anorak_service.ErrWebhookCannotRun):
		writeJSON(w, http.StatusConflict, answer{Code: "cannot_run", Message: err.Error()})
		return
	case err != nil:
		serverError(w, err)
		return
	}
	if ok, wait := anorak_service.TakeWebhookCall(target.Trigger.ID); !ok {
		tooMany(w, wait)
		return
	}
	if req.Body == nil {
		req.Body = http.NoBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, anorak_service.MaxWebhookBody))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeJSON(w, http.StatusRequestEntityTooLarge, answer{Code: "too_large", Message: "the body may be at most 64 KiB"})
		return
	} else if err != nil {
		writeJSON(w, http.StatusBadRequest, answer{Code: "bad_body", Message: "the body couldn't be read"})
		return
	}
	res, err := anorak_service.StartWebhookRun(ctx, target, body, actionsToken(req))
	if fieldErrs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		writeJSON(w, http.StatusUnprocessableEntity, answer{Code: "invalid", Message: fieldErrs.Error(), Errors: fieldErrs})
		return
	} else if errors.Is(err, anorak_service.ErrWebhookBody) {
		writeJSON(w, http.StatusBadRequest, answer{Code: "bad_body", Message: err.Error()})
		return
	} else if err != nil {
		serverError(w, err)
		return
	}
	started := res.RunID != 0
	if !started {
		writeJSON(w, http.StatusOK, answer{Started: &started, Message: res.Reason})
		return
	}
	writeJSON(w, http.StatusAccepted, answer{Started: &started, RunID: res.RunID})
}

// clientAddr is the caller's address, the trusted proxy's forwarded one when [security] REVERSE_PROXY_TRUSTED_PROXIES
// lets ProtocolMiddlewares set it.
func clientAddr(req *http.Request) string {
	if host, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
		return host
	}
	return req.RemoteAddr
}

// actionsToken is a run's token the caller sent, as Actions jobs send GITHUB_TOKEN, so the loop guard sees that run.
func actionsToken(req *http.Request) string {
	h := req.Header.Get("Authorization")
	for _, scheme := range []string{"Bearer ", "token "} {
		if token, ok := strings.CutPrefix(h, scheme); ok {
			return strings.TrimSpace(token)
		}
	}
	return ""
}

func tooMany(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	writeJSON(w, http.StatusTooManyRequests, answer{Code: "too_many", Message: "too many calls, try again later"})
}

func serverError(w http.ResponseWriter, err error) {
	log.Error("anorak webhook call: %v", err)
	writeJSON(w, http.StatusInternalServerError, answer{Code: "error", Message: "the call couldn't be handled, see the server log"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Debug("anorak webhook answer: %v", err)
	}
}
