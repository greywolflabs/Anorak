// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package sandbox

func rootOwned(string) error { return errUnsupported }

func rootOnlyChain(string) error { return errUnsupported }

func ownedBy(int, ...string) error { return errUnsupported }

func freeBytes(string) (int64, error) { return 0, errUnsupported }

func sameFilesystem(string, string) (bool, error) { return false, errUnsupported }

const openNonBlock = 0
