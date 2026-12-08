// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package agenttest has fake secrets for tests of every place agent content goes: git, the database, logs and live
// updates. Each sink's test runs the fixtures through it and asserts with AssertNoSecrets.
package agenttest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// RegisteredSecret is the exact secret tests register with the sanitizer, standing in for a task's push token.
var RegisteredSecret = "anorak-push-" + strings.Repeat("7d1f", 8)

// SecretFixture is a fake credential and a text that carries it. The values are built at run time, so the source
// holds no string that looks like a real credential.
type SecretFixture struct {
	Name   string // the rule that must redact it
	Secret string
	Text   string
}

func fixture(name, secret, before, after string) SecretFixture {
	return SecretFixture{Name: name, Secret: secret, Text: before + secret + after}
}

var SecretFixtures = []SecretFixture{
	fixture("anthropic_key", "sk-"+"ant-api03-"+strings.Repeat("Ab3_", 12), "export ANTHROPIC_API_KEY=", "\n"),
	fixture("openai_key", "sk-"+"proj-"+strings.Repeat("Zx9", 12), `{"key": "`, `"}`),
	fixture("github_token", "gh"+"p_"+strings.Repeat("a1B2", 9), "git clone https://x:", "@github.com/o/r"),
	fixture("aws_access_key", "AK"+"IA"+"IOSFODNN7EXAMPLE", "aws_access_key_id = ", ""),
	fixture("private_key", "-----BEGIN "+"RSA PRIVATE KEY-----\n"+strings.Repeat("MIIEowIBAAKCAQEA7x\n", 20)+"-----END "+"RSA PRIVATE KEY-----", "cat id_rsa\n", "\n"),
	fixture("jwt", "ey"+"JhbGciOiJIUzI1NiJ9."+"ey"+"JzdWIiOiIxMjM0NTY3ODkwIn0."+"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV", "Authorization: Bearer ", ""),
	fixture("slack_token", "xo"+"xb-"+"1234567890-"+strings.Repeat("Qw8", 8), "SLACK=", " "),
	fixture("anorak_push_token", "anorak-"+"push-"+strings.Repeat("0a1b2c3d", 9), "git push https://agent:", "@anorak.example/o/r"),
	fixture("anorak_push_token", "anorak-"+"push-"+strings.Repeat("0A1B2C3D", 9), "token=", " (uppercased)"),
	fixture("anorak_read_token", "anorak-"+"read-"+strings.Repeat("0a1b2c3d", 9), "git clone https://agent:", "@anorak.example/o/lib"),
	fixture("anorak_terminal_token", "anorak-"+"term-"+strings.Repeat("0a1b2c3d", 15), "git clone https://user2:", "@anorak.example/o/r"),
	fixture("secret", RegisteredSecret, "remote: token ", " accepted"),
}

// AssertNoSecrets fails when out holds any fixture secret, or 16 bytes in a row of one.
func AssertNoSecrets(t testing.TB, out string) {
	t.Helper()
	for _, f := range SecretFixtures {
		for i := 0; i+16 <= len(f.Secret); i++ {
			if !assert.NotContains(t, out, f.Secret[i:i+16], "a part of the %s fixture leaked", f.Name) {
				break
			}
		}
	}
}
