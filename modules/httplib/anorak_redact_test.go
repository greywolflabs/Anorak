// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package httplib

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRedactURI(t *testing.T) {
	assert.Equal(t, "/user/invite/REDACTED", RedactURI("/user/invite/abc?x=1"))
	assert.Equal(t, "/sub/user/invite/REDACTED", RedactURI("/sub/user/invite/abc"))
	assert.Equal(t, "/api/anorak/webhooks/REDACTED", RedactURI("/api/anorak/webhooks/9c2e71b0d4a85f3e6b1c07a9e2d4f8b13c5a3f9a"))
	assert.Equal(t, "/user/login?redirect_to=%2F", RedactURI("/user/login?redirect_to=%2F"))
	assert.Equal(t, "/o/r/agents/3/preview/picture?REDACTED", RedactURI("/o/r/agents/3/preview/picture?ticket=ab.cd"))
}
