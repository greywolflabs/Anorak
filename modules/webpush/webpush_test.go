// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func b64(t *testing.T, s string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(s)
	require.NoError(t, err)
	return b
}

// RFC 8291 Appendix A.
const (
	rfcPlaintext = "When I grow up, I want to be a watermelon"
	rfcASPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcUAPrivate = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	rfcUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcSalt      = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcHeader    = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	rfcCipher    = "8pfeW0KbunFT06SuDKoJH9Ql87S1QUrdirN6GcG7sFz1y1sqLgVi1VhjVkHsUoEsbI_0LpXMuGvnzQ"
)

func TestEncryptRFC8291(t *testing.T) {
	sub, err := ParseSubscription("https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV", rfcUAPublic, rfcAuth)
	require.NoError(t, err)
	senderKey, err := ecdh.P256().NewPrivateKey(b64(t, rfcASPrivate))
	require.NoError(t, err)
	got, err := encrypt(sub, []byte(rfcPlaintext), senderKey, b64(t, rfcSalt))
	require.NoError(t, err)
	assert.Equal(t, append(b64(t, rfcHeader), b64(t, rfcCipher)...), got)
}

// decrypt is the browser's side, written from RFC 8291 and 8188 apart from encrypt.
func decrypt(t *testing.T, uaPrivate *ecdh.PrivateKey, auth, body []byte) []byte {
	require.Greater(t, len(body), headerLen)
	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	assert.EqualValues(t, 4096, rs)
	require.Equal(t, 65, idLen)
	asPublic, err := ecdh.P256().NewPublicKey(body[21 : 21+idLen])
	require.NoError(t, err)
	shared, err := uaPrivate.ECDH(asPublic)
	require.NoError(t, err)
	info := "WebPush: info\x00" + string(uaPrivate.PublicKey().Bytes()) + string(asPublic.Bytes())
	ikm, err := hkdf.Key(sha256.New, shared, auth, info, 32)
	require.NoError(t, err)
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	require.NoError(t, err)
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	require.NoError(t, err)
	block, err := aes.NewCipher(cek)
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	require.NoError(t, err)
	require.Equal(t, byte(0x02), plain[len(plain)-1])
	return plain[:len(plain)-1]
}

func TestEncryptRoundTrip(t *testing.T) {
	uaPrivate, err := ecdh.P256().NewPrivateKey(b64(t, rfcUAPrivate))
	require.NoError(t, err)
	sub, err := ParseSubscription("https://push.example.net/x", rfcUAPublic, rfcAuth+"==")
	require.NoError(t, err)
	msg := []byte(`{"title":"Needs you","body":"Fix the login · tj/webapp"}`)
	a, err := Encrypt(sub, msg)
	require.NoError(t, err)
	b, err := Encrypt(sub, msg)
	require.NoError(t, err)
	assert.NotEqual(t, a, b) // a fresh key and salt each time
	assert.Equal(t, msg, decrypt(t, uaPrivate, sub.Auth, a))

	_, err = Encrypt(sub, make([]byte, MaxPlaintext+1))
	assert.Error(t, err)
}

func TestParseSubscription(t *testing.T) {
	offCurve := base64.RawURLEncoding.EncodeToString(append([]byte{4}, make([]byte, 64)...))
	for name, c := range map[string][3]string{
		"http":      {"http://push.example.net/x", rfcUAPublic, rfcAuth},
		"port":      {"https://push.example.net:8443/x", rfcUAPublic, rfcAuth},
		"userinfo":  {"https://a:b@push.example.net/x", rfcUAPublic, rfcAuth},
		"fragment":  {"https://push.example.net/x#y", rfcUAPublic, rfcAuth},
		"long":      {"https://push.example.net/" + strings.Repeat("x", 2048), rfcUAPublic, rfcAuth},
		"short key": {"https://push.example.net/x", rfcAuth, rfcAuth},
		"off curve": {"https://push.example.net/x", offCurve, rfcAuth},
		"auth":      {"https://push.example.net/x", rfcUAPublic, rfcUAPublic},
		"not b64":   {"https://push.example.net/x", rfcUAPublic, "!!!!"},
	} {
		_, err := ParseSubscription(c[0], c[1], c[2])
		assert.ErrorIs(t, err, ErrInvalidSubscription, name)
	}
	_, err := ParseSubscription("https://push.example.net:443/x", rfcUAPublic, rfcAuth)
	assert.NoError(t, err)
}

func TestVAPID(t *testing.T) {
	encoded, err := GenerateVAPIDKey()
	require.NoError(t, err)
	v, err := NewVAPID(encoded, "https://anorak.example.com/")
	require.NoError(t, err)
	now := time.Unix(1_800_000_000, 0)
	v.now = func() time.Time { return now }

	header, err := v.Authorization("https://fcm.googleapis.com/fcm/send/abc")
	require.NoError(t, err)
	token, key, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	require.True(t, ok)
	assert.Equal(t, v.PublicKey(), key)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b64(t, key))
	require.NoError(t, err)
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return pub, nil },
		jwt.WithValidMethods([]string{"ES256"}), jwt.WithTimeFunc(func() time.Time { return now }))
	require.NoError(t, err)
	assert.Equal(t, "https://fcm.googleapis.com", claims["aud"])
	assert.Equal(t, "https://anorak.example.com/", claims["sub"])
	assert.EqualValues(t, now.Add(12*time.Hour).Unix(), claims["exp"])

	again, _ := v.Authorization("https://fcm.googleapis.com/other")
	assert.Equal(t, header, again) // cached per audience
	now = now.Add(11*time.Hour + time.Minute)
	renewed, _ := v.Authorization("https://fcm.googleapis.com/other")
	assert.NotEqual(t, header, renewed)
}
