// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsStoreNameOf(t *testing.T) {
	for name, want := range map[string]bool{"app-ci": true, "App-CI": true, "app-ci-2": true, "app-ci-12": true, "app-ci-1": false, "app-ci-x": false, "app-cid": false, "app": false, "web-ci": false} {
		assert.Equal(t, want, isStoreNameOf(name, "app"), name)
	}
}
