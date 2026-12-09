// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package misc

import (
	"io"
	"net/http"
	"path"

	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/public"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/webtheme"
)

const tplOffline templates.TplName = "offline"

// removeServiceWorker replaces the worker when [ui] SERVICE_WORKER is off: it deletes its caches and unregisters.
const removeServiceWorker = `self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (event) => event.waitUntil((async () => {
  for (const key of await caches.keys()) if (key.startsWith('anorak:' + self.ANORAK_SW.scope + ':')) await caches.delete(key);
  await self.registration.unregister();
})()));
`

// ServiceWorker serves the built worker at the app's root, which makes its scope the whole app. Browsers refuse a
// redirected worker script, so it's served, not redirected. The config in front carries the build, so a new build
// changes the bytes and browsers install it.
func ServiceWorker(w http.ResponseWriter, req *http.Request) {
	version, body := setting.AppVer, []byte(removeServiceWorker)
	if setting.UI.ServiceWorker {
		file := public.AssetFile("web_src/js/serviceworker.ts")
		if file == "" {
			http.NotFound(w, req)
			return
		}
		f, err := public.AssetFS().Open(path.Join("assets", file))
		if err != nil {
			log.Error("service worker %s: %v", file, err)
			http.NotFound(w, req)
			return
		}
		defer f.Close()
		if body, err = io.ReadAll(f); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		version += "+" + path.Base(file)
	}
	cfg, err := json.Marshal(struct {
		Version string `json:"version"`
		Scope   string `json:"scope"`
	}{version, setting.AppSubURL + "/"})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if req.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte("self.ANORAK_SW = " + string(cfg) + ";\n"))
	_, _ = w.Write(body)
}

// Offline is the page the service worker shows without a connection. It's public and the same for everyone, since
// the browser keeps it.
func Offline(ctx *context.Context) {
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.Data["Dark"] = webtheme.GuaranteeGetThemeMetaInfo(setting.UI.DefaultTheme).ColorScheme == "dark" // like the app around it
	ctx.HTML(http.StatusOK, tplOffline)
}
