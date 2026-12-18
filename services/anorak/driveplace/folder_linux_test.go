// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFileSystemOf(t *testing.T) {
	assert.Equal(t, FileSystemNFS, fileSystemOf(0x6969))
	assert.Equal(t, FileSystemSMB, fileSystemOf(0xFF534D42), "cifs")
	assert.Equal(t, FileSystemSMB, fileSystemOf(0xFE534D42), "smb3")
	assert.Empty(t, fileSystemOf(0xEF53), "ext4")
	assert.Empty(t, fileSystemOf(0x01021994), "tmpfs")
}
