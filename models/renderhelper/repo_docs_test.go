// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package renderhelper

import (
	"testing"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
)

func TestRepoDocs(t *testing.T) {
	unittest.PrepareTestEnv(t)
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	rendered, err := testRenderString(NewRenderContextRepoDocs(t.Context(), repo1, "guides/my dir"), `
[sibling](setup.md?x=1#run)
[up](../intro.md)
[escape](../../../../top.md)
[root](/team/plan.md)
[web](https://example.com/a.png)
[here](#steps)
![pic](flow.png?w=2)
![web pic](https://example.com/b.png)
`)
	assert.NoError(t, err)
	assert.Equal(t, `<p><a href="/user2/repo1/drive/guides/my%20dir/setup.md?x=1#run" rel="nofollow">sibling</a>
<a href="/user2/repo1/drive/guides/intro.md" rel="nofollow">up</a>
<a href="/user2/repo1/drive/top.md" rel="nofollow">escape</a>
<a href="/user2/repo1/drive/team/plan.md" rel="nofollow">root</a>
<a href="https://example.com/a.png" rel="nofollow">web</a>
<a href="#user-content-steps" rel="nofollow">here</a>
<a href="/user2/repo1/drive/guides/my%20dir/flow.png?w=2" target="_blank" rel="nofollow noopener"><img src="/user2/repo1/drive/guides/my%20dir/flow.png?inline=1&amp;w=2" alt="pic"/></a>
<a href="https://example.com/b.png" target="_blank" rel="nofollow noopener"><img src="https://example.com/b.png" alt="web pic"/></a></p>
`, rendered)

	rendered, err = testRenderString(NewRenderContextRepoArtifact(t.Context(), repo1, 14, "diagrams"), `
[plan](../plan.md)
[escape](../../../top.md)
![flow](flow.svg)
`)
	assert.NoError(t, err)
	assert.Equal(t, `<p><a href="/user2/repo1/drive/-/artifacts/14/plan.md" rel="nofollow">plan</a>
<a href="/user2/repo1/drive/-/artifacts/14/top.md" rel="nofollow">escape</a>
<a href="/user2/repo1/drive/-/artifacts/14/diagrams/flow.svg" target="_blank" rel="nofollow noopener"><img src="/user2/repo1/drive/-/artifacts/14/diagrams/flow.svg?inline=1" alt="flow"/></a></p>
`, rendered)
}
