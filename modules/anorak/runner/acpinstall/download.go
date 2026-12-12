// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package acpinstall downloads an agent from the ACP list, checks it against the checksum pinned for it, unpacks it and
// writes down every installed file, so a host can check them again before each start.
package acpinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"time"
)

var (
	ErrMismatch = errors.New("the download doesn't match the checksum pinned for it")
	ErrTooBig   = errors.New("the download is bigger than Anorak takes")
)

// DownloadTimeout bounds one download.
const DownloadTimeout = 10 * time.Minute

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidSHA256 reports whether sum is a sha256 in lowercase hex.
func ValidSHA256(sum string) bool { return sha256Re.MatchString(sum) }

// Client is the HTTP client downloads use: the environment's proxy, and only https all the way, redirects too.
func Client() *http.Client {
	return &http.Client{
		Timeout:   DownloadTimeout,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 30 * time.Second},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("a download redirected to %s, not https", req.URL.Redacted())
			}
			if len(via) >= 10 {
				return errors.New("a download redirected more than 10 times")
			}
			return nil
		},
	}
}

// Download fetches rawURL, an https address, into a new file at path, and keeps it only when it has at most limit
// bytes and its sha256 is sum: any check that fails removes it, and nothing from it is ever run before that.
func Download(ctx context.Context, c *http.Client, rawURL, sum, path string, limit int64) (err error) {
	if !ValidSHA256(sum) {
		return errors.New("a pinned checksum is a sha256 in lowercase hex")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("a download's address is https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Anorak agent host ("+runtime.GOOS+")")
	httpsOnly := *c // whatever client the caller passes, no redirect leaves https
	httpsOnly.CheckRedirect = Client().CheckRedirect
	resp, err := httpsOnly.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the download answered %s", resp.Status)
	}
	if resp.ContentLength > limit {
		return ErrTooBig
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return ErrTooBig
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return ErrMismatch
	}
	return nil
}
