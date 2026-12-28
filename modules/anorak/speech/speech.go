// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package speech turns sound into text through a speech server the admin runs
// (issue 1666, rule 8): a whisper.cpp server, or anything with an
// OpenAI-style transcription address (OpenAI, Speaches, faster-whisper servers).
package speech

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"gitea.dev/modules/json"
	"gitea.dev/modules/proxy"
)

const (
	KindOpenAI     = "openai"     // POST /v1/audio/transcriptions
	KindWhisperCpp = "whispercpp" // POST /inference

	defaultModel   = "whisper-1"
	maxAnswer      = 1024 * 1024
	maxRedirects   = 3
	maxServerWords = 200
)

// Reason is why a call failed, in words a person can act on.
type Reason string

const (
	ReasonNoAnswer    Reason = "no_answer"
	ReasonKeyWrong    Reason = "key_wrong"
	ReasonNotSpeech   Reason = "not_speech_server"
	ReasonServerError Reason = "server_error"
	ReasonRedirect    Reason = "redirect"
)

// Error is a failed call. Message is the server's own short explanation of a ReasonServerError, with the key taken
// out; it never holds the address or the key.
type Error struct {
	Reason  Reason
	Status  int
	Message string
}

func (e *Error) Error() string {
	switch e.Reason {
	case ReasonNoAnswer:
		return "the speech server didn't answer"
	case ReasonKeyWrong:
		return "the speech server says the key is wrong"
	case ReasonNotSpeech:
		return "the address isn't a speech server"
	case ReasonRedirect:
		return "the speech server sent Anorak to another address, which it doesn't follow"
	}
	return strings.TrimSpace(fmt.Sprintf("the speech server answered with an error (%d) %s", e.Status, e.Message))
}

// Request is one clip to write out.
type Request struct {
	Address  string // the admin's address: a base, or a full /inference or /v1/audio/transcriptions one
	Key      string
	Kind     string // the kind found before, tried first; empty tries both
	Model    string // for OpenAI-style servers; empty picks one from the server's list
	Language string // a Whisper language code, empty or DetectFromSound to detect
	Prompt   string // words it should know and what was said before, as a hint
	WAV      []byte // 16 kHz mono 16-bit
}

// Result is what the server heard.
type Result struct {
	Text  string
	Kind  string
	Model string // the model asked for, OpenAI-style servers only
	Took  time.Duration
}

// Client calls speech servers. It never follows a redirect to another host.
type Client struct {
	http *http.Client
}

// NewClient makes a client whose calls give up after timeout.
func NewClient(timeout time.Duration) *Client {
	return &Client{http: &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) {
			if p := proxy.Proxy(); p != nil { // read per call, as app.ini loads after the client is made
				return p(req)
			}
			return nil, nil // no proxy
		}},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// a 301, 302 or 303 turns the POST into a GET, which no speech server answers
			if len(via) >= maxRedirects || req.Method != via[0].Method || req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
				return errRedirect
			}
			return nil
		},
	}}
}

var errRedirect = errors.New("redirect elsewhere")

// errNotThisKind is an address that doesn't take this kind of call: the other kind is tried.
var errNotThisKind = errors.New("not this kind")

// Root is the address without the kind's own path, so a pasted /inference or /v1/audio/transcriptions works as well
// as the base.
func Root(address string) string {
	root := strings.TrimRight(strings.TrimSpace(address), "/")
	for _, suffix := range []string{"/inference", "/audio/transcriptions", "/v1"} {
		root = strings.TrimSuffix(root, suffix)
	}
	return root
}

// Transcribe writes the clip out. Both kinds are tried, the one found before first, and the result says which
// answered. When neither does, the most telling failure is returned: a wrong key or the server's own error over one
// that answers but isn't a speech server.
func (c *Client) Transcribe(ctx context.Context, req Request) (*Result, error) {
	kinds := []string{KindOpenAI, KindWhisperCpp}
	if req.Kind == KindWhisperCpp {
		slices.Reverse(kinds)
	}
	root := Root(req.Address)
	var failed *Error
	for _, kind := range kinds {
		res, err := c.call(ctx, kind, root, req)
		var e *Error
		switch {
		case err == nil:
			return res, nil
		case errors.Is(err, errNotThisKind):
		case !errors.As(err, &e) || e.Reason == ReasonNoAnswer || e.Reason == ReasonRedirect:
			return nil, err // the other kind is at the same server
		case failed == nil || failed.Reason == ReasonNotSpeech:
			failed = e
		}
	}
	if failed == nil {
		failed = &Error{Reason: ReasonNotSpeech}
	}
	return nil, failed
}

