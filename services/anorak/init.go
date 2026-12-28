// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/anorak/builtin"
	anorak_runners "gitea.dev/services/anorak/runners"
	notify_service "gitea.dev/services/notify"
)

// Init registers the anorak notifier and the task that recovers stuck runs. Called once from routers/init.go during InitWebInstalled.
func Init(ctx context.Context) error {
	if err := loadUnreadSince(ctx); err != nil { // before anything projects a task
		return err
	}
	if err := initAgents(); err != nil {
		return err
	}
	if err := LoadVoiceTypingINI(); err != nil {
		return err
	}
	if err := initEpicCards(ctx); err != nil {
		return err
	}
	if err := initEpicPilot(ctx); err != nil {
		return err
	}
	if err := initMergeAll(ctx); err != nil {
		return err
	}
	if err := initPullReviews(ctx); err != nil {
		return err
	}
	if err := initPullFixes(ctx); err != nil {
		return err
	}
	if err := initPublishLanding(ctx); err != nil {
		return err
	}
	if err := initPublish(graceful.GetManager().ShutdownContext()); err != nil {
		return err
	}
	dropWikiFromDefaultUnits()
	if err := addAgentsUnitToEveryRepo(ctx); err != nil {
		return err
	}
	if err := registerReconcileAgentsTask(); err != nil { // also while agents are off, as an admin can turn them on at any time
		return err
	}
	if err := registerUpstreamPullsTask(); err != nil {
		return err
	}
	if err := registerSweepAgentSavesTask(); err != nil { // a deleted repo's saved work goes also while agents are off
		return err
	}
	if err := registerMigrateAgentJournalsTask(); err != nil { // as do journals into their stores
		return err
	}
	if err := registerBackfillAgentInboxTask(); err != nil {
		return err
	}
	if err := registerBackfillAgentTitlesTask(); err != nil {
		return err
	}
	if err := registerFillAgentTokenUsageTask(); err != nil {
		return err
	}
	if err := registerReportJournalMemoryTask(); err != nil {
		return err
	}
	if err := registerSweepAppEventsTask(); err != nil {
		return err
	}
	if err := registerSweepSharedMemoryTask(); err != nil {
		return err
	}
	if err := registerSweepAgentTitleJobsTask(); err != nil {
		return err
	}
	if err := registerCheckModelServersTask(); err != nil {
		return err
	}
	if err := registerACPListTask(); err != nil {
		return err
	}
	if err := registerEndForgottenTurnsTask(); err != nil { // as do a forgotten host's turns
		return err
	}
	if err := registerCheckMemberUsesTask(); err != nil {
		return err
	}
	if err := anorak_model.DropPublishedPipelines(ctx); err != nil {
		return err
	}
	if err := anorak_model.DropPreviewPorts(ctx); err != nil {
		return err
	}
	if err := NormalizeOwnStores(ctx); err != nil {
		return err
	}
	if err := DropImplicitCILinks(ctx); err != nil { // after the store is known, whose link stays
		return err
	}
	if err := SeedLinkSyncs(ctx); err != nil { // before the first sync, which follows renames from these commits
		return err
	}
	ConvertOwnStores(ctx)        // after both above, which read each store's code repo; a store that fails stays one until the next start
	MoveFleetIntoHiddenRepo(ctx) // before the fleet's runners and merges start; a failure leaves the old repo working
	if err := FollowProductionForNamedBranches(ctx); err != nil {
		return err
	}
	if err := anorak_model.RetirePersonalAgentHosts(ctx); err != nil {
		return err
	}
	if err := renameRequiredStatuses(ctx); err != nil {
		return err
	}
	if err := anorak_model.BackfillRunPipelinePaths(ctx); err != nil {
		return err
	}
	if err := anorak_model.BackfillNodeRunAsOKRefs(ctx); err != nil {
		return err
	}
	if err := BackfillScheduleNext(ctx); err != nil {
		return err
	}
	if err := StartDriveTriggers(ctx); err != nil {
		return err
	}
	if err := ConvertModelLists(ctx); err != nil {
		return err
	}
	if err := BackfillTaskAgents(ctx); err != nil {
		return err
	}
	if err := anorak_model.DeleteOrphanTaskPolicies(ctx); err != nil {
		return err
	}
	if err := anorak_model.DropOldConnectionIndex(ctx); err != nil {
		return err
	}
	if err := LoadACPAgents(ctx); err != nil {
		log.Error("%s agents from the ACP list: %v", logPrefix, err) // a bad row mustn't stop the server
	}
	if err := registerRecoverRunsTask(); err != nil {
		return err
	}
	if err := registerScheduleTriggersTask(); err != nil {
		return err
	}
	if err := registerSweepNodeRunAsTask(); err != nil {
		return err
	}
	if err := registerSweepMCPConnectionsTask(); err != nil {
		return err
	}
	if err := registerPurgeBinsTask(); err != nil {
		return err
	}
	if err := registerSweepUnsavedTask(); err != nil {
		return err
	}
	if err := registerShareChecksTask(); err != nil {
		return err
	}
	actions_service.PinnedNeeds, actions_service.PinnedInputs, actions_service.HoldApproval = pinnedNeeds, pinnedInputs, holdNodeTestApproval
	actions_service.ConcurrencyPrefix = concurrencyPrefix
	if err := initDocsSearch(graceful.GetManager().ShutdownContext()); err != nil {
		return err
	}
	if err := initDriveCopy(graceful.GetManager().ShutdownContext()); err != nil {
		return err
	}
	if err := initDocsSources(graceful.GetManager().ShutdownContext()); err != nil {
		return err
	}
	if setting.Actions.Enabled {
		if _, err := actions_model.EnsureBuiltinRunner(ctx); err != nil {
			return err
		}
		builtin.RegisterExecutor(pipeline.KindAgent, nodeExecutor{})
		builtin.RegisterExecutor(pipeline.KindPrompt, promptExecutor{})
		builtin.RegisterExecutor(pipeline.KindApproval, approvalExecutor{})
		builtin.RegisterExecutor(pipeline.KindTool, toolExecutor{})
		builtin.ReadNodeFile = readRunNodeFile
		builtin.Start(graceful.GetManager().ShutdownContext())
	}
	notify_service.RegisterNotifier(NewNotifier())
	if err := anorak_runners.FenceOldContainers(ctx); err != nil {
		return err
	}
	// in the background, as the account's user manager may still be starting after a reboot
	go anorak_runners.Reconcile(graceful.GetManager().ShutdownContext())
	go ApplyPendingFleetMerges(graceful.GetManager().ShutdownContext())
	anorak_runners.ExportImage = exportSlotImage
	anorak_runners.ExportTrialImage = exportTrialImage
	anorak_runners.CancelJob = cancelTrialJob
	anorak_runners.StartFleet(graceful.GetManager().ShutdownContext())
	StartPeople(graceful.GetManager().ShutdownContext())
	StartFleetBuilds(graceful.GetManager().ShutdownContext())
	StartFleetTrials(graceful.GetManager().ShutdownContext())
	return nil
}
