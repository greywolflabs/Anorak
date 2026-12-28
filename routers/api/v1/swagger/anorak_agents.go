// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// AgentTask
// swagger:response AgentTask
type swaggerResponseAgentTask struct {
	// in:body
	Body api.AgentTask `json:"body"`
}

// AgentTaskList
// swagger:response AgentTaskList
type swaggerResponseAgentTaskList struct {
	// in:body
	Body []api.AgentTask `json:"body"`
}

// AgentTaskGit
// swagger:response AgentTaskGit
type swaggerResponseAgentTaskGit struct {
	// in:body
	Body api.AgentTaskGit `json:"body"`
}

// ProjectHistory
// swagger:response ProjectHistory
type swaggerResponseProjectHistory struct {
	// in:body
	Body api.ProjectHistory `json:"body"`
}

// AgentProjectPick
// swagger:response AgentProjectPick
type swaggerResponseAgentProjectPick struct {
	// in:body
	Body api.AgentProjectPick `json:"body"`
}

// AgentTaskDiff
// swagger:response AgentTaskDiff
type swaggerResponseAgentTaskDiff struct {
	// in:body
	Body api.AgentTaskDiff `json:"body"`
}

// AgentTaskDiffFile
// swagger:response AgentTaskDiffFile
type swaggerResponseAgentTaskDiffFile struct {
	// in:body
	Body api.AgentTaskDiffFile `json:"body"`
}

// AgentEventPage
// swagger:response AgentEventPage
type swaggerResponseAgentEventPage struct {
	// in:body
	Body api.AgentEventPage `json:"body"`
}

// AgentTaskAgents
// swagger:response AgentTaskAgents
type swaggerResponseAgentTaskAgents struct {
	// in:body
	Body api.AgentTaskAgents `json:"body"`
}

// AgentSubAgentDetail
// swagger:response AgentSubAgentDetail
type swaggerResponseAgentSubAgentDetail struct {
	// in:body
	Body api.AgentSubAgentDetail `json:"body"`
}

// AgentCommandResult
// swagger:response AgentCommandResult
type swaggerResponseAgentCommandResult struct {
	// in:body
	Body api.AgentCommandResult `json:"body"`
}

// AgentIssueLinkList
// swagger:response AgentIssueLinkList
type swaggerResponseAgentIssueLinkList struct {
	// in:body
	Body []api.AgentIssueLink `json:"body"`
}

// AgentEpic
// swagger:response AgentEpic
type swaggerResponseAgentEpic struct {
	// in:body
	Body api.AgentEpic `json:"body"`
}

// AgentLinkedTaskPage
// swagger:response AgentLinkedTaskPage
type swaggerResponseAgentLinkedTaskPage struct {
	// in:body
	Body api.AgentLinkedTaskPage `json:"body"`
}

// AgentRunner
// swagger:response AgentRunner
type swaggerResponseAgentRunner struct {
	// in:body
	Body api.AgentRunner `json:"body"`
}

// AgentRunnerRetirementRecordList
// swagger:response AgentRunnerRetirementRecordList
type swaggerResponseAgentRunnerRetirementRecordList struct {
	// in:body
	Body []api.AgentRunnerRetirementRecord `json:"body"`
}

// AgentSavedWork
// swagger:response AgentSavedWork
type swaggerResponseAgentSavedWork struct {
	// in:body
	Body api.AgentSavedWork `json:"body"`
}

// AgentSavedWorkList
// swagger:response AgentSavedWorkList
type swaggerResponseAgentSavedWorkList struct {
	// in:body
	Body []api.AgentSavedWork `json:"body"`
}

// AgentRunnerList
// swagger:response AgentRunnerList
type swaggerResponseAgentRunnerList struct {
	// in:body
	Body []api.AgentRunner `json:"body"`
}

// AgentRunnerRegistrationToken
// swagger:response AgentRunnerRegistrationToken
type swaggerResponseAgentRunnerRegistrationToken struct {
	// in:body
	Body api.AgentRunnerRegistrationToken `json:"body"`
}

