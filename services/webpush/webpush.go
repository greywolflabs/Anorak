// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package webpush sends push notifications to the phones and browsers people turned them on for.
package webpush

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	activities_model "gitea.dev/models/activities"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/webpush"
	notify_service "gitea.dev/services/notify"
)

const (
	vapidStateKey = "webpush-vapid"
	sendTimeout   = 10 * time.Second
	pushTTL       = 24 * time.Hour // a phone offline longer than a day gets the inbox, not old buzzes
	titleRunes    = 80
	bodyRunes     = 200
)

// Item is one push for one person, queued and decided at send time.
type Item struct {
	UserID   int64     `json:"user_id"`
	DeviceID int64     `json:"device_id,omitempty"` // only this one of the person's devices
	Event    Event     `json:"event"`
	RepoID   int64     `json:"repo_id,omitempty"` // the person must still read Unit of it when it's sent
	Unit     unit.Type `json:"unit,omitempty"`
	Title    string    `json:"title,omitempty"` // as given, or made from Event in the person's language
	Body     string    `json:"body,omitempty"`
	Doer     string    `json:"doer,omitempty"`    // who did it, for the inbox events' titles
	Subject  string    `json:"subject,omitempty"` // the task's or issue's title, the body before the repo
	Repo     string    `json:"repo,omitempty"`    // owner/repo, after the subject
	URL      string    `json:"url"`
	Tag      string    `json:"tag"` // one notification per tag on the device; a newer one replaces it
	Renotify bool      `json:"renotify,omitempty"`
	Urgent   bool      `json:"urgent,omitempty"`
}

// payload is what the service worker shows; it never carries more than titles.
type payload struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	URL      string `json:"url"`
	Tag      string `json:"tag"`
	Renotify bool   `json:"renotify,omitempty"`
	Unread   int64  `json:"unread"`
}

var (
	pushQueue  *queue.WorkerPoolQueue[*Item]
	httpClient *http.Client

	vapidMu sync.Mutex
	vapid   *webpush.VAPID
)

// Init starts the send queue.
func Init() error {
	transport := egress.NewSecurityPolicy("webpush").NewHTTPTransport()
	httpClient = &http.Client{
		Timeout:       sendTimeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	pushQueue = queue.CreateSimpleQueue(graceful.GetManager().ShutdownContext(), "webpush", handle)
	if pushQueue == nil {
		return errors.New("unable to create webpush queue")
	}
	go graceful.GetManager().RunWithCancel(pushQueue)
	notify_service.RegisterNotifier(&notifier{})
	return nil
}

// SetHTTPClientForTest makes sends go through client until the returned func restores the real one.
func SetHTTPClientForTest(client *http.Client) func() {
	old := httpClient
	httpClient = client
	return func() { httpClient = old }
}

// Enqueue queues pushes; a crash before they're sent loses them, which is fine for a notification.
func Enqueue(items ...*Item) {
	if pushQueue == nil { // not started, as in unit tests
		return
	}
	for _, item := range items {
		if err := pushQueue.Push(item); err != nil {
			log.Error("webpush: queue: %v", err)
		}
	}
}

// VAPID is the instance's signing key, made the first time it's needed and kept, encrypted, in the database.
func VAPID(ctx context.Context) (*webpush.VAPID, error) {
	vapidMu.Lock()
	defer vapidMu.Unlock()
	if vapid != nil {
		return vapid, nil
	}
	stored, err := system_model.GetAppStateContent(ctx, vapidStateKey)
	if err != nil {
		return nil, err
	}
	if stored == "" {
		key, err := webpush.GenerateVAPIDKey()
		if err != nil {
			return nil, err
		}
		if stored, err = secret.EncryptSecret(setting.SecretKey, key); err != nil {
			return nil, err
		}
		// another process may have made one first: an insert, never an overwrite, then whatever won
		if _, err := db.GetEngine(ctx).Insert(&system_model.AppState{ID: vapidStateKey, Content: stored}); err != nil {
			log.Trace("webpush: VAPID key insert lost a race: %v", err)
		}
		if stored, err = system_model.GetAppStateContent(ctx, vapidStateKey); err != nil {
			return nil, err
		}
	}
	key, err := secret.DecryptSecret(setting.SecretKey, stored)
	if err != nil {
		return nil, fmt.Errorf("decrypt VAPID key: %w", err)
	}
	v, err := webpush.NewVAPID(key, setting.AppURL)
	if err != nil {
		return nil, err
	}
	vapid = v
	return v, nil
}

// Subscribe turns push on for a device of user's, after checking what the browser sent.
func Subscribe(ctx context.Context, userID int64, endpoint, p256dh, auth, label string) error {
	sub, err := webpush.ParseSubscription(endpoint, p256dh, auth)
	if err != nil {
		return err
	}
	encKey, err := secret.EncryptSecret(setting.SecretKey, p256dh)
	if err != nil {
		return err
	}
	encAuth, err := secret.EncryptSecret(setting.SecretKey, auth)
	if err != nil {
		return err
	}
	return anorak_model.SavePushSubscription(ctx, &anorak_model.PushSubscription{
		UserID:   userID,
		Endpoint: sub.Endpoint,
		P256dh:   encKey,
		Auth:     encAuth,
		Label:    truncate(label, 100),
	})
}

func handle(items ...*Item) []*Item {
	ctx := graceful.GetManager().ShutdownContext()
	for _, item := range items {
		if err := send(ctx, item); err != nil {
			log.Error("webpush: user %d: %v", item.UserID, err)
		}
	}
	return nil // never retried: a late notification is worse than none
}

// allowed checks at send time what may have changed since the push was queued.
func allowed(ctx context.Context, item *Item) (*user_model.User, bool, error) {
	user, err := user_model.GetUserByID(ctx, item.UserID)
	if user_model.IsErrUserNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	if !user.IsActive || user.ProhibitLogin {
		return nil, false, nil
	}
	if item.RepoID > 0 {
		repo, err := repo_model.GetRepositoryByID(ctx, item.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return nil, false, nil
		} else if err != nil {
			return nil, false, err
		}
		perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, user)
		if err != nil {
			return nil, false, err
		}
		if !perm.CanRead(item.Unit) {
			return nil, false, nil
		}
	}
	if item.Event == EventTest {
		return user, true, nil
	}
	wants, err := Wants(ctx, item.UserID, item.Event)
	return user, wants, err
}

