package integration

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Credential is what a person grants Workbench at a source: a GitLab token,
// a Jira Cloud account email and API token, or a Jira Data Center personal
// access token (Username empty).
type Credential struct {
	Username string `json:"username,omitempty"`
	Token    string `json:"token"`
}

// Hint names a credential without revealing it: the account and the
// token's last four characters (none for a short token).
func (c Credential) Hint() string {
	tail := "…"
	if r := []rune(c.Token); len(r) >= 12 {
		tail = "…" + string(r[len(r)-4:])
	}
	if c.Username != "" {
		return c.Username + ", token " + tail
	}
	return "token " + tail
}

// sealVersion prefixes every ciphertext, so the format can change later.
const sealVersion = 1

// Sealer encrypts credentials with AES-256-GCM. The integration's ID is the
// associated data, so a ciphertext cannot be moved to another row.
type Sealer struct{ aead cipher.AEAD }

// NewSealer takes a 32-byte key.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("the credential key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// LoadSealer reads the key file: 32 raw bytes, or 32 bytes written as hex
// or base64 (with or without a trailing newline).
func LoadSealer(path string) (*Sealer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := ParseKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return NewSealer(key)
}

// ParseKey reads a 32-byte key written raw, as hex or as base64.
func ParseKey(b []byte) ([]byte, error) {
	if len(b) == 32 {
		return b, nil
	}
	s := strings.TrimSpace(string(b))
	if k, err := hex.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if k, err := enc.DecodeString(s); err == nil && len(k) == 32 {
			return k, nil
		}
	}
	if len(s) == 32 {
		return []byte(s), nil // 32 printable bytes and a newline
	}
	return nil, errors.New("the key must be 32 bytes, raw or written as hex or base64")
}

// Seal encrypts plaintext for the integration id.
func (s *Sealer) Seal(id string, plaintext []byte) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte{sealVersion}, nonce...)
	return s.aead.Seal(out, nonce, plaintext, []byte(id)), nil
}

// Open decrypts what Seal made for the same id.
func (s *Sealer) Open(id string, sealed []byte) ([]byte, error) {
	n := s.aead.NonceSize()
	if len(sealed) < 1+n+s.aead.Overhead() || sealed[0] != sealVersion {
		return nil, errors.New("the stored credential is not readable")
	}
	pt, err := s.aead.Open(nil, sealed[1:1+n], sealed[1+n:], []byte(id))
	if err != nil {
		return nil, errors.New("the stored credential cannot be decrypted (was the credential key replaced?)")
	}
	return pt, nil
}

// SealCredential encrypts a credential for the integration id.
func (s *Sealer) SealCredential(id string, c Credential) ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return s.Seal(id, b)
}

// OpenCredential decrypts a credential sealed for the integration id.
func (s *Sealer) OpenCredential(id string, sealed []byte) (Credential, error) {
	var c Credential
	b, err := s.Open(id, sealed)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}
