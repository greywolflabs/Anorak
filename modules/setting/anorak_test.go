// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"testing"
	"time"

	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
)

func TestAnorakPreviewSettings(t *testing.T) {
	defer test.MockVariableValue(&AnorakAgents, AnorakAgents)()
	cfg, err := NewConfigProviderFromData("[anorak.agents]\nPREVIEW_PORTS = 1-2\n") // gone: ignored, whatever it says
	assert.NoError(t, err)
	assert.NoError(t, loadAnorakAgentsFrom(cfg))

	d, err := parsePreviewDomain(" Preview.Example.com ", "git.example.com")
	assert.NoError(t, err)
	assert.Equal(t, "preview.example.com", d)
	for _, bad := range []string{"example.com", "git.example.com", "preview.example.com:443", "https://p.example.com", "localhost", "10.0.0.1", ".p.example.com"} {
		_, err := parsePreviewDomain(bad, "git.example.com")
		assert.Error(t, err, bad)
	}

	idle, err := parsePreviewIdle("90m")
	assert.NoError(t, err)
	assert.Equal(t, 90*time.Minute, idle)
	for _, bad := range []string{"", "2", "14m", "25h", "0", "-2h"} {
		_, err := parsePreviewIdle(bad)
		assert.Error(t, err, bad)
	}

	a := anorakAgents{PreviewDomain: "preview.example.com"}
	assert.True(t, a.IsPreviewHost("ab12.Preview.example.com"))
	assert.False(t, a.IsPreviewHost("preview.example.com"))
}
