// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package httplib

import "strings"

var secretPathPrefixes = []string{"/user/invite/", "/api/anorak/webhooks/"}

// secretQueryPaths are paths whose query carries a secret: a picture's socket takes its ticket there
var secretQueryPaths = []string{"/preview/picture"}

// RedactURI hides what follows a path prefix that carries a secret, such as an invite link's token, and the query of a
// path whose query carries one, for logs
func RedactURI(uri string) string {
	for _, prefix := range secretPathPrefixes {
		if i := strings.Index(uri, prefix); i >= 0 {
			return uri[:i+len(prefix)] + "REDACTED"
		}
	}
	if path, query, ok := strings.Cut(uri, "?"); ok && query != "" && SecretQuery(path) {
		return path + "?REDACTED"
	}
	return uri
}

// SecretQuery reports whether a path's query carries a secret
func SecretQuery(path string) bool {
	for _, p := range secretQueryPaths {
		if strings.HasSuffix(path, p) {
			return true
		}
	}
	return false
}
