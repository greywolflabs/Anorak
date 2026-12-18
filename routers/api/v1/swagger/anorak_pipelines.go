// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// PipelineList
// swagger:response PipelineList
type swaggerResponsePipelineList struct {
	// in:body
	Body api.PipelineList `json:"body"`
}

// Pipeline
// swagger:response Pipeline
type swaggerResponsePipeline struct {
	// in:body
	Body api.Pipeline `json:"body"`
}

// PipelineRunList
// swagger:response PipelineRunList
type swaggerResponsePipelineRunList struct {
	// in:body
	Body api.PipelineRunList `json:"body"`
}

// PipelineRunDetail
// swagger:response PipelineRunDetail
type swaggerResponsePipelineRunDetail struct {
	// in:body
	Body api.PipelineRunDetail `json:"body"`
}

// PipelineRunPreview
// swagger:response PipelineRunPreview
type swaggerResponsePipelineRunPreview struct {
	// in:body
	Body api.PipelineRunPreview `json:"body"`
}

// PipelineRunStarted
// swagger:response PipelineRunStarted
type swaggerResponsePipelineRunStarted struct {
	// in:body
	Body api.PipelineRunStarted `json:"body"`
}

// ActionApproval
// swagger:response ActionApproval
type swaggerResponseActionApproval struct {
	// in:body
	Body api.ActionApproval `json:"body"`
}

// NodeTest
// swagger:response NodeTest
type swaggerResponseNodeTest struct {
	// in:body
	Body api.NodeTest `json:"body"`
}

// MCPCheck
// swagger:response MCPCheck
type swaggerResponseMCPCheck struct {
	// in:body
	Body api.MCPCheck `json:"body"`
}

// PipelineLinks
// swagger:response PipelineLinks
type swaggerResponsePipelineLinks struct {
	// in:body
	Body api.PipelineLinks `json:"body"`
}

// PipelineRepoSettings
// swagger:response PipelineRepoSettings
type swaggerResponsePipelineRepoSettings struct {
	// in:body
	Body api.PipelineRepoSettings `json:"body"`
}

// RunAsOKList
// swagger:response RunAsOKList
type swaggerResponseRunAsOKList struct {
	// in:body
	Body []api.RunAsOK `json:"body"`
}

// MCPAllowance
// swagger:response MCPAllowance
type swaggerResponseMCPAllowance struct {
	// in:body
	Body api.MCPAllowance `json:"body"`
}

// PipelineUnsavedList
// swagger:response PipelineUnsavedList
type swaggerResponsePipelineUnsavedList struct {
	// in:body
	Body api.PipelineUnsavedList `json:"body"`
}

// PipelineUnsaved
// swagger:response PipelineUnsaved
type swaggerResponsePipelineUnsaved struct {
	// in:body
	Body api.PipelineUnsaved `json:"body"`
}

// PipelineUnsavedCheck
// swagger:response PipelineUnsavedCheck
type swaggerResponsePipelineUnsavedCheck struct {
	// in:body
	Body api.PipelineUnsavedCheck `json:"body"`
}

// PipelineSaved
// swagger:response PipelineSaved
type swaggerResponsePipelineSaved struct {
	// in:body
	Body api.PipelineSaved `json:"body"`
}

// PipelinePromotion
// swagger:response PipelineTakeBack
type swaggerResponsePipelineTakeBack struct {
	// in:body
	Body api.PipelineTakeBack `json:"body"`
}

// swagger:response PipelinePromotion
type swaggerResponsePipelinePromotion struct {
	// in:body
	Body api.PipelinePromotion `json:"body"`
}
