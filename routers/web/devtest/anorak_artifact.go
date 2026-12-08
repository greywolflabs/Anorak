// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package devtest

import (
	"gitea.dev/routers/web/repo"
	"gitea.dev/services/context"
)

// an HTML artifact that tries what its sandbox must stop, and says how each went in its own page
const mockArtifactPage = `<!doctype html><html><body><ul id="results"></ul><script>
const say = (check, result) => {
  const li = document.createElement('li');
  li.dataset.check = check;
  li.textContent = check + ': ' + result;
  document.querySelector('#results').append(li);
};
const attempt = (check, fn) => {
  try {
    fn();
    say(check, 'allowed');
  } catch {
    say(check, 'blocked');
  }
};
attempt('cookie', () => document.cookie);
attempt('parent', () => parent.document.body);
attempt('top', () => { top.location.href = '/user/settings'; });
fetch('/user/settings', {credentials: 'include'}).then(() => say('fetch', 'allowed'), () => say('fetch', 'blocked'));
</script></body></html>`

// MockAnorakArtifactPage serves the page above as the artifact page serves an HTML artifact inline.
func MockAnorakArtifactPage(ctx *context.Context) {
	repo.SetArtifactSandbox(ctx.Resp.Header(), true)
	ctx.Resp.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = ctx.Resp.Write([]byte(mockArtifactPage))
}
