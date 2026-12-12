// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package webpush encrypts and signs Web Push messages: RFC 8291 message encryption, RFC 8188 aes128gcm content
// coding and RFC 8292 VAPID.
package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"gitea.dev/modules/setting"
)

const (
	recordSize    = 4096
	authLen       = 16
	saltLen       = 16
	publicKeyLen  = 65 // uncompressed P-256 point
	headerLen     = saltLen + 4 + 1 + publicKeyLen
	maxEndpoint   = 2048
	MaxPlaintext  = 3 * 1024 // well under one 4096-byte record, and what every push service accepts
	lastRecordPad = 0x02
)

var ErrInvalidSubscription = errors.New("invalid push subscription")

// Subscription is what a browser's PushManager.subscribe gives: where to send, and the keys to encrypt for.
type Subscription struct {
	Endpoint string
	P256dh   []byte // the browser's public key, an uncompressed P-256 point
	Auth     []byte // its 16-byte authentication secret
}

// decodeKey reads base64url with or without padding, as browsers and libraries differ.
func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// ParseSubscription checks a subscription a browser sent: an https endpoint on the default port with no userinfo
// or fragment, a public key on the curve and a 16-byte secret.
func ParseSubscription(endpoint, p256dh, auth string) (*Subscription, error) {
	if len(endpoint) > maxEndpoint {
		return nil, fmt.Errorf("%w: endpoint too long", ErrInvalidSubscription)
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		u.Port() != "" && u.Port() != "443" && !setting.IsInTesting { // tests' push services listen on a random port
		return nil, fmt.Errorf("%w: endpoint must be an https URL on port 443", ErrInvalidSubscription)
	}
	key, err := decodeKey(p256dh)
	if err != nil || len(key) != publicKeyLen {
		return nil, fmt.Errorf("%w: p256dh", ErrInvalidSubscription)
	}
	if _, err := ecdh.P256().NewPublicKey(key); err != nil {
		return nil, fmt.Errorf("%w: p256dh is not on the curve", ErrInvalidSubscription)
	}
	secret, err := decodeKey(auth)
	if err != nil || len(secret) != authLen {
		return nil, fmt.Errorf("%w: auth", ErrInvalidSubscription)
	}
	return &Subscription{Endpoint: endpoint, P256dh: key, Auth: secret}, nil
}

// Encrypt encrypts plaintext for the subscription as one aes128gcm record, with a fresh key and salt.
func Encrypt(sub *Subscription, plaintext []byte) ([]byte, error) {
	senderKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(sub, plaintext, senderKey, salt)
}

func encrypt(sub *Subscription, plaintext []byte, senderKey *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, fmt.Errorf("push payload of %d bytes is over %d", len(plaintext), MaxPlaintext)
	}
	uaPublic, err := ecdh.P256().NewPublicKey(sub.P256dh)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSubscription, err)
	}
	shared, err := senderKey.ECDH(uaPublic)
	if err != nil {
		return nil, err
	}
	asPublic := senderKey.PublicKey().Bytes()
	keyInfo := append(append([]byte("WebPush: info\x00"), sub.P256dh...), asPublic...)
	ikm, err := hkdf.Key(sha256.New, shared, sub.Auth, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := make([]byte, headerLen, headerLen+len(plaintext)+1+gcm.Overhead())
	copy(out, salt)
	binary.BigEndian.PutUint32(out[saltLen:], recordSize)
	out[saltLen+4] = publicKeyLen
	copy(out[saltLen+5:], asPublic)
	return gcm.Seal(out, nonce, append(append([]byte{}, plaintext...), lastRecordPad), nil), nil
}
