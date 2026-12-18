// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSMBAddress(t *testing.T) {
	for _, c := range []struct{ address, folder, want, wantFolder string }{
		{"smb://NAS.lan/team-docs", "", "smb://nas.lan/team-docs", ""},
		{`\\nas\team-docs\webapp`, "", "smb://nas/team-docs", "webapp"},
		{"//nas/team-docs/a/", "b/./c", "smb://nas/team-docs", "a/b/c"},
		{"smb://nas:4445/share", `sub\dir`, "smb://nas:4445/share", "sub/dir"},
		{"smb://nas:445/share", "", "smb://nas/share", ""},
		{"smb://192.168.1.20/share$", "", "smb://192.168.1.20/share$", ""},
		{"smb://[fe80::1]:446/s", "", "smb://[fe80::1]:446/s", ""},
		{"smb://nas/team docs", "", "smb://nas/team docs", ""},
	} {
		a, err := ParseSMBAddress(c.address, c.folder)
		require.NoError(t, err, c.address)
		assert.Equal(t, c.want, a.String(), c.address)
		assert.Equal(t, c.wantFolder, a.Folder, c.address)
	}
	a, err := ParseSMBAddress(`\\nas\share`, "x")
	require.NoError(t, err)
	assert.Equal(t, "nas:445", a.DialAddr())
	assert.Equal(t, "smb://nas/share/x", a.WithFolder())

	for _, c := range [][2]string{
		{"nas/share", ""},
		{"smb://nas", ""},
		{"smb://nas/", ""},
		{"smb://user:pw@nas/share", ""},
		{"smb://nas/share/../other", ""},
		{"smb://nas/share", "../up"},
		{"smb://nas:0/share", ""},
		{"smb://nas:99999/share", ""},
		{"smb://na$s/share", ""},
		{"http://nas/share", ""},
	} {
		_, err := ParseSMBAddress(c[0], c[1])
		assert.Error(t, err, c)
	}
}
