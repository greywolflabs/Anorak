// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package secretscan is publishing's public check (issue 1598, rule 9): it
// looks through what a push sends for common kinds of keys and tokens and for passwords written into files. It catches
// common mistakes and can miss a secret: one in a format no rule knows, split or encoded, in a binary or oversized
// file, a short or plain-word password, or one made in a merge commit's own conflict resolution.
package secretscan

import (
	"path"
	"regexp"
	"strings"

	"gitea.dev/modules/util"
)

// rule is one kind of secret: a fixed piece that must be on the line before the pattern is tried, and the pattern.
type rule struct {
	id, name string
	hints    []string // any of them on the line, case as written; in lower case for a pattern that ignores case
	re       *regexp.Regexp
}

var rules = []rule{
	{"private-key", "a private key", []string{"PRIVATE KEY"}, regexp.MustCompile(`-----BEGIN (?:RSA |DSA |EC |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY(?: BLOCK)?-----`)},
	{"aws-access-key", "an AWS access key", []string{"AKIA", "ASIA"}, regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"aws-secret-key", "an AWS secret key", []string{"secret"}, regexp.MustCompile(`(?i)aws_?secret_?access_?key["']?\s*(?::=|=>|=|:)\s*["']?[A-Za-z0-9/+]{40}(?:[^A-Za-z0-9/+]|$)`)},
	{"github-token", "a GitHub token", []string{"gh", "github_pat_"}, regexp.MustCompile(`\b(?:(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{82})\b`)},
	{"gitlab-token", "a GitLab token", []string{"glpat-"}, regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)},
	{"slack-token", "a Slack token", []string{"xox"}, regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
	{"slack-webhook", "a Slack webhook", []string{"hooks.slack.com"}, regexp.MustCompile(`https://hooks\.slack\.com/services/T[A-Z0-9]+/B[A-Z0-9]+/[A-Za-z0-9]{24}`)},
	{"stripe-key", "a Stripe key", []string{"_live_"}, regexp.MustCompile(`\b(?:sk|rk)_live_[A-Za-z0-9]{24,}`)},
	{"google-api-key", "a Google API key", []string{"AIza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"google-oauth-secret", "a Google OAuth client secret", []string{"GOCSPX-"}, regexp.MustCompile(`\bGOCSPX-[A-Za-z0-9_-]{28}`)},
	{"openai-key", "an OpenAI key", []string{"sk-"}, regexp.MustCompile(`\bsk-(?:[A-Za-z0-9_-]{20,}T3BlbkFJ[A-Za-z0-9_-]{20,}|proj-[A-Za-z0-9_-]{48,})`)},
	{"anthropic-key", "an Anthropic key", []string{"sk-ant-"}, regexp.MustCompile(`\bsk-ant-(?:api|admin)[0-9]{2}-[A-Za-z0-9_-]{80,}`)},
	{"npm-token", "an npm token", []string{"npm_"}, regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`)},
	{"pypi-token", "a PyPI token", []string{"pypi-"}, regexp.MustCompile(`\bpypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{50,}`)},
	{"huggingface-token", "a Hugging Face token", []string{"hf_"}, regexp.MustCompile(`\bhf_[A-Za-z0-9]{34,}\b`)},
	{"digitalocean-token", "a DigitalOcean token", []string{"_v1_"}, regexp.MustCompile(`\bdo[por]_v1_[a-f0-9]{64}\b`)},
	{"shopify-token", "a Shopify token", []string{"shp"}, regexp.MustCompile(`\bshp(?:at|ca|pa|ss)_[a-fA-F0-9]{32}\b`)},
	{"sendgrid-key", "a SendGrid key", []string{"SG."}, regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}\b`)},
	{"twilio-key", "a Twilio key", []string{"SK"}, regexp.MustCompile(`\bSK[0-9a-f]{32}\b`)},
	{"azure-storage-key", "an Azure storage key", []string{"AccountKey="}, regexp.MustCompile(`AccountKey=[A-Za-z0-9+/]{86}==`)},
	{"discord-webhook", "a Discord webhook", []string{"/api/webhooks/"}, regexp.MustCompile(`https://(?:ptb\.|canary\.)?discord(?:app)?\.com/api/webhooks/[0-9]+/[A-Za-z0-9_-]{60,}`)},
}

// RulePassword is the rule for a password, secret or API key written into a file as a plain value.
const RulePassword = "password-in-file"

// RuleName is a rule's name in plain words, for the card.
func RuleName(id string) string {
	if id == RulePassword {
		return "a password written into a file"
	}
	for _, r := range rules {
		if r.id == id {
			return r.name
		}
	}
	return id
}

// passwordRe is a name ending in a password-like word, set to a value: quoted, or bare up to a space or separator.
var passwordRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])[A-Za-z0-9_.-]*?(?:password|passwd|pwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret)["']?\s*(?::=|=>|=|:)\s*(?:"([^"]*)"|'([^']*)'|([^\s"'` + "`" + `,;]+))`)

var (
	placeholderWords = []string{"changeme", "change_me", "change-me", "example", "placeholder", "dummy", "redacted", "your_", "your-", "xxx", "***", "<", ">", "${", "{{", "%(", "process.env", "os.environ", "getenv", "env("}
	codeRefRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`) // config.db.password, a code reference
)

// testPath reports whether a file is a test or fixture, where written passwords are usually fake.
func testPath(p string) bool {
	base := path.Base(p)
	for _, suffix := range []string{"_test.go", ".test.ts", ".test.js", ".spec.ts", ".spec.js", "_test.py", "_spec.rb"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	for _, dir := range []string{"testdata/", "fixtures/", "__tests__/", "test/fixtures/"} {
		if strings.HasPrefix(p, dir) || strings.Contains(p, "/"+dir) {
			return true
		}
	}
	return strings.HasPrefix(base, "test_")
}

// plainPassword reports whether v looks like a real written password rather than a placeholder or a reference.
func plainPassword(v string, quoted bool) bool {
	if len(v) < 8 || strings.ContainsAny(v, " \t(") || strings.HasPrefix(v, "$") || strings.HasPrefix(v, "%") {
		return false
	}
	lower := strings.ToLower(v)
	for _, w := range placeholderWords {
		if strings.Contains(lower, w) {
			return false
		}
	}
	switch lower {
	case "password", "passwords", "secret", "secrets", "none", "null", "true", "false", "required", "optional":
		return false
	}
	if strings.Count(v, v[:1]) == len(v) || !quoted && codeRefRe.MatchString(v) {
		return false
	}
	var lowerC, upperC, digit, other bool
	for _, c := range v {
		switch {
		case c >= 'a' && c <= 'z':
			lowerC = true
		case c >= 'A' && c <= 'Z':
			upperC = true
		case c >= '0' && c <= '9':
			digit = true
		default:
			other = true
		}
	}
	kinds := 0
	for _, b := range []bool{lowerC, upperC, digit, other} {
		if b {
			kinds++
		}
	}
	return kinds >= 3
}

// matchLine is the rules a line of a file (or of a commit message, path empty) matches.
func matchLine(p, line string, passwords bool) []string {
	var found []string
	lower := strings.ToLower(line)
	for _, r := range rules {
		hinted := false
		for _, h := range r.hints {
			if strings.Contains(util.Iif(strings.HasPrefix(r.re.String(), "(?i)"), lower, line), h) {
				hinted = true
				break
			}
		}
		if hinted && r.re.MatchString(line) {
			found = append(found, r.id)
		}
	}
	if passwords && !testPath(p) {
		for _, m := range passwordRe.FindAllStringSubmatch(line, -1) {
			v, quoted := m[3], false
			if m[1] != "" || m[2] != "" {
				v, quoted = m[1]+m[2], true
			}
			if plainPassword(v, quoted) {
				found = append(found, RulePassword)
				break
			}
		}
	}
	return found
}
