// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"time"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"
)

// staleStart is how long a run may take to insert its Actions run before it counts as stuck. It takes seconds.
const staleStart = 10 * time.Minute

// registerRecoverRunsTask is replaced in tests, which load no locale for the task's name.
var registerRecoverRunsTask = func() error {
	return cron.RegisterTask("anorak_recover_runs", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return RecoverRuns(ctx) })
}

// RecoverRuns finds runs left running after a restart or a missed notification. One with its Actions run is advanced,
// which ends it when that has finished, and one that never finished starting is failed, to be re-run.
func RecoverRuns(ctx context.Context) error {
	runs, err := anorak_model.ListRunningRuns(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		files, err := anorak_model.ListRunFiles(ctx, run.ID)
		if err != nil {
			return err
		}
		if _, err := runFile(run.Stages); len(files) > 0 || err != nil {
			advanceRun(ctx, run.ID) // also fails an older stage-line run
			continue
		}
		if time.Since(run.UpdatedUnix.AsTime()) < staleStart {
			continue
		}
		log.Warn("%s run %d has no Actions run since %s", logPrefix, run.ID, run.UpdatedUnix)
		finishRun(ctx, run.ID, anorak_model.RunFailure, "it did not finish starting; re-run it")
	}
	return nil
}
