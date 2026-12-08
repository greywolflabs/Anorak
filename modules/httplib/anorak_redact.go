// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package httplib

import "strings"

var secretPathPrefixes = []string{"/user/invite/", "/api/anorak/webhooks/"}

// RedactURI hides what follows a path prefix that carries a secret, such as an invite link's token, for logs
func RedactURI(uri string) string {
	for _, prefix := range secretPathPrefixes {
		if i := strings.Index(uri, prefix); i >= 0 {
			return uri[:i+len(prefix)] + "REDACTED"
		}
	}
	return uri
}
