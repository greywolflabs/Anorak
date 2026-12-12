// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/webpush"
	"gitea.dev/services/context"
	webpush_service "gitea.dev/services/webpush"
)

const (
	pushSettingsPath = "/user/settings/notifications"
	pushTestEvery    = 10 // seconds between Send test presses per person
)

type pushEventChoice struct {
	Name webpush_service.Event
	On   bool
}

// pushCtxData fills the push section of Settings → Notifications, reporting false after an error response.
func pushCtxData(ctx *context.Context) bool {
	devices, err := anorak_model.ListPushSubscriptions(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("ListPushSubscriptions", err)
		return false
	}
	vapid, err := webpush_service.VAPID(ctx)
	if err != nil {
		ctx.ServerError("VAPID", err)
		return false
	}
	prefs, err := webpush_service.Preferences(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("Preferences", err)
		return false
	}
	choices := make([]pushEventChoice, 0, len(webpush_service.Events))
	for _, e := range webpush_service.Events {
		choices = append(choices, pushEventChoice{Name: e.Event, On: prefs[e.Event]})
	}
	ctx.Data["PushDevices"] = devices
	ctx.Data["PushMaxDevices"] = anorak_model.MaxPushDevices
	ctx.Data["PushPublicKey"] = vapid.PublicKey()
	ctx.Data["PushEvents"] = choices
	ctx.Data["PushWorkerOff"] = !setting.UI.ServiceWorker
	return true
}

// NotificationsPushSubscribePost turns push on for the browser that posts its subscription.
func NotificationsPushSubscribePost(ctx *context.Context) {
	err := webpush_service.Subscribe(ctx, ctx.Doer.ID, ctx.FormString("endpoint"), ctx.FormString("p256dh"),
		ctx.FormString("auth"), deviceLabel(ctx.Req.UserAgent()))
	switch {
	case errors.Is(err, webpush.ErrInvalidSubscription):
		ctx.JSONError(ctx.Tr("settings.push.invalid_subscription"))
	case errors.Is(err, anorak_model.ErrTooManyPushDevices):
		ctx.JSONError(ctx.Tr("settings.push.too_many_devices", anorak_model.MaxPushDevices))
	case err != nil:
		ctx.ServerError("Subscribe", err)
	case ctx.FormBool("quiet"): // the service worker renewing a subscription: no flash for a page nobody opened
		ctx.JSONOK()
	default:
		ctx.Flash.Success(ctx.Tr("settings.push.turned_on"))
		ctx.JSONRedirect(setting.AppSubURL + pushSettingsPath)
	}
}

// NotificationsPushRemovePost removes one of the doer's devices: by id from the list, or by endpoint when a browser
// removes itself, as on sign-out.
func NotificationsPushRemovePost(ctx *context.Context) {
	if endpoint := ctx.FormString("endpoint"); endpoint != "" {
		if err := anorak_model.DeletePushSubscriptionByEndpoint(ctx, ctx.Doer.ID, endpoint); err != nil {
			ctx.ServerError("DeletePushSubscriptionByEndpoint", err)
			return
		}
		ctx.JSONOK()
		return
	}
	removed, err := anorak_model.DeletePushSubscription(ctx, ctx.Doer.ID, ctx.FormInt64("id"))
	if err != nil {
		ctx.ServerError("DeletePushSubscription", err)
		return
	} else if !removed {
		ctx.JSONErrorNotFound()
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.push.removed"))
	ctx.JSONRedirect(setting.AppSubURL + pushSettingsPath)
}

// NotificationsPushTestPost sends a test notification to one of the doer's devices.
func NotificationsPushTestPost(ctx *context.Context) {
	device, has, err := anorak_model.GetPushSubscription(ctx, ctx.Doer.ID, ctx.FormInt64("id"))
	if err != nil {
		ctx.ServerError("GetPushSubscription", err)
		return
	} else if !has {
		ctx.JSONErrorNotFound()
		return
	}
	limitKey := "webpush-test:" + strconv.FormatInt(ctx.Doer.ID, 10)
	if cache.GetCache().IsExist(limitKey) {
		ctx.JSONError(ctx.Tr("settings.push.test_wait", pushTestEvery))
		return
	}
	_ = cache.GetCache().Put(limitKey, "1", pushTestEvery)
	webpush_service.Enqueue(&webpush_service.Item{
		UserID:   ctx.Doer.ID,
		DeviceID: device.ID,
		Event:    webpush_service.EventTest,
		Title:    ctx.Locale.TrString("settings.push.test_title"),
		Body:     ctx.Locale.TrString("settings.push.test_body"),
		URL:      setting.AppSubURL + pushSettingsPath,
		Tag:      "test",
		Renotify: true,
	})
	ctx.Flash.Success(ctx.Tr("settings.push.test_sent"))
	ctx.JSONRedirect(setting.AppSubURL + pushSettingsPath)
}

// NotificationsPushEventsPost saves which events push.
func NotificationsPushEventsPost(ctx *context.Context) {
	on := map[webpush_service.Event]bool{}
	for _, e := range webpush_service.Events {
		on[e.Event] = ctx.FormBool("event_" + string(e.Event))
	}
	if err := webpush_service.SavePreferences(ctx, ctx.Doer.ID, on); err != nil {
		ctx.ServerError("SavePreferences", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.push.events_saved"))
	ctx.Redirect(setting.AppSubURL + pushSettingsPath)
}

// NotificationsPushViewingPost is an open page saying it shows a task or issue, or no longer does, so the doer's
// pushes about it wait meanwhile.
func NotificationsPushViewingPost(ctx *context.Context) {
	if !webpush_service.SetViewing(ctx.Doer.ID, ctx.FormString("tag"), ctx.FormBool("clear")) {
		ctx.Status(http.StatusBadRequest)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// deviceLabel names a device for the list from its User-Agent, as "Chrome on Android"; never more than that.
func deviceLabel(ua string) string {
	browser := "Browser"
	for _, b := range []struct{ token, name string }{
		{"EdgA/", "Edge"},
		{"Edg/", "Edge"},
		{"SamsungBrowser/", "Samsung Internet"},
		{"OPR/", "Opera"},
		{"Firefox/", "Firefox"},
		{"FxiOS/", "Firefox"},
		{"CriOS/", "Chrome"},
		{"Chrome/", "Chrome"},
		{"Safari/", "Safari"},
	} {
		if strings.Contains(ua, b.token) {
			browser = b.name
			break
		}
	}
	for _, o := range []struct{ token, name string }{
		{"Android", "Android"},
		{"iPhone", "iPhone"},
		{"iPad", "iPad"},
		{"Windows", "Windows"},
		{"Mac OS X", "macOS"},
		{"CrOS", "ChromeOS"},
		{"Linux", "Linux"},
	} {
		if strings.Contains(ua, o.token) {
			return browser + " on " + o.name
		}
	}
	return browser
}
