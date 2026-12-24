// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent_test

import (
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompileRule(t *testing.T) {
	for pattern, why := range map[string]string{
		`password=.*`:       "unbounded",
		`tok_[a-z]+`:        "unbounded",
		`tok_[a-z]{8,}`:     "unbounded",
		`[a-z]{1,5000}`:     "over the limit",
		`x?`:                "matches empty text",
		`(`:                 "invalid",
		`[\x{10000}]{1025}`: "over the limit in bytes, not runes",
	} {
		_, err := agent.CompileRule("r", pattern)
		assert.Error(t, err, "%s: %s", pattern, why)
	}
	_, err := agent.CompileRule("r", `tok_[a-z0-9]{8,64}|(?i:key)-\d{4}`)
	assert.NoError(t, err)
	for _, r := range agent.BuiltinRules {
		assert.NotEmpty(t, r.Name)
	}
}

func newSanitizer(t *testing.T) *agent.Sanitizer {
	s, err := agent.NewSanitizer(agent.BuiltinRules, agenttest.RegisteredSecret)
	require.NoError(t, err)
	return s
}

func TestSanitizerFixtures(t *testing.T) {
	s := newSanitizer(t)
	for _, f := range agenttest.SecretFixtures {
		out := s.String(f.Text)
		assert.Contains(t, out, "[REDACTED:"+f.Name+"]", f.Name)
		agenttest.AssertNoSecrets(t, out)
	}
	out := s.String("token=" + url.QueryEscape(agenttest.RegisteredSecret+"/x"))
	assert.Contains(t, out, "[REDACTED:secret]", "the URL-encoded form of a registered secret")
	assert.Equal(t, "plain text stays", s.String("plain text stays"))
	assert.Equal(t, "commit 4b825dc642cb6eb9a060e54bf8d69288fbee4904", s.String("commit 4b825dc642cb6eb9a060e54bf8d69288fbee4904"), "commit IDs are not secrets")

	_, err := agent.NewSanitizer(nil, "")
	assert.Error(t, err)
	_, err = agent.NewSanitizer(nil, strings.Repeat("x", agent.MaxSecretBytes+1))
	assert.Error(t, err)
}

// TestStreamMatchesString splits every fixture at every size and at random, and checks the stream emits exactly what
// the whole string gives, never a part of a secret before it is redacted, and never a split UTF-8 character.
func TestStreamMatchesString(t *testing.T) {
	s := newSanitizer(t)
	var all strings.Builder
	for _, f := range agenttest.SecretFixtures {
		all.WriteString("héllo ✦ " + f.Text + " 日本語 ")
	}
	text := all.String()
	want := s.String(text)
	split := func(sizes func() int) {
		st := s.Stream()
		var got []byte
		for rest := []byte(text); len(rest) > 0; {
			n := min(sizes(), len(rest))
			out := st.Write(rest[:n])
			rest = rest[n:]
			assert.True(t, utf8.Valid(out), "a chunk splits a character")
			agenttest.AssertNoSecrets(t, string(out))
			got = append(got, out...)
		}
		got = append(got, st.Flush()...)
		assert.Equal(t, want, string(got))
	}
	for size := 1; size <= 70; size++ {
		split(func() int { return size })
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		split(func() int { return 1 + r.IntN(300) })
	}
}

func TestStreamHoldsBackAPartialSecret(t *testing.T) {
	s := newSanitizer(t)
	secret := agenttest.SecretFixtures[0].Secret
	st := s.Stream()
	out := st.Write([]byte("key " + secret[:20]))
	assert.NotContains(t, string(out), secret[:10])
	out = append(out, st.Write([]byte(secret[20:]+" done"))...)
	out = append(out, st.Flush()...)
	assert.Equal(t, "key [REDACTED:anthropic_key] done", string(out))

	st = s.Stream()
	assert.Equal(t, "cancelled [REDACTED:secret]", string(st.Write([]byte("cancelled "+agenttest.RegisteredSecret)))+string(st.Flush()), "the tail is scanned on cancel too")
}

func TestLimits(t *testing.T) {
	out, omitted := agent.LimitOutput("abc\x00def", 100)
	assert.Equal(t, "[anorak: omitted 7 bytes of binary output]", out)
	assert.Equal(t, 7, omitted)
	out, _ = agent.LimitOutput(string([]byte{0xff, 'a'}), 100)
	assert.Contains(t, out, "binary output", "invalid UTF-8 is binary")

	out, omitted = agent.LimitOutput("ab✦cd", 3) // ✦ is 3 bytes, so the cut moves back to keep it whole
	assert.Equal(t, "ab[anorak: omitted 5 bytes]", out)
	assert.Equal(t, 5, omitted)

	assert.NoError(t, agent.CheckUserText(strings.Repeat("a", agent.MaxFieldBytes)))
	assert.ErrorIs(t, agent.CheckUserText(strings.Repeat("a", agent.MaxFieldBytes+1)), agent.ErrTooLarge)

	var b agent.TurnBudget
	assert.Equal(t, agent.MaxTurnBytes-10, b.Take("a", agent.MaxTurnBytes-10))
	assert.Equal(t, 10, b.Take("b", 100), "only what is left of the turn")
	assert.Equal(t, 10, b.Take("b", 100), "a retried event gets the same answer")
	assert.Equal(t, 0, b.Take("c", 1))
}

func TestSanitizeData(t *testing.T) {
	s := newSanitizer(t)
	key := agenttest.SecretFixtures[0].Secret
	revision := "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b"
	data := json.Value(`{"revision_id":"` + revision + `","call_id":"` + key + `","tool":"Bash","input":{"command":"echo ` + key + `","args":["` + key + `"]},"number":3}`)
	out, n, err := s.SanitizeData(data, true)
	require.NoError(t, err)
	assert.Positive(t, n)
	var got struct {
		RevisionID string `json:"revision_id"`
		CallID     string `json:"call_id"`
		Input      struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"input"`
		Number int `json:"number"`
	}
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, revision, got.RevisionID, "structural fields are left alone")
	assert.Equal(t, "[REDACTED:anthropic_key]", got.CallID, "free-form names are redacted like content")
	assert.Equal(t, "echo [REDACTED:anthropic_key]", got.Input.Command)
	assert.Equal(t, []string{"[REDACTED:anthropic_key]"}, got.Input.Args)
	assert.Equal(t, 3, got.Number)

	big := json.Value(`{"output":"` + strings.Repeat("a", agent.MaxFieldBytes+10) + `"}`)
	out, _, err = s.SanitizeData(big, true)
	require.NoError(t, err)
	assert.Contains(t, string(out), "[anorak: omitted 10 bytes]", "agent output is cut")
	_, _, err = s.SanitizeData(json.Value(`{"text":"`+strings.Repeat("a", agent.MaxFieldBytes+1)+`"}`), false)
	assert.ErrorIs(t, err, agent.ErrTooLarge, "a user's text is refused, never cut")

	fields := make([]string, 0, 20)
	for range 20 {
		fields = append(fields, `"`+strings.Repeat("a", agent.MaxFieldBytes)+`"`)
	}
	out, _, err = s.SanitizeData(json.Value(`{"input":[`+strings.Join(fields, ",")+`]}`), true)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(out), agent.MaxEventBytes, "an event over its limit keeps only markers")

	out, _, err = s.SanitizeData(json.Value(`{"call_id":"c2","parent":"`+key+`","input":[`+strings.Join(fields, ",")+`],"sub_agent":{"name":"Reader","type":"Explore","model":"haiku","background":true}}`), true)
	require.NoError(t, err)
	var call agent.ToolCall
	require.NoError(t, json.Unmarshal(out, &call), "a sub-agent call over its limit keeps its shape")
	assert.Equal(t, "c2", call.CallID)
	assert.Equal(t, "[REDACTED:anthropic_key]", call.Parent, "kept names are still redacted, as call_id is")
	assert.True(t, agent.IsOmitted(call.SubAgent.Name))
	assert.Equal(t, agent.SubAgentCall{Name: call.SubAgent.Name, Type: "Explore", Model: "haiku", Background: true}, *call.SubAgent)
}

// TestOverlappingMatches checks that a rule match ending inside a registered secret, and a secret overlapping itself,
// leave nothing of the secret behind.
func TestOverlappingMatches(t *testing.T) {
	secret := strings.Repeat("Q", 10) + ".tail-of-the-secret"
	s, err := agent.NewSanitizer(agent.BuiltinRules, secret)
	require.NoError(t, err)
	text := "key sk-" + "proj-" + strings.Repeat("Q", 30) + ".tail-of-the-secret end" // the openai rule stops at the dot
	out := s.String(text)
	assert.Equal(t, "key [REDACTED:openai_key] end", out)
	assert.NotContains(t, out, "tail")

	s, err = agent.NewSanitizer(nil, "abab")
	require.NoError(t, err)
	assert.Equal(t, "x [REDACTED:secret] y", s.String("x ababab y"))
}

// TestReviewFindings pins the cases found in review.
func TestReviewFindings(t *testing.T) {
	t.Run("surrogate range width", func(t *testing.T) {
		rule, err := agent.CompileRule("r", `[A-\x{DFFF}]{100}`)
		require.NoError(t, err)
		s, err := agent.NewSanitizer([]agent.Rule{rule})
		require.NoError(t, err)
		st := s.Stream()
		text := strings.Repeat("A", 100)
		out := string(st.Write([]byte(text[:60]))) + string(st.Write([]byte(text[60:]))) + string(st.Flush())
		assert.Equal(t, "[REDACTED:r]", out)
	})

	t.Run("zero-width alternatives and assertions", func(t *testing.T) {
		for _, pattern := range []string{`\b|secret`, `(?:x?)`, `^|tok`, `\bsecret`, `a|\Bsecret`, `secret$`} {
			_, err := agent.CompileRule("r", pattern)
			assert.Error(t, err, pattern)
		}
	})

	t.Run("equal matches keep one name however the text is chunked", func(t *testing.T) {
		first, err := agent.CompileRule("first", `a`)
		require.NoError(t, err)
		second, err := agent.CompileRule("second", `a`)
		require.NoError(t, err)
		s, err := agent.NewSanitizer([]agent.Rule{first, second})
		require.NoError(t, err)
		text := strings.Repeat("a ", 9)
		want := strings.Repeat("[REDACTED:first] ", 9)
		assert.Equal(t, want, s.String(text))
		st := s.Stream()
		var got []byte
		for i := range len(text) {
			got = append(got, st.Write([]byte{text[i]})...)
		}
		assert.Equal(t, want, string(append(got, st.Flush()...)))
	})

	t.Run("nothing to redact still keeps characters whole", func(t *testing.T) {
		s, err := agent.NewSanitizer(nil)
		require.NoError(t, err)
		st := s.Stream()
		var got []byte
		for _, b := range []byte("é✦ok") {
			out := st.Write([]byte{b})
			assert.True(t, utf8.Valid(out))
			got = append(got, out...)
		}
		assert.Equal(t, "é✦ok", string(append(got, st.Flush()...)))
	})

	t.Run("dense matches stay fast", func(t *testing.T) {
		rule, err := agent.CompileRule("r", `a{1000}`)
		require.NoError(t, err)
		s, err := agent.NewSanitizer([]agent.Rule{rule}, "aa")
		require.NoError(t, err)
		started := time.Now()
		out := s.String(strings.Repeat("a", 64*1024))
		assert.Equal(t, "[REDACTED:r]", out)
		assert.Less(t, time.Since(started), 5*time.Second)
	})

	t.Run("an overlapping chain streams without holding everything", func(t *testing.T) {
		s, err := agent.NewSanitizer(nil, "aa")
		require.NoError(t, err)
		st := s.Stream()
		started := time.Now()
		emitted := 0
		chunk := []byte(strings.Repeat("a", 256))
		for range 512 {
			emitted += len(st.Write(chunk))
		}
		assert.Equal(t, len("[REDACTED:secret]"), emitted, "the marker goes out once the chain starts, and the run stays covered")
		assert.Empty(t, st.Flush())
		assert.Less(t, time.Since(started), 5*time.Second)
	})

	t.Run("one secret inside another", func(t *testing.T) {
		s, err := agent.NewSanitizer(nil, "prefix-secret", "prefix-secret-VERY-SENSITIVE-SUFFIX")
		require.NoError(t, err)
		assert.Equal(t, "x [REDACTED:secret] y", s.String("x prefix-secret-VERY-SENSITIVE-SUFFIX y"))
	})

	t.Run("rules with capture groups", func(t *testing.T) {
		rules := []agent.Rule{}
		for name, pattern := range map[string]string{"a": `x(foo)`, "b": `bar`, "c": `baz`} {
			rule, err := agent.CompileRule(name, pattern)
			require.NoError(t, err)
			rules = append(rules, rule)
		}
		s, err := agent.NewSanitizer(rules)
		require.NoError(t, err)
		assert.Equal(t, "[REDACTED:b] [REDACTED:c] [REDACTED:a]", s.String("bar baz xfoo"))
	})

	t.Run("unterminated private key ends on a character boundary", func(t *testing.T) {
		s := newSanitizer(t)
		header := "-----BEGIN " + "PRIVATE KEY-----"
		text := header + strings.Repeat("A", agent.MaxPatternBytes-1-len(header)) + "✦ after"
		want := s.String(text)
		assert.True(t, utf8.ValidString(want))
		assert.Equal(t, "[REDACTED:private_key] after", want)
		st := s.Stream()
		var got []byte
		for i := 0; i < len(text); i += 97 {
			got = append(got, st.Write([]byte(text[i:min(i+97, len(text))]))...)
		}
		assert.Equal(t, want, string(append(got, st.Flush()...)))
	})

	t.Run("structural names inside content are content", func(t *testing.T) {
		s := newSanitizer(t)
		token := agenttest.SecretFixtures[2].Secret
		out, n, err := s.SanitizeData(json.Value(`{"input":{"status":"`+token+`","call_id":"`+token+`","`+token+`":1}}`), true)
		require.NoError(t, err)
		agenttest.AssertNoSecrets(t, string(out))
		assert.Positive(t, n)
	})

	t.Run("numbers keep their exact value", func(t *testing.T) {
		out, _, err := newSanitizer(t).SanitizeData(json.Value(`{"input":{"amount":9007199254740993,"ratio":1.10}}`), true)
		require.NoError(t, err)
		assert.JSONEq(t, `{"input":{"amount":9007199254740993,"ratio":1.10}}`, string(out))
		assert.Contains(t, string(out), "9007199254740993")
	})

	t.Run("an event over its limit fits after omission", func(t *testing.T) {
		zeros := strings.TrimSuffix(strings.Repeat("0,", 530001), ",")
		out, _, err := newSanitizer(t).SanitizeData(json.Value(`{"request_id":"0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b","output":[`+zeros+`]}`), true)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(out), agent.MaxEventBytes)
		assert.Contains(t, string(out), `"request_id":"0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b"`, "structural fields stay")
	})

	t.Run("a cut keeps a marker whole", func(t *testing.T) {
		s := newSanitizer(t)
		out, _, err := s.SanitizeData(json.Value(`{"output":"`+strings.Repeat("a", agent.MaxFieldBytes-5)+agenttest.RegisteredSecret+`"}`), true)
		require.NoError(t, err)
		assert.NotContains(t, string(out), "[REDA[")
		assert.Contains(t, string(out), "[anorak: omitted")
	})
}

func TestCanonicalJSON(t *testing.T) {
	a, err := agent.CanonicalJSON(json.Value(`{"b": 1.10, "a": {"y": [1, 2], "x": "s"}}`))
	require.NoError(t, err)
	b, err := agent.CanonicalJSON(json.Value(`{"a":{"x":"s","y":[1,2]},"b":1.10}`))
	require.NoError(t, err)
	assert.Equal(t, string(a), string(b))
	assert.Contains(t, string(a), "1.10", "numbers stay exact")
}

func TestContentHelpers(t *testing.T) {
	data := json.Value(`{"call_id":"c1","input":{"command":"echo hi","n":3}}`)
	s := newSanitizer(t)
	_, n, err := s.SanitizeData(data, true)
	require.NoError(t, err)
	assert.Equal(t, n, agent.ContentBytes(data), "the journal rebuilds the same count")
	assert.JSONEq(t, `{"call_id":"c1","input":{"command":"[anorak: omitted 7 bytes]","n":3}}`, string(agent.OmitContent(data)), "a call keeps its ID, which pairs it with its result")
	call := json.Value(`{"call_id":"c2","parent":"c1","title":"Agent","input":{"prompt":"look","type":"x"},"sub_agent":{"name":"Reader","type":"Explore","model":"haiku","effort":"low","background":true}}`)
	assert.JSONEq(t, `{"call_id":"c2","parent":"c1","title":"[anorak: omitted 5 bytes]","input":{"prompt":"[anorak: omitted 4 bytes]","type":"[anorak: omitted 1 bytes]"},"sub_agent":{"name":"[anorak: omitted 6 bytes]","type":"Explore","model":"haiku","effort":"low","background":true}}`,
		string(agent.OmitContent(call)), "a sub-agent keeps what places it, and loses its name and prompt")

	b := agent.NewTurnBudget(agent.MaxTurnBytes - 5)
	assert.Equal(t, 5, b.Take("a", 10))
}
