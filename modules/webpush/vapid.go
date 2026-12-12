// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	vapidLifetime = 12 * time.Hour
	vapidRenew    = time.Hour // a cached token with less left than this is made again
)

// VAPID signs the requests to push services with the instance's key, so they know the sender (RFC 8292).
type VAPID struct {
	key       *ecdsa.PrivateKey
	publicKey string // base64url of the uncompressed point, the applicationServerKey browsers subscribe with
	subject   string

	mu     sync.Mutex
	tokens map[string]vapidToken // by audience
	now    func() time.Time
}

type vapidToken struct {
	jwt     string
	expires time.Time
}

// GenerateVAPIDKey makes a new P-256 key, encoded as base64 PKCS #8 for NewVAPID.
func GenerateVAPIDKey() (string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

// NewVAPID reads a key GenerateVAPIDKey made; subject is the contact push services may use, an https URL or mailto.
func NewVAPID(encodedKey, subject string) (*VAPID, error) {
	der, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("VAPID key is not a P-256 key")
	}
	pub, err := key.PublicKey.ECDH()
	if err != nil {
		return nil, err
	}
	return &VAPID{
		key:       key,
		publicKey: base64.RawURLEncoding.EncodeToString(pub.Bytes()),
		subject:   subject,
		tokens:    map[string]vapidToken{},
		now:       time.Now,
	}, nil
}

// PublicKey is the applicationServerKey a browser subscribes with.
func (v *VAPID) PublicKey() string { return v.publicKey }

// Authorization is the header value for a request to endpoint, signed for the endpoint's origin.
func (v *VAPID) Authorization(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	aud := u.Scheme + "://" + u.Host
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if t, ok := v.tokens[aud]; ok && t.expires.Sub(now) > vapidRenew {
		return "vapid t=" + t.jwt + ", k=" + v.publicKey, nil
	}
	expires := now.Add(vapidLifetime)
	signed, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"aud": aud,
		"exp": expires.Unix(),
		"sub": v.subject,
	}).SignedString(v.key)
	if err != nil {
		return "", err
	}
	v.tokens[aud] = vapidToken{jwt: signed, expires: expires}
	return "vapid t=" + signed + ", k=" + v.publicKey, nil
}
