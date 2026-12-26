package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Claims is the payload of both token types. Typ keeps them apart: a join
// token must never open the API, and an access token must never open a match.
type Claims struct {
	Typ   string `json:"typ"`
	Sub   string `json:"sub"`
	Name  string `json:"name,omitempty"`
	Match string `json:"mid,omitempty"`
	Seat  int    `json:"seat"`
	Exp   int64  `json:"exp"`
}

var (
	errBadToken = errors.New("invalid token")
	errExpired  = errors.New("expired token")
	b64         = base64.RawURLEncoding
)

// signToken returns base64url(payload) + "." + base64url(HMAC-SHA256).
// The game server verifies the same format in game/scripts/token.gd.
func signToken(key []byte, c Claims) string {
	raw, _ := json.Marshal(c)
	body := b64.EncodeToString(raw)
	return body + "." + b64.EncodeToString(mac(key, body))
}

func verifyToken(key []byte, token, typ string, now time.Time) (Claims, error) {
	var c Claims
	body, sig, ok := strings.Cut(token, ".")
	if !ok {
		return c, errBadToken
	}
	got, err := b64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac(key, body)) {
		return c, errBadToken
	}
	raw, err := b64.DecodeString(body)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Typ != typ || c.Sub == "" {
		return c, errBadToken
	}
	if now.Unix() >= c.Exp && !fault("expired_token") {
		return c, errExpired
	}
	return c, nil
}

func mac(key []byte, body string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(body))
	return h.Sum(nil)
}
