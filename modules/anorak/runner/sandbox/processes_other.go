// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package sandbox

func listProcesses(int) ([]procPaths, error) { return nil, errUnsupported }
