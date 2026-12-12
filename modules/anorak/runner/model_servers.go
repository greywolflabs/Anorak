// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The model server checks of docs/anorak/agents.md ("Model servers"): the host asks a model server for its models,
// and in a full check makes one tiny request of each kind, as the person whose engines would call it
//.

// ModelCheckRequest is a check as the launcher's model-server op reads it on its standard input.
type ModelCheckRequest struct {
	URL   string `json:"url"`
	Key   string `json:"key,omitempty"`
	Full  bool   `json:"full,omitempty"`
	Model string `json:"model,omitempty"`
}

// ModelServerSandbox checks a model server as a person's OS user.
type ModelServerSandbox interface {
	CheckModelServer(ctx context.Context, person int64, req *ModelCheckRequest) (*agent.ModelServerCheckResult, error)
}

// Resolver looks up a host name's addresses.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// ModelCheckOptions replace the system's resolver and certificate pool, for tests.
type ModelCheckOptions struct {
	Resolver Resolver
	RootCAs  *x509.CertPool
}

// ProblemCheckFailed is a check the host couldn't run, such as for a person its config no longer maps.
const ProblemCheckFailed = "check_failed"

var errRedirect = errors.New("model servers don't redirect")

// CheckModelServer checks the server at req.URL. It looks the name up once, refuses it when any address is one
// agent.ServerAddrAllowed refuses, and dials only those addresses, never following a redirect or a proxy, so a name
// that changes its answer can't point the check anywhere else.
func CheckModelServer(ctx context.Context, req *ModelCheckRequest, opts ModelCheckOptions) agent.ModelServerCheckResult {
	if u, err := url.Parse(strings.TrimSpace(req.URL)); err == nil {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !agent.ServerAddrAllowed(ip) {
			return agent.ModelServerCheckResult{Problem: agent.ProblemBlockedAddress}
		}
	}
	clean, err := agent.CleanServerURL(req.URL)
	if err != nil {
		return agent.ModelServerCheckResult{Problem: agent.ProblemNotHTTP}
	}
	u, _ := url.Parse(clean)
	host, port := agent.ServerHostPort(u)
	addrs, problem := resolveServer(ctx, host, opts.Resolver)
	if problem != "" {
		return agent.ModelServerCheckResult{Problem: problem}
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: agent.ModelCheckConnect}
			var errs []error
			for _, a := range addrs {
				c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(a.String(), port))
				if err == nil {
					return c, nil
				}
				errs = append(errs, err)
			}
			return nil, errors.Join(errs...)
		},
		TLSClientConfig:     &tls.Config{ServerName: host, RootCAs: opts.RootCAs, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: agent.ModelCheckConnect,
		DisableKeepAlives:   true,
	}
	defer transport.CloseIdleConnections()
	c := &checker{
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect }},
		key:    req.Key,
	}

	start := time.Now()
	status, body, err := c.call(ctx, http.MethodGet, clean+"/v1/models", nil, nil, agent.ModelCheckList, agent.ModelCheckListCap)
	res := agent.ModelServerCheckResult{Millis: time.Since(start).Milliseconds()}
	switch {
	case err != nil:
		res.Problem = problemOf(err)
		if res.Problem == agent.ProblemBadAnswer {
			res.Answered = true
		}
		return res
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		res.Answered, res.Problem = true, agent.ProblemKeyRefused
		return res
	}
	res.Answered = true
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if status/100 != 2 || json.Unmarshal(body, &list) != nil {
		res.Problem = agent.ProblemBadAnswer
		return res
	}
	for _, m := range list.Data {
		if m, ok := agent.SanitizeModel(agent.ModelInfo{ID: m.ID}); ok {
			res.Models = append(res.Models, m)
		}
	}
	res.Models = agent.CleanModels(res.Models)
	if !req.Full {
		return res
	}
	model := req.Model
	if model == "" && len(res.Models) > 0 {
		model = res.Models[0].ID
	}
	if model == "" || !agent.ValidModel(model) {
		return res
	}
	res.Kinds = map[agent.ModelServerKind]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, kind := range agent.ModelServerKinds {
		wg.Go(func() {
			outcome := c.tryKind(ctx, clean, kind, model)
			mu.Lock()
			res.Kinds[kind] = outcome
			mu.Unlock()
		})
	}
	wg.Wait()
	return res
}

func resolveServer(ctx context.Context, host string, r Resolver) ([]netip.Addr, string) {
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		if r == nil {
			r = net.DefaultResolver
		}
		rctx, cancel := context.WithTimeout(ctx, agent.ModelCheckResolve)
		found, err := r.LookupIPAddr(rctx, host)
		cancel()
		if err != nil {
			return nil, agent.ProblemNoAnswer
		}
		for _, a := range found {
			if ip, ok := netip.AddrFromSlice(a.IP); ok {
				addrs = append(addrs, ip.Unmap())
			}
		}
	}
	if len(addrs) == 0 {
		return nil, agent.ProblemNoAnswer
	}
	if slices.ContainsFunc(addrs, func(a netip.Addr) bool { return !agent.ServerAddrAllowed(a) }) {
		return nil, agent.ProblemBlockedAddress
	}
	return addrs, ""
}

type checker struct {
	client *http.Client
	key    string
}

var errTooLong = errors.New("the answer is too long")

