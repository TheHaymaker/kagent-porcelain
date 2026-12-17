package ingest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Integrations (ADR 0017) each have their own webhook address,
// /hooks/ingest/<source>/<id>.<generation>, and their own secret, derived
// from one integration key so the database-less receivers can check a
// delivery for any integration without a lookup:
//
//	secret = hex(HMAC-SHA256(integration key, "<source>/<id>.<generation>"))
//
// Rotating an integration bumps its generation, which changes both.

// MinIntegrationKey is the shortest integration key accepted, in bytes.
const MinIntegrationKey = 32

// HookKey is the address segment of an integration's webhook.
func HookKey(id string, generation int) string { return id + "." + strconv.Itoa(generation) }

// ParseHookKey splits a webhook address segment into the integration's ID
// and generation.
func ParseHookKey(key string) (id string, generation int, ok bool) {
	i := strings.LastIndexByte(key, '.')
	if i <= 0 || i == len(key)-1 || len(key) > 128 {
		return "", 0, false
	}
	id = key[:i]
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return "", 0, false
		}
	}
	gen, err := strconv.Atoi(key[i+1:])
	if err != nil || gen < 1 || strconv.Itoa(gen) != key[i+1:] {
		return "", 0, false
	}
	return id, gen, true
}

// HookSecret is the secret an integration's source authenticates with.
func HookSecret(integrationKey []byte, source, hookKey string) string {
	m := hmac.New(sha256.New, integrationKey)
	m.Write([]byte(source + "/" + hookKey))
	return hex.EncodeToString(m.Sum(nil))
}

// HookPath is an integration's webhook path on the receivers.
func HookPath(source, hookKey string) string { return "/hooks/ingest/" + source + "/" + hookKey }

// HookSources are the sources an integration's webhook can be for.
var HookSources = []string{SourceGitLab, SourceJira, SourceCloudMonitoring, SourceGrafana}

// LoadIntegrationKey reads the integration key file the server and the
// receivers share. Surrounding white space is not part of the key.
func LoadIntegrationKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = []byte(strings.TrimSpace(string(b)))
	if len(b) < MinIntegrationKey {
		return nil, fmt.Errorf("%s: the integration key must be at least %d bytes", path, MinIntegrationKey)
	}
	return b, nil
}
