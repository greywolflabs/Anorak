// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestApplyDeclareRequestToRunnerAdvertisedCapabilityEnablesCancelling(t *testing.T) {
	runner := &actions_model.ActionRunner{}
	req := &runnerv1.DeclareRequest{
		Version:      "1.2.3",
		Labels:       []string{"linux"},
		Capabilities: []string{runnerCapabilityCancelling, "other"},
	}

	cols := applyDeclareRequestToRunner(runner, req)
	assert.Equal(t, []string{"agent_labels", "version", "has_cancelling_support"}, cols)
	assert.True(t, runner.HasCancellingSupport)
	assert.Equal(t, "1.2.3", runner.Version)
	assert.Equal(t, []string{"linux"}, runner.AgentLabels)
}

func TestApplyDeclareRequestToRunnerMissingCapabilityDisablesCancelling(t *testing.T) {
	runner := &actions_model.ActionRunner{
		HasCancellingSupport: true,
	}
	req := &runnerv1.DeclareRequest{
		Version: "1.2.3",
		Labels:  []string{"linux"},
	}

	cols := applyDeclareRequestToRunner(runner, req)
	assert.Equal(t, []string{"agent_labels", "version", "has_cancelling_support"}, cols)
	assert.False(t, runner.HasCancellingSupport)
}

func TestApplyDeclareRequestToRunnerUnchangedCapabilityOmitsColumn(t *testing.T) {
	runner := &actions_model.ActionRunner{
		HasCancellingSupport: true,
	}
	req := &runnerv1.DeclareRequest{
		Version:      "1.2.3",
		Labels:       []string{"linux"},
		Capabilities: []string{runnerCapabilityCancelling},
	}

	cols := applyDeclareRequestToRunner(runner, req)
	assert.Equal(t, []string{"agent_labels", "version"}, cols)
	assert.True(t, runner.HasCancellingSupport)
}

func TestRegisterAndDeclareRefuseTheAnorakLabel(t *testing.T) {
	s := &Service{}
	_, err := s.Register(t.Context(), connect.NewRequest(&runnerv1.RegisterRequest{Token: "any", Name: "r", Labels: []string{"linux", "Anorak:docker://alpine"}}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "refused before the token is looked up")

	ctx := context.WithValue(t.Context(), runnerCtxKey{}, &actions_model.ActionRunner{})
	_, err = s.Declare(ctx, connect.NewRequest(&runnerv1.DeclareRequest{Labels: []string{"linux", "anorak"}}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}