// call makes one request and reads at most limit bytes of its answer.
func (c *checker) call(ctx context.Context, method, target string, body any, header http.Header, timeout time.Duration, limit int) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, in)
	if err != nil {
		return 0, nil, err
	}
	maps.Copy(req.Header, header)
	req.Header.Set("User-Agent", "Anorak/"+Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("X-Api-Key", c.key)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(out) > limit {
		return resp.StatusCode, nil, errTooLong
	}
	return resp.StatusCode, out, nil
}

// tryKind makes the smallest request of kind on model and says what it got.
func (c *checker) tryKind(ctx context.Context, base string, kind agent.ModelServerKind, model string) string {
	hi := []map[string]string{{"role": "user", "content": "hi"}}
	var path string
	var body map[string]any
	var header http.Header
	switch kind {
	case agent.KindAnthropic:
		path, body, header = "/v1/messages", map[string]any{"model": model, "max_tokens": 1, "messages": hi}, http.Header{"Anthropic-Version": {"2023-06-01"}}
	case agent.KindResponses:
		path, body = "/v1/responses", map[string]any{"model": model, "input": "hi", "max_output_tokens": 16}
	default:
		path, body = "/v1/chat/completions", map[string]any{"model": model, "max_tokens": 1, "messages": hi}
	}
	status, _, err := c.call(ctx, http.MethodPost, base+path, body, header, agent.ModelCheckKind, agent.ModelCheckAnswerCap)
	switch {
	case err != nil && !errors.Is(err, errTooLong):
		return agent.KindError
	case status/100 == 2:
		return agent.KindWorks
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return agent.KindKeyRefused
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return agent.KindMissing
	}
	return agent.KindError
}

// problemOf names what a failed request ran into, never with the server's own words.
func problemOf(err error) string {
	var record tls.RecordHeaderError
	switch {
	case errors.Is(err, errRedirect):
		return agent.ProblemRedirect
	case errors.Is(err, errTooLong):
		return agent.ProblemBadAnswer
	case errors.As(err, new(*tls.CertificateVerificationError)), errors.As(err, &record), errors.As(err, new(tls.AlertError)):
		return agent.ProblemTLS
	case strings.Contains(err.Error(), "malformed HTTP"):
		return agent.ProblemNotHTTP
	}
	return agent.ProblemNoAnswer
}

func (r *Runner) modelChecks() bool {
	_, ok := r.sandbox.(ModelServerSandbox)
	return ok
}

// modelCheckRoom is how many model server checks the host could start now, which it tells the server when it asks for
// work.
func (r *Runner) modelCheckRoom() int {
	if !r.modelChecks() || r.isRetiring() {
		return 0
	}
	return cap(r.modelCheckSlots) - len(r.modelCheckSlots)
}

// startModelChecks runs the checks the server handed out; one the host has no room for, or gets while retiring, goes
// back as busy.
func (r *Runner) startModelChecks(ctx context.Context, jobs ...agent.ModelServerCheck) {
	for _, job := range jobs {
		if r.isRetiring() {
			r.wg.Go(func() { r.sendModelCheckResult(ctx, &job, agent.ModelServerCheckResult{Busy: true}) })
			continue
		}
		select {
		case r.modelCheckSlots <- struct{}{}:
			r.wg.Go(func() {
				defer func() { <-r.modelCheckSlots }()
				jctx, cancel := context.WithDeadline(ctx, job.ExpiresAt)
				defer cancel()
				r.sendModelCheckResult(ctx, &job, r.runModelCheck(jctx, &job))
			})
		default:
			r.wg.Go(func() { r.sendModelCheckResult(ctx, &job, agent.ModelServerCheckResult{Busy: true}) })
		}
	}
}

// runModelCheck checks as the job's person, or as the host's own account for the admin's server.
func (r *Runner) runModelCheck(ctx context.Context, job *agent.ModelServerCheck) agent.ModelServerCheckResult {
	req := &ModelCheckRequest{URL: job.URL, Key: job.Key, Full: job.Full, Model: job.Model}
	if job.Person == 0 {
		return CheckModelServer(ctx, req, ModelCheckOptions{})
	}
	if job.Key != "" {
		r.redact.register(job.Key)
		defer r.redact.unregister(job.Key)
	}
	sb, ok := r.sandbox.(ModelServerSandbox)
	if !ok {
		return agent.ModelServerCheckResult{Busy: true}
	}
	res, err := sb.CheckModelServer(ctx, job.Person, req)
	if err != nil {
		r.log.Warn("check a model server", "job", strconv.FormatInt(job.ID, 10), "person", job.Person, "err", r.redact.sanitizeError(err))
		return agent.ModelServerCheckResult{Problem: ProblemCheckFailed}
	}
	return *res
}

func (r *Runner) sendModelCheckResult(ctx context.Context, job *agent.ModelServerCheck, res agent.ModelServerCheckResult) {
	res.ClaimGen = job.ClaimGen
	err := sendRetrying(ctx, 30*time.Second, mcpSends, mcpSendRetry, func(ctx context.Context) error {
		return r.client.ModelServerCheckResult(ctx, job.ID, &res)
	})
	if err != nil {
		r.log.Warn("send a model server check's result", "job", strconv.FormatInt(job.ID, 10), "err", err)
	}
}
