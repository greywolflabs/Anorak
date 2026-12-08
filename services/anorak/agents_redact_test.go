// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadRedactRules(t *testing.T) {
	defer test.MockVariableValue(&agentsRedactRules)()
	defer test.MockVariableValue(&setting.CfgProvider, mustConfig(t, "[anorak.agents.redact]\ninternal_token = itk_[a-z0-9]{24}"))()
	require.NoError(t, loadRedactRules())
	s, err := NewAgentSanitizer(agenttest.RegisteredSecret)
	require.NoError(t, err)
	assert.Equal(t, "token [REDACTED:internal_token]", s.String("token itk_abcdefghijklmnopqrstuvwx"))
	for _, f := range agenttest.SecretFixtures {
		agenttest.AssertNoSecrets(t, s.String(f.Text))
	}

	defer test.MockVariableValue(&setting.CfgProvider, mustConfig(t, "[anorak.agents.redact]\nloose = password=.*"))()
	assert.ErrorContains(t, loadRedactRules(), "finite", "an unbounded pattern refuses to start")
}