// AgentRunnerRegistrationTokenList
// swagger:response AgentRunnerRegistrationTokenList
type swaggerResponseAgentRunnerRegistrationTokenList struct {
	// in:body
	Body []api.AgentRunnerRegistrationToken `json:"body"`
}

// AgentRepoHost
// swagger:response AgentRepoHost
type swaggerResponseAgentRepoHost struct {
	// in:body
	Body api.AgentRepoHost `json:"body"`
}

// AgentProfile
// swagger:response AgentProfile
type swaggerResponseAgentProfile struct {
	// in:body
	Body api.AgentProfile `json:"body"`
}

// AgentProfileList
// swagger:response AgentProfileList
type swaggerResponseAgentProfileList struct {
	// in:body
	Body []api.AgentProfile `json:"body"`
}

// AgentProfileUses
// swagger:response AgentProfileUses
type swaggerResponseAgentProfileUses struct {
	// in:body
	Body api.AgentProfileUses `json:"body"`
}

// AgentLists
// swagger:response AgentLists
type swaggerResponseAgentLists struct {
	// in:body
	Body api.AgentLists `json:"body"`
}

// AgentPermissions
// swagger:response AgentPermissions
type swaggerResponseAgentPermissions struct {
	// in:body
	Body api.AgentPermissions `json:"body"`
}

// AgentTaskPin
// swagger:response AgentTaskPin
type swaggerResponseAgentTaskPin struct {
	// in:body
	Body api.AgentTaskPin `json:"body"`
}

// AgentAttachment
// swagger:response AgentAttachment
type swaggerResponseAgentAttachment struct {
	// in:body
	Body api.AgentAttachment `json:"body"`
}

// AgentUpstreamPreview
// swagger:response AgentUpstreamPreview
type swaggerResponseAgentUpstreamPreview struct {
	// in:body
	Body api.AgentUpstreamPreview `json:"body"`
}

// AgentMemory
// swagger:response AgentMemory
type swaggerResponseAgentMemory struct {
	// in:body
	Body api.AgentMemory `json:"body"`
}

// AgentMemoryReview
// swagger:response AgentMemoryReview
type swaggerResponseAgentMemoryReview struct {
	// in:body
	Body api.AgentMemoryReview `json:"body"`
}

// AgentRepoWorkspace
// swagger:response AgentRepoWorkspace
type swaggerResponseAgentRepoWorkspace struct {
	// in:body
	Body api.AgentRepoWorkspace `json:"body"`
}

// AgentRepoPullReviews
// swagger:response AgentRepoPullReviews
type swaggerResponseAgentRepoPullReviews struct {
	// in:body
	Body api.AgentRepoPullReviews `json:"body"`
}

// AgentSuggestionApplied
// swagger:response AgentSuggestionApplied
type swaggerResponseAgentSuggestionApplied struct {
	// in:body
	Body api.AgentSuggestionApplied `json:"body"`
}

// AgentFixStarted
// swagger:response AgentFixStarted
type swaggerResponseAgentFixStarted struct {
	// in:body
	Body api.AgentFixStarted `json:"body"`
}

// AgentPullReviewAnswer
// swagger:response AgentPullReviewAnswer
type swaggerResponseAgentPullReviewAnswer struct {
	// in:body
	Body api.AgentPullReviewAnswer `json:"body"`
}

// GitHost
// swagger:response GitHost
type swaggerResponseGitHost struct {
	// in:body
	Body api.GitHost `json:"body"`
}

// GitHostList
// swagger:response GitHostList
type swaggerResponseGitHostList struct {
	// in:body
	Body []api.GitHost `json:"body"`
}

// PublishState
// swagger:response PublishState
type swaggerResponsePublishState struct {
	// in:body
	Body api.PublishState `json:"body"`
}

// PublishBeforePipelineList
// swagger:response PublishBeforePipelineList
type swaggerResponsePublishBeforePipelineList struct {
	// in:body
	Body []api.PublishBeforePipeline `json:"body"`
}

// PublishOwners
// swagger:response PublishOwners
type swaggerResponsePublishOwners struct {
	// in:body
	Body api.PublishOwners `json:"body"`
}

// PublishTarget
// swagger:response PublishTarget
type swaggerResponsePublishTarget struct {
	// in:body
	Body api.PublishTarget `json:"body"`
}