func (c *Client) call(ctx context.Context, kind, root string, req Request) (*Result, error) {
	start := time.Now()
	fields := map[string]string{"response_format": "json"}
	if req.Prompt != "" {
		fields["prompt"] = req.Prompt
	}
	var address, model string
	if kind == KindOpenAI {
		address = root + "/v1/audio/transcriptions"
		if model = req.Model; model == "" {
			model = c.pickModel(ctx, root, req.Key)
		}
		fields["model"] = model
		if req.Language != "" && req.Language != DetectFromSound {
			fields["language"] = req.Language
		}
	} else {
		address = root + "/inference"
		fields["language"] = cmp.Or(req.Language, DetectFromSound)
		fields["temperature"] = "0"
	}
	body, contentType, err := multipartBody(fields, req.WAV)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Reason: ReasonNoAnswer}
	}
	httpReq.Header.Set("Content-Type", contentType)
	httpReq.Header.Set("Accept", "application/json")
	if req.Key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+req.Key)
	}
	answer, status, err := c.do(httpReq)
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return nil, errNotThisKind
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, &Error{Reason: ReasonKeyWrong, Status: status}
	case status < 200 || status > 299:
		return nil, &Error{Reason: ReasonServerError, Status: status, Message: serverWords(answer, req.Key)}
	}
	var out struct {
		Text  *string `json:"text"`
		Error any     `json:"error"`
	}
	if json.Unmarshal(answer, &out) != nil || out.Text == nil {
		if out.Error != nil {
			return nil, &Error{Reason: ReasonServerError, Status: status, Message: serverWords(answer, req.Key)}
		}
		return nil, &Error{Reason: ReasonNotSpeech}
	}
	return &Result{Text: strings.TrimSpace(*out.Text), Kind: kind, Model: model, Took: time.Since(start)}, nil
}

// do sends the request and reads at most maxAnswer of the answer.
func (c *Client) do(req *http.Request) ([]byte, int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return nil, 0, &Error{Reason: ReasonRedirect}
		}
		if ctxErr := req.Context().Err(); errors.Is(ctxErr, context.Canceled) {
			return nil, 0, ctxErr
		}
		return nil, 0, &Error{Reason: ReasonNoAnswer}
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, 0, &Error{Reason: ReasonNoAnswer}
	}
	return answer, resp.StatusCode, nil
}

// pickModel is the model an OpenAI-style server is asked for when the admin named none: whisper-1 when it lists it,
// else the first transcription model it lists (Speaches lists the ones it has).
func (c *Client) pickModel(ctx context.Context, root, key string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/v1/models", nil)
	if err != nil {
		return defaultModel
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	answer, status, err := c.do(req)
	if err != nil || status != http.StatusOK {
		return defaultModel
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(answer, &list) != nil {
		return defaultModel
	}
	picked := ""
	for _, m := range list.Data {
		if m.ID == defaultModel {
			return defaultModel
		}
		id := strings.ToLower(m.ID)
		if picked == "" && (strings.Contains(id, "whisper") || strings.Contains(id, "transcribe") || strings.Contains(id, "parakeet")) {
			picked = m.ID
		}
	}
	return cmp.Or(picked, defaultModel)
}

func multipartBody(fields map[string]string, wav []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if err := w.WriteField(name, fields[name]); err != nil {
			return nil, "", err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="speech.wav"`)
	h.Set("Content-Type", "audio/wav")
	part, err := w.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err = part.Write(wav); err != nil {
		return nil, "", err
	}
	if err = w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

// serverWords is the server's own short explanation of an error: a JSON error message or detail, else its text, on
// one line, without the key.
func serverWords(answer []byte, key string) string {
	var shaped struct {
		Error  any `json:"error"`
		Detail any `json:"detail"`
	}
	text := string(answer)
	if json.Unmarshal(answer, &shaped) == nil {
		text = ""
		for _, v := range []any{shaped.Error, shaped.Detail} {
			switch v := v.(type) {
			case string:
				text = cmp.Or(text, v)
			case map[string]any:
				if m, ok := v["message"].(string); ok {
					text = cmp.Or(text, m)
				}
			}
		}
	} else if bytes.Contains(bytes.ToLower(answer[:min(len(answer), 512)]), []byte("<html")) {
		return ""
	}
	if key != "" {
		text = strings.ReplaceAll(text, key, "…")
	}
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if r := []rune(text); len(r) > maxServerWords {
		text = string(r[:maxServerWords]) + "…"
	}
	return text
}

var (
	ErrAddress     = errors.New("use an address that starts with http:// or https://, without a ? or #, at most 512 characters")
	ErrAddressUser = errors.New("put the key in the Key field, not in the address")
)

// CheckAddress reports why an address can't be a speech server's: it must be http:// or https:// with a host, and
// carry no user or password, as the key has its own field.
func CheckAddress(address string) error {
	if len(address) > 512 {
		return ErrAddress
	}
	u, err := url.Parse(strings.TrimSpace(address))
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return ErrAddress
	case u.User != nil:
		return ErrAddressUser
	}
	return nil
}
