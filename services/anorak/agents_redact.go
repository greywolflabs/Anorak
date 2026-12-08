// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
)

// agentsRedactRules are the built-in redaction rules plus the admin's, from [anorak.agents.redact], one per key.
var agentsRedactRules = agent.BuiltinRules

func loadRedactRules() error {
	rules := slices.Clone(agent.BuiltinRules)
	for _, key := range setting.CfgProvider.Section("anorak.agents.redact").Keys() {
		rule, err := agent.CompileRule(key.Name(), key.String())
		if err != nil {
			return err
		}
		rules = append(rules, rule)
	}
	agentsRedactRules = rules
	return nil
}

// NewAgentSanitizer redacts a task's registered secrets and every rule. Everything a task produces passes through
// one before it reaches git, the database, logs or live updates.
func NewAgentSanitizer(secrets ...string) (*agent.Sanitizer, error) {
	return agent.NewSanitizer(agentsRedactRules, secrets...)
}
