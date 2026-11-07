package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
)

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// s256 is the PKCE S256 transform of a verifier.
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// sealer encrypts and authenticates cookie values with AES-256-GCM, so the
// browser holds the session and the sign-in state and no server state is
// needed. The cookie name is authenticated too: a value can't be moved from
// one cookie to another.
type sealer struct {
	aead   cipher.AEAD
	tagKey []byte
}

func newSealer(key []byte) (*sealer, error) {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("encaminha cookie v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	tag := hmac.New(sha256.New, key)
	tag.Write([]byte("encaminha email tag v1"))
	return &sealer{aead: aead, tagKey: tag.Sum(nil)}, nil
}

var errBadSeal = errors.New("bad sealed value")

func (s *sealer) seal(name string, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := s.aead.Seal(nonce, nonce, plain, []byte(name))
	return base64.RawURLEncoding.EncodeToString(out), nil
}

func (s *sealer) open(name, value string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return errBadSeal
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], []byte(name))
	if err != nil {
		return errBadSeal
	}
	return json.Unmarshal(plain, v)
}

// emailTag binds the confirmation form to the e-mail shown on the page: if
// the account's e-mail changes before the form is sent, the tag doesn't
// match and the person sees the new e-mail first.
func (s *sealer) emailTag(accountID, email string) string {
	mac := hmac.New(sha256.New, s.tagKey)
	mac.Write([]byte(accountID + "\x00" + email))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
