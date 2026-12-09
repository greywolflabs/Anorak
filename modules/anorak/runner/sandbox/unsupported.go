// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package sandbox

import "errors"

var errUnsupported = errors.New("the Unix-user sandbox needs Linux or macOS")
