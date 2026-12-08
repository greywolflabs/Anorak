// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"regexp"
	"testing"

	apiv1 "gitea.dev/routers/api/v1"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakAgentRouteTable fails on an API write that no row of the route table names (docs/anorak/agents.md,
// "The route table"), which would fall to Delete and move unnoticed.
func TestAPIAnorakAgentRouteTable(t *testing.T) {
	param := regexp.MustCompile(`\{[^/]*\}|\*`)
	var unnamed, unworded []string
	writes := 0
	require.NoError(t, apiv1.Routes().Walk(func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions ||
			route == "/repos/{username}/{reponame}/commits/*" { // a path group taking every method that matches only reads
			return nil
		}
		writes++
		path := "/api/v1" + param.ReplaceAllString(route, "x1")
		if _, named := anorak_service.AgentRouteGroup(method, path); !named {
			unnamed = append(unnamed, method+" "+route)
		}
		if !anorak_service.AgentRouteHasWords(method, path) {
			unworded = append(unworded, method+" "+route)
		}
		return nil
	}))
	assert.Greater(t, writes, 200, "the walk reaches the mounted routes")
	assert.Empty(t, unnamed, "give each route its group in the route table")
	assert.Empty(t, unworded, "give each route its words beside its row, for the ask_permission card")
	for _, name := range anorak_service.AgentWordsPlaceholders() {
		assert.True(t, anorak_service.AgentPlaceholderKnown(name), "the pin resolves placeholder %q or keeps it as written", name)
	}
}
