// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
)

func TestRedactorForget(t *testing.T) {
	r := newRedactor()
	lease := &agent.Lease{GitToken: "git-secret", ModelServer: &agent.LeaseModelServer{Key: "model-secret"}}
	for _, app := range []bool{false, true} {
		lease.AppTools = app
		for _, s := range []string{lease.GitToken, lease.ModelServer.Key} {
			r.register(s)
		}
		assert.Equal(t, "[REDACTED:secret] [REDACTED:secret]", r.string("git-secret model-secret"))
		r.forget(lease)
		assert.Equal(t, app, r.string("model-secret") != "model-secret", "the turn's app may print it later")
		assert.Equal(t, "git-secret", r.string("git-secret"))
	}
}
