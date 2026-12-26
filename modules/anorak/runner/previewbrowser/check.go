// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"context"
	"fmt"
	"time"
)

// checkPage is what the self-check's tab shows, which needs no network.
const checkPage = "data:text/html,<body style=background:#264653><h1 style=color:#fff>Anorak</h1>"

// checkWithin bounds the whole self-check: a box, Chrome's start and one picture.
const checkWithin = 60 * time.Second

// Check is a host's self-check of its preview browser (docs/anorak/agents.md, "What the host reports"): it starts a
// box through launch exactly as a picture would, which proves the box has no route and Chrome starts with its own
// sandbox inside it, checks the version, takes one screencast frame of a page, and stops it.
func Check(ctx context.Context, launch Launch, uid int, want string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkWithin)
	defer cancel()
	frames := make(chan string, 1)
	b, err := Start(ctx, launch, uid, 1, want, func(e Event) {
		if e.Method == "Page.screencastFrame" {
			select {
			case frames <- e.Session:
			default:
			}
		}
	})
	if err != nil {
		return "", err
	}
	defer b.Stop()
	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := b.CDP.Call(ctx, "", "Target.createTarget", map[string]any{"url": checkPage}, &target); err != nil {
		return b.Version, fmt.Errorf("Target.createTarget: %w", err)
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := b.CDP.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached); err != nil {
		return b.Version, fmt.Errorf("Target.attachToTarget: %w", err)
	}
	s := attached.SessionID
	for _, c := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Page.startScreencast", map[string]any{"format": "jpeg", "quality": 50, "maxWidth": 320, "maxHeight": 200}},
	} {
		if err := b.CDP.Call(ctx, s, c.method, c.params, nil); err != nil {
			return b.Version, fmt.Errorf("%s: %w", c.method, err)
		}
	}
	select {
	case <-frames:
		return b.Version, nil
	case <-ctx.Done():
		return b.Version, ErrNoFrame
	}
}
