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
	first, last, err := parsePreviewPorts("47100-47131")
	assert.NoError(t, err)
	assert.Equal(t, []int{47100, 47131}, []int{first, last})
	for _, bad := range []string{"", "47100", "47131-47100", "80-90", "65530-65536", "40000-40060", "a-b"} {
		_, _, err := parsePreviewPorts(bad)
		assert.Error(t, err, bad)
	}

	defer test.MockVariableValue(&AppURL, "http://git.example.com:47105/")()
	defer test.MockVariableValue(&HTTPPort, "3000")()
	defer test.MockVariableValue(&SSH.Port, 22)()
	defer test.MockVariableValue(&SSH.ListenPort, 47110)()
	port, ok := anorakOwnPortIn(47100, 47104)
	assert.False(t, ok, port)
	port, ok = anorakOwnPortIn(47100, 47108)
	assert.Equal(t, 47105, port, ok)
	port, _ = anorakOwnPortIn(47106, 47131)
	assert.Equal(t, 47110, port)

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

	a := anorakAgents{PreviewPortFirst: 47100, PreviewPortLast: 47131, PreviewDomain: "preview.example.com"}
	assert.True(t, a.IsPreviewPort(47131))
	assert.False(t, a.IsPreviewPort(47132))
	assert.True(t, a.IsPreviewHost("ab12.Preview.example.com"))
	assert.False(t, a.IsPreviewHost("preview.example.com"))
}
