// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"sync"
	"testing"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/test"
	notify_service "gitea.dev/services/notify"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureWriter is modeled on modules/log's own internal test helper
// (dummyWriter in logger_test.go), built only from modules/log's exported
// API so no change to modules/log is needed.
type captureWriter struct {
	*log.EventWriterBaseImpl

	mu   sync.Mutex
	logs []string
}

func (w *captureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.logs = append(w.logs, string(p))
	return len(p), nil
}

func (w *captureWriter) Close() error { return nil }

func (w *captureWriter) FetchLogs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	logs := w.logs
	w.logs = nil
	return logs
}

func newCaptureWriter(name string) *captureWriter {
	w := &captureWriter{
		EventWriterBaseImpl: log.NewEventWriterBase(name, "anorak-test-capture", log.WriterMode{Level: log.INFO, Flags: log.FlagsFromBits(0)}),
	}
	w.Base().OutputWriteCloser = w
	return w
}

// TestInit_RegistersNotifier proves that calling Init() makes the anorak
// notifier actually receive events dispatched through the real
// notify_service package-level API, not just that the method compiles.
func TestInit_RegistersNotifier(t *testing.T) {
	defer test.MockVariableValue(&registerRecoverRunsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerScheduleTriggersTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepAgentSavesTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepNodeRunAsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepMCPConnectionsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerPurgeBinsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepUnsavedTask, func() error { return nil })()
	defer test.MockVariableValue(&registerShareChecksTask, func() error { return nil })()
	defer test.MockVariableValue(&registerUpstreamPullsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerReconcileAgentsTask, func() error { return nil })()
	defer test.MockVariableValue(&addAgentsUnitToEveryRepo, func(context.Context) error { return nil })()
	defer test.MockVariableValue(&registerEndForgottenTurnsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerMigrateAgentJournalsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerBackfillAgentInboxTask, func() error { return nil })()
	defer test.MockVariableValue(&registerBackfillAgentTitlesTask, func() error { return nil })()
	defer test.MockVariableValue(&registerFillAgentTokenUsageTask, func() error { return nil })()
	defer test.MockVariableValue(&registerReportJournalMemoryTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepAppEventsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepSharedMemoryTask, func() error { return nil })()
	defer test.MockVariableValue(&registerSweepAgentTitleJobsTask, func() error { return nil })()
	defer test.MockVariableValue(&registerCheckModelServersTask, func() error { return nil })()
	defer test.MockVariableValue(&registerACPListTask, func() error { return nil })()
	defer test.MockVariableValue(&registerCheckMemberUsesTask, func() error { return nil })()
	defer test.MockVariableValue(&initDocsSearch, func(context.Context) error { return nil })()
	defer test.MockVariableValue(&initDocsSources, func(context.Context) error { return nil })()
	require.NoError(t, Init(t.Context()))

	logger := log.GetManager().GetLogger(log.DEFAULT)
	cw := newCaptureWriter("anorak-test-capture")
	logger.AddWriters(cw)

	repo := &repo_model.Repository{OwnerName: "owner", Name: "repo"}
	pusher := &user_model.User{Name: "pusher"}
	opts := &repository.PushUpdateOptions{
		RefFullName: git.RefNameFromBranch("main"),
		OldCommitID: "old-sha",
		NewCommitID: "new-sha",
	}

	notify_service.PushCommits(t.Context(), pusher, repo, opts, repository.NewPushCommits())

	// RemoveWriter blocks until this writer's queue is drained, giving a
	// deterministic sync point instead of a sleep/poll.
	require.NoError(t, logger.RemoveWriter("anorak-test-capture"))

	var found bool
	for _, line := range cw.FetchLogs() {
		if strings.Contains(line, "[anorak] event=PushCommits") &&
			strings.Contains(line, "repo=owner/repo") &&
			strings.Contains(line, "old_sha=old-sha") &&
			strings.Contains(line, "new_sha=new-sha") &&
			strings.Contains(line, "pusher=pusher") {
			found = true
			break
		}
	}
	assert.True(t, found, "expected anorak notifier to log the dispatched PushCommits event")
}
