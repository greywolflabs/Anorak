// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Options are the push service hints of one message (RFC 8030).
type Options struct {
	TTL     time.Duration // how long the service keeps it for an offline device
	Topic   string        // a newer message with the same topic replaces one not delivered yet; URL-safe, at most 32 characters
	Urgency string        // very-low, low, normal or high; empty is normal
}

// Send encrypts payload for the subscription and posts it, returning the push service's status code.
func Send(ctx context.Context, client *http.Client, vapid *VAPID, sub *Subscription, payload []byte, opts Options) (int, error) {
	body, err := Encrypt(sub, payload)
	if err != nil {
		return 0, err
	}
	auth, err := vapid.Authorization(sub.Endpoint)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(opts.TTL/time.Second)))
	if opts.Topic != "" {
		req.Header.Set("Topic", opts.Topic)
	}
	if opts.Urgency != "" {
		req.Header.Set("Urgency", opts.Urgency)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4*1024)) // lets the connection be reused
	return resp.StatusCode, nil
}