// projectName names a project's push by its name, as of the send, not by its address; a code repo keeps its owner/repo.
func projectName(ctx context.Context, item *Item) {
	if item.RepoID <= 0 || item.Repo == "" {
		return
	}
	project, err := anorak_model.ProjectOf(ctx, item.RepoID)
	if err != nil {
		log.Error("webpush: project of repo %d: %v", item.RepoID, err) // the address still says where
		return
	}
	if project != nil {
		item.Repo = project.Name
	}
}

// compose fills an event's title and its body, "subject · owner/repo", shortening the subject, never the repo.
func compose(item *Item, locale translation.Locale) {
	if item.Title == "" {
		var args []any
		if item.Doer != "" { // only the inbox events' titles name who did it; an extra arg prints %!(EXTRA ...)
			args = append(args, item.Doer)
		}
		item.Title = locale.TrString("settings.push.title."+string(item.Event), args...)
	}
	if item.Body != "" || item.Subject == "" {
		item.Body = truncate(item.Body, bodyRunes)
		return
	}
	if item.Repo == "" {
		item.Body = truncate(item.Subject, bodyRunes)
		return
	}
	suffix := " · " + item.Repo
	item.Body = truncate(item.Subject, max(bodyRunes-utf8.RuneCountInString(suffix), 20)) + suffix
}

func send(ctx context.Context, item *Item) error {
	user, ok, err := allowed(ctx, item)
	if err != nil || !ok {
		return err
	}
	if item.Event != EventTest && watching(item.UserID, item.Tag) {
		return nil
	}
	subs, err := anorak_model.ListPushSubscriptions(ctx, item.UserID)
	if err != nil || len(subs) == 0 {
		return err
	}
	if gap := repeatGap[item.Event]; gap > 0 && !Once("webpush-again:"+strconv.FormatInt(item.UserID, 10)+":"+item.Tag, gap) {
		return nil // only pushes that would be shown take the slot, so a muted mention never hides a wanted assignment
	}
	projectName(ctx, item)
	compose(item, translation.NewLocale(user.Language))
	v, err := VAPID(ctx)
	if err != nil {
		return err
	}
	unread, err := db.Count[activities_model.Notification](ctx, activities_model.FindNotificationOptions{
		UserID: item.UserID,
		Status: []activities_model.NotificationStatus{activities_model.NotificationStatusUnread},
	})
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload{
		Title:    truncate(item.Title, titleRunes),
		Body:     item.Body,
		URL:      item.URL,
		Tag:      item.Tag,
		Renotify: item.Renotify,
		Unread:   unread,
	})
	if err != nil {
		return err
	}
	opts := webpush.Options{TTL: pushTTL, Topic: topic(item.Tag), Urgency: "normal"}
	if item.Urgent {
		opts.Urgency = "high"
	}
	for _, sub := range subs {
		if item.DeviceID != 0 && sub.ID != item.DeviceID {
			continue
		}
		sendTo(ctx, v, sub, body, opts)
	}
	return nil
}

func sendTo(ctx context.Context, v *webpush.VAPID, row *anorak_model.PushSubscription, body []byte, opts webpush.Options) {
	host := hostOf(row.Endpoint) // logs name the push service only, never the device's endpoint or keys
	p256dh, err := secret.DecryptSecret(setting.SecretKey, row.P256dh)
	if err != nil {
		log.Error("webpush: device %d: decrypt: %v", row.ID, err)
		return
	}
	auth, err := secret.DecryptSecret(setting.SecretKey, row.Auth)
	if err != nil {
		log.Error("webpush: device %d: decrypt: %v", row.ID, err)
		return
	}
	sub, err := webpush.ParseSubscription(row.Endpoint, p256dh, auth)
	if err != nil {
		log.Error("webpush: device %d: %v", row.ID, err)
		return
	}
	status, err := webpush.Send(ctx, httpClient, v, sub, body, opts)
	switch {
	case err != nil:
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err // without the endpoint
		}
		log.Warn("webpush: send to %s: %v", host, err)
	case status >= 200 && status < 300:
		if err := anorak_model.TouchPushSubscription(ctx, row.ID); err != nil {
			log.Error("webpush: device %d: %v", row.ID, err)
		}
	case status == http.StatusNotFound || status == http.StatusGone:
		if err := anorak_model.ForgetPushSubscription(ctx, row); err != nil {
			log.Error("webpush: device %d: %v", row.ID, err)
		}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		log.Error("webpush: %s refused the VAPID signature (%d)", host, status)
	default:
		log.Warn("webpush: %s answered %d", host, status)
	}
}

func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil {
		return u.Host
	}
	return "?"
}

// topic makes a tag a valid Topic header (RFC 8030: URL-safe base64 characters, at most 32).
func topic(tag string) string {
	t := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, tag)
	if len(t) > 32 {
		return ""
	}
	return t
}

func truncate(s string, runes int) string {
	if utf8.RuneCountInString(s) <= runes {
		return s
	}
	r := []rune(s)
	return string(r[:runes-1]) + "…"
}
