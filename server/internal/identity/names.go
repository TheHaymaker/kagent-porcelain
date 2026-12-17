package identity

import (
	"encoding/base64"
	"net/url"
	"strings"
)

// RuntimeActorAuthority is the authority kagent gives the principal of an
// agent runtime: its ID is PrincipalID(RuntimeActorAuthority, "<namespace>/<actor>").
const RuntimeActorAuthority = "substrate-actor"

// SplitPrincipalID reads a kagent principal ID (base64url authority "."
// base64url subject) back into its parts. ok is false for IDs of any other
// shape, such as "bot:triager" or "workbench-system".
func SplitPrincipalID(id string) (authority, subject string, ok bool) {
	a, s, found := strings.Cut(id, ".")
	if !found || a == "" || s == "" {
		return "", "", false
	}
	ab, err := base64.RawURLEncoding.DecodeString(a)
	if err != nil {
		return "", "", false
	}
	sb, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", "", false
	}
	return string(ab), string(sb), true
}

// IsRuntimeActor reports whether id is an agent runtime's principal.
func IsRuntimeActor(id string) bool {
	a, _, ok := SplitPrincipalID(id)
	return ok && a == RuntimeActorAuthority
}

// AgentName is the short name of an agent reference: "workbench-builder"
// for "kagent/workbench-builder".
func AgentName(ref string) string {
	if i := strings.LastIndex(ref, "/"); i >= 0 && i < len(ref)-1 {
		return ref[i+1:]
	}
	return ref
}

// ReadableID is a short name for a principal ID that no person record
// names: Workbench itself, a bot, an agent, or someone Workbench has not
// seen sign in. It never returns the encoded ID.
func ReadableID(id string) string {
	switch {
	case id == "":
		return ""
	case id == SystemPrincipal, strings.HasPrefix(id, "system:"):
		return "Workbench"
	case strings.HasPrefix(id, "bot:"):
		return strings.TrimPrefix(id, "bot:") + " (bot)"
	case strings.HasPrefix(id, "agent:"):
		return AgentName(strings.TrimPrefix(id, "agent:"))
	}
	authority, subject, ok := SplitPrincipalID(id)
	if !ok {
		return id
	}
	if authority == RuntimeActorAuthority {
		return "An agent"
	}
	if strings.Contains(subject, "@") {
		return subject
	}
	host := authority
	if u, err := url.Parse(authority); err == nil && u.Host != "" {
		host = u.Host
	}
	return "Someone at " + host
}
