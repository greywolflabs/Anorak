// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	webpush_service "gitea.dev/services/webpush"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWebPushDevices: a person turns push on for a device in Settings → Notifications and sends it a test; the same
// device subscribing as someone else moves to them; a push service saying the device is gone removes it; mentions
// push as the person chose. Nobody reaches another person's device, http endpoints and an eleventh device are refused.
func TestWebPushDevices(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.PushSubscription)))
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()

	var mu sync.Mutex
	var auths, encodings, topics []string
	var answer atomic.Int32
	answer.Store(http.StatusCreated)
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths, encodings = append(auths, r.Header.Get("Authorization")), append(encodings, r.Header.Get("Content-Encoding"))
		topics = append(topics, r.Header.Get("Topic"))
		mu.Unlock()
		w.WriteHeader(int(answer.Load()))
	}))
	defer service.Close()
	transport := egress.NewSecurityPolicy("webpush").NewHTTPTransport()
	serviceTransport, ok := service.Client().Transport.(*http.Transport)
	require.True(t, ok)
	transport.TLSClientConfig = serviceTransport.TLSClientConfig
	defer webpush_service.SetHTTPClientForTest(&http.Client{Transport: transport, Timeout: 5 * time.Second})()
	sent := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(auths)
	}

	browserKey, err := ecdh.P256().GenerateKey(rand.Reader)
	require.NoError(t, err)
	secret := make([]byte, 16)
	_, _ = rand.Read(secret)
	p256dh, auth := base64.RawURLEncoding.EncodeToString(browserKey.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(secret)
	endpoint := service.URL + "/push/device-1"
	subscribe := func(sess *TestSession, endpoint string, status int) {
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/subscribe", map[string]string{
			"endpoint": endpoint, "p256dh": p256dh, "auth": auth,
		}), status)
	}
	alice, bob := loginUser(t, "user2"), loginUser(t, "user4")

	subscribe(alice, endpoint, http.StatusOK)
	device := unittest.AssertExistsAndLoadBean(t, &anorak_model.PushSubscription{UserID: 2})
	assert.NotContains(t, device.P256dh, p256dh) // stored encrypted
	doc := NewHTMLParser(t, alice.MakeRequest(t, NewRequest(t, "GET", "/user/settings/notifications"), http.StatusOK).Body)
	assert.Equal(t, 1, doc.Find(`.push-device[data-endpoint-hash="`+device.EndpointHash+`"]`).Length())
	key, _ := doc.Find("#push-settings").Attr("data-public-key")
	assert.Len(t, key, 87) // a 65-byte point in unpadded base64url
	subscribe(alice, "http://127.0.0.1/push/plain", http.StatusBadRequest)

	id := map[string]string{"id": strconv.FormatInt(device.ID, 10)}
	bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/test", id), http.StatusNotFound)
	bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/remove", id), http.StatusNotFound)

	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/test", id), http.StatusOK)
	require.Eventually(t, func() bool { return sent() == 1 }, 10*time.Second, 20*time.Millisecond, "the queue sends the test")
	mu.Lock()
	assert.True(t, strings.HasPrefix(auths[0], "vapid t="), auths[0])
	assert.True(t, strings.HasSuffix(auths[0], ", k="+key))
	assert.Equal(t, "aes128gcm", encodings[0])
	mu.Unlock()
	require.Eventually(t, func() bool {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.PushSubscription{ID: device.ID}).LastUsedUnix > 0
	}, 5*time.Second, 20*time.Millisecond)
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/test", id), http.StatusBadRequest) // once per 10 s

	subscribe(bob, endpoint, http.StatusOK) // the same browser, now signed in as bob
	unittest.AssertNotExistsBean(t, &anorak_model.PushSubscription{UserID: 2})
	moved := unittest.AssertExistsAndLoadBean(t, &anorak_model.PushSubscription{UserID: 4})
	assert.Equal(t, device.ID, moved.ID)

	answer.Store(http.StatusGone)
	bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/test", id), http.StatusOK)
	require.Eventually(t, func() bool {
		return unittest.GetCount(t, &anorak_model.PushSubscription{ID: device.ID}) == 0
	}, 10*time.Second, 20*time.Millisecond, "a gone device is removed")

	// bob mentions alice: one push per issue within 10 s, none for the issue her open page shows or once she turned
	// mentions off; the push service sees only the issue's tag
	answer.Store(http.StatusCreated)
	subscribe(alice, service.URL+"/push/device-2", http.StatusOK)
	flush := func() { require.NoError(t, queue.GetManager().FlushAll(t.Context(), 10*time.Second)) }
	topicsAfter := func(n int) []string {
		flush()
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(topics[n:])
	}
	before := sent()
	testIssueAddComment(t, bob, "/user2/repo1/issues/1", "@user2 have a look", "")
	testIssueAddComment(t, bob, "/user2/repo1/issues/1", "@user2 and again", "")
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/viewing", map[string]string{"tag": "issue-5"}), http.StatusNoContent)
	testIssueAddComment(t, bob, "/user2/repo1/issues/4", "@user2 while you look", "")
	assert.Equal(t, []string{"issue-1"}, topicsAfter(before))
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/viewing", map[string]string{"tag": "../x"}), http.StatusBadRequest)
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/notifications/push/events", map[string]string{"event_needs_you": "on"}), http.StatusSeeOther)
	testIssueAddComment(t, bob, "/user2/repo1/pulls/2", "@user2 a pull", "")
	assert.Equal(t, []string{"issue-1"}, topicsAfter(before))
	require.NoError(t, anorak_model.DeletePushSubscriptionByEndpoint(t.Context(), 2, service.URL+"/push/device-2"))

	for i := range anorak_model.MaxPushDevices {
		subscribe(alice, service.URL+"/push/many-"+strconv.Itoa(i), http.StatusOK)
	}
	subscribe(alice, service.URL+"/push/one-too-many", http.StatusBadRequest)
	assert.Equal(t, anorak_model.MaxPushDevices, unittest.GetCount(t, &anorak_model.PushSubscription{UserID: 2}))
	subscribe(bob, service.URL+"/push/shared", http.StatusOK)
	subscribe(alice, service.URL+"/push/shared", http.StatusBadRequest) // full, but bob's device no longer gets his
	unittest.AssertNotExistsBean(t, &anorak_model.PushSubscription{UserID: 4})
}