// AgentRepoUpstream
// swagger:response AgentRepoUpstream
type swaggerResponseAgentRepoUpstream struct {
	// in:body
	Body api.AgentRepoUpstream `json:"body"`
}

// AgentRepoDefault
// swagger:response AgentRepoDefault
type swaggerResponseAgentRepoDefault struct {
	// in:body
	Body api.AgentRepoDefault `json:"body"`
}

// AgentRepoDefaultList
// swagger:response AgentRepoDefaultList
type swaggerResponseAgentRepoDefaultList struct {
	// in:body
	Body []*api.AgentRepoDefault `json:"body"`
}

// AgentUsageLimits
// swagger:response AgentUsageLimits
type swaggerResponseAgentUsageLimits struct {
	// in:body
	Body api.AgentUsageLimits `json:"body"`
}

// AgentUsageTokens
// swagger:response AgentUsageTokens
type swaggerResponseAgentUsageTokens struct {
	// in:body
	Body api.AgentUsageTokens `json:"body"`
}

// AgentError
// swagger:response AgentError
type swaggerResponseAgentError struct {
	// in:body
	Body api.AgentError `json:"body"`
}

// Like parameterBodies in options.go: an operation id that matches no route, so the option definitions are emitted.

// swagger:parameters anorakAgentBodies
type swaggerAnorakAgentBodies struct {
	// in:body
	CreateAgentTaskOption api.CreateAgentTaskOption
	// in:body
	AddRunnerContainerOption api.AddRunnerContainerOption
	// in:body
	ApplyFleetOption api.ApplyFleetOption
	// in:body
	FleetDeployOption api.FleetDeployOption
	// in:body
	StartFleetTrialOption api.StartFleetTrialOption
	// in:body
	SaveFleetDraftOption api.SaveFleetDraftOption
	// in:body
	UpdateFleetDraftOption api.UpdateFleetDraftOption
	// in:body
	PromoteFleetOption api.PromoteFleetOption
	// in:body
	RestoreFleetOption api.RestoreFleetOption
	// in:body
	AgentSettingsOption api.AgentSettingsOption
	// in:body
	AgentTitleOption api.AgentTitleOption
	// in:body
	AgentLinkIssueOption api.AgentLinkIssueOption
	// in:body
	AgentTaskRepoOption api.AgentTaskRepoOption
	// in:body
	AgentMergeOrderOption api.AgentMergeOrderOption
	// in:body
	AgentMergeAllOption api.AgentMergeAllOption
	// in:body
	AgentEpicAutopilotOption api.AgentEpicAutopilotOption
	// in:body
	AgentMessageOption api.AgentMessageOption
	// in:body
	AgentCommentOption api.AgentCommentOption
	// in:body
	AgentPlanOption api.AgentPlanOption
	// in:body
	AgentApprovePlanOption api.AgentApprovePlanOption
	// in:body
	AgentAnswerOption api.AgentAnswerOption
	// in:body
	AgentResumeOption api.AgentResumeOption
	// in:body
	AgentTakeoverOption api.AgentTakeoverOption
	// in:body
	SetAgentRepoHostOption api.SetAgentRepoHostOption
	// in:body
	AgentOpenPROption api.AgentOpenPROption
	// in:body
	AgentAddToProjectOption api.AgentAddToProjectOption
	// in:body
	AgentSendUpstreamOption api.AgentSendUpstreamOption
	// in:body
	AgentMemoryNoteOption api.AgentMemoryNoteOption
	// in:body
	AgentMemoryChangeOption api.AgentMemoryChangeOption
	// in:body
	AgentRepoUpstreamOption api.AgentRepoUpstreamOption
	// in:body
	GitHostSignInOption api.GitHostSignInOption
	// in:body
	PublishOption api.PublishOption
	// in:body
	PublishChangeOption api.PublishChangeOption
	// in:body
	PublishPushOption api.PublishPushOption
	// in:body
	PublishNotSecretOption api.PublishNotSecretOption
	// in:body
	PublishBringInOption api.PublishBringInOption
	// in:body
	PublishBeforePushOption api.PublishBeforePushOption
	// in:body
	PublishAttemptOption api.PublishAttemptOption
	// in:body
	AgentRepoPullReviewsOption api.AgentRepoPullReviewsOption
	// in:body
	AgentPullReviewAskOption api.AgentPullReviewAskOption
	// in:body
	AgentRepoDefaultOption api.AgentRepoDefaultOption
	// in:body
	CreateAgentProjectOption api.CreateAgentProjectOption
	// in:body
	RenameProjectOption api.RenameProjectOption
	// in:body
	AgentProjectPickOption api.AgentProjectPick
	// in:body
	ForgetAgentRunnerOption api.ForgetAgentRunnerOption
	// in:body
	SetAgentRunnerKeepSessionsOption api.SetAgentRunnerKeepSessionsOption
	// in:body
	EditVoiceTypingOption api.EditVoiceTypingOption
	// in:body
	AddPipelineTriggerOption api.AddPipelineTriggerOption
	// in:body
	PipelineTriggerSettings api.PipelineTriggerSettings
	// in:body
	UpdatePipelineOption api.UpdatePipelineOption
	// in:body
	RunPipelineOption api.RunPipelineOption
	// in:body
	CreatePipelineOption api.CreatePipelineOption
	// in:body
	CreateAgentProfileOption api.CreateAgentProfileOption
	// in:body
	EditAgentProfileOption api.EditAgentProfileOption
	// in:body
	MoveDriveOption api.MoveDriveOption
	// in:body
	RestoreDriveOption api.RestoreDriveOption
	// in:body
	RestoreDriveDeletedOption api.RestoreDriveDeletedOption
	// in:body
	CopyDriveArtifactOption api.CopyDriveArtifactOption
	// in:body
	DriveStorageOption api.DriveStorageOption
	// in:body
	DecideActionApprovalOption api.DecideActionApprovalOption
	// in:body
	NodeTestRequest api.NodeTestRequest
	// in:body
	MCPTestRequest api.MCPTestRequest
	// in:body
	GiveRunAsOKOption api.GiveRunAsOKOption
	// in:body
	EditPipelineRepoSettingsOption api.EditPipelineRepoSettingsOption
	// in:body
	PutPipelineUnsavedOption api.PutPipelineUnsavedOption
	// in:body
	ImportPipelineOldDraftOption api.ImportPipelineOldDraftOption
	// in:body
	TakeBackPipelineAskOption api.TakeBackPipelineAskOption

	// in:body
	SavePipelineUnsavedOption api.SavePipelineUnsavedOption

	// in:body
	TryPipelineUnsavedOption api.TryPipelineUnsavedOption

	// in:body
	UndoPipelineSaveOption api.UndoPipelineSaveOption
	// in:body
	AllowMCPServerOption api.AllowMCPServerOption
	// in:body
	EditActionsTokenPermissionsOption api.EditActionsTokenPermissionsOption
	// in:body
	GenerateReleaseNotesOption api.GenerateReleaseNotesOption
	// in:body
	EditTimeEstimateOption api.EditTimeEstimateOption
	// in:body
	ApproveChecksOption api.ApproveChecksOption
	// in:body
	CreateTeamInviteOption api.CreateTeamInviteOption
}

// PersonContainer
// swagger:response PersonContainer
type swaggerResponsePersonContainer struct {
	// in:body
	Body api.PersonContainer `json:"body"`
}

// PersonContainerList
// swagger:response PersonContainerList
type swaggerResponsePersonContainerList struct {
	// in:body
	Body []api.PersonContainer `json:"body"`
}

// VoiceTypingSettings
// swagger:response VoiceTypingSettings
type swaggerResponseVoiceTypingSettings struct {
	// in:body
	Body api.VoiceTypingSettings `json:"body"`
}

// VoiceTypingSaved
// swagger:response VoiceTypingSaved
type swaggerResponseVoiceTypingSaved struct {
	// in:body
	Body api.VoiceTypingSaved `json:"body"`
}

// VoiceTypingTestResult
// swagger:response VoiceTypingTestResult
type swaggerResponseVoiceTypingTestResult struct {
	// in:body
	Body api.VoiceTypingTestResult `json:"body"`
}
