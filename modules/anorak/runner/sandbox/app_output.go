// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	// appOutputKeep is how much of an app's latest output its file always holds (decision I).
	appOutputKeep = 256 * 1024
	// appOutputSlack is how far the file grows past appOutputKeep before it is cut back to it.
	appOutputSlack = 64 * 1024
	// appOutputNext is the suffix of the file that replaces the output file when it is cut back.
	appOutputNext = ".next"
)

// appOutput is an app run's output file: appended to, and once it grows appOutputSlack past appOutputKeep, replaced
// by a file of its last appOutputKeep bytes, renamed over it, so a reader opening it finds the old file or the new one
// whole, and its last appOutputKeep bytes are always the run's latest.
type appOutput struct {
	mu   sync.Mutex
	dir  *os.Root
	name string
	f    *os.File
	size int64
}

// createAppOutput starts a run's output file in dir, private to the account, never through a link.
func createAppOutput(dir, name string) (*appOutput, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	o := &appOutput{dir: root, name: name}
	if o.f, err = o.open(name); err != nil {
		root.Close()
		return nil, err
	}
	return o, nil
}

func (o *appOutput) open(name string) (*os.File, error) {
	return o.dir.OpenFile(name, os.O_CREATE|os.O_RDWR|os.O_TRUNC|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
}

func (o *appOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(p) > appOutputKeep {
		p = p[len(p)-appOutputKeep:]
	}
	if _, err := o.f.WriteAt(p, o.size); err != nil {
		return 0, err
	}
	o.size += int64(len(p))
	if o.size <= appOutputKeep+appOutputSlack {
		return n, nil
	}
	tail := make([]byte, appOutputKeep)
	if _, err := o.f.ReadAt(tail, o.size-appOutputKeep); err != nil && err != io.EOF {
		return 0, err
	}
	next, err := o.open(o.name + appOutputNext)
	if err != nil {
		return 0, err
	}
	if _, err := next.Write(tail); err != nil {
		next.Close()
		return 0, err
	}
	if err := o.dir.Rename(o.name+appOutputNext, o.name); err != nil {
		next.Close()
		return 0, err
	}
	o.f.Close()
	o.f, o.size = next, appOutputKeep
	return n, nil
}

// Close closes the file it writes now.
func (o *appOutput) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return errors.Join(o.f.Close(), o.dir.Close())
}

// readAppOutput is at most the last max bytes of an app's output file.
func readAppOutput(path string, maxBytes int64) ([]byte, error) {
	return readAppOutputIn(filepath.Dir(path), filepath.Base(path), maxBytes)
}

// readAppOutputIn is readAppOutput of the file name in dir, never through a link.
func readAppOutputIn(dir, name string, maxBytes int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	n := min(fi.Size(), maxBytes)
	b := make([]byte, n)
	_, err = f.ReadAt(b, fi.Size()-n)
	if err == io.EOF {
		err = nil
	}
	return b, err
}
