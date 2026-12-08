// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux

package sandbox

import (
	"errors"
	"os"
	"os/exec"
)

var errUnsupported = errors.New("the Unix-user sandbox needs Linux")

type superviseOpts struct{ stop chan os.Signal }

func superviseWith(*exec.Cmd, int, superviseOpts) (int, error) { return -1, errUnsupported }

func stopSignals() chan os.Signal { return make(chan os.Signal, 1) }

func (layout) holdExecution(string) (func(), error) { return nil, errUnsupported }

func (layout) probe([]string) (*ProbeResponse, error) { return nil, errUnsupported }

func holdMCPLock(string) (func(), error) { return nil, errUnsupported }

func takeMCPLock(string) (func(), bool) { return nil, false }
