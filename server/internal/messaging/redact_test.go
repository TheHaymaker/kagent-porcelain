package messaging

import (
	"strings"
	"testing"
)

func TestRedactTokenShapes(t *testing.T) {
	for _, c := range []struct {
		name, in, kind, keep string
	}{
		{"aws access key", "key id AKIAIOSFODNN7EXAMPLE in env", "aws-access-key", "key id "},
		{"github classic", "token ghp_" + strings.Repeat("a", 36) + " leaked", "github-token", " leaked"},
		{"github fine-grained", "github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz", "github-token", ""},
		{"gitlab", "use glpat-abcdefghij1234567890 now", "gitlab-token", "use "},
		{"slack", "xoxb-123456789012-abcdefghijkl", "slack-token", ""},
		{"google api key", "AIza" + strings.Repeat("B", 35), "google-api-key", ""},
		{"google oauth", "ya29.a0AfH6SMBexampleexampleexample", "google-oauth-token", ""},
		{"anthropic", "sk-ant-api03-abcdefghijklmnopqrstuvwxyz", "anthropic-key", ""},
		{"openai", "OPENAI sk-proj-abcdefghijklmnopqrstuvwxyz012345", "openai-key", "OPENAI "},
		{"stripe", "sk_live_abcdefghijklmnop1234", "stripe-key", ""},
		{"jwt", "id_token=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.c2lnbmF0dXJlc2lnbmF0dXJl", "jwt", "id_token="},
		{"bearer", "Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123", "bearer-token", "Authorization: Bearer "},
		{"url credentials", "postgres://app:s3cretpass@db.internal:5432/app", "url-credentials", "postgres://app:"},
		{"password assignment", `DB_PASSWORD="hunter2hunter2"`, "secret", "DB_PASSWORD="},
		{"json secret", `{"client_secret": "abcd1234efgh5678"}`, "secret", `{"client_secret": "`},
		{"private key", "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----", "private-key", ""},
		{"azure storage", "DefaultEndpointsProtocol=https;AccountKey=" + strings.Repeat("Q", 86) + "==;", "azure-storage-key", "AccountKey="},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, n := Redact(c.in)
			if n == 0 || !strings.Contains(out, "[redacted "+c.kind+"]") {
				t.Fatalf("%q -> %q (%d)", c.in, out, n)
			}
			if !strings.Contains(out, c.keep) {
				t.Fatalf("redaction removed surrounding text: %q", out)
			}
		})
	}
}

func TestRedactLeavesOrdinaryText(t *testing.T) {
	for _, s := range []string{
		"The password: required field is missing.",
		"Deployed revision expense-tracker-00007 to https://preview.example.com/app",
		"Task-1234 finished; see the token budget page.",
		"Use the secret manager for this.",
		"",
	} {
		if out, n := Redact(s); n != 0 || out != s {
			t.Fatalf("%q changed to %q", s, out)
		}
	}
}

func TestRedactValueWalksSurfaces(t *testing.T) {
	v := map[string]any{"components": []any{map[string]any{"id": "t", "component": "Text", "text": "key AKIAIOSFODNN7EXAMPLE"}}}
	out, n := RedactValue(v)
	if n != 1 {
		t.Fatalf("count %d", n)
	}
	text := out.(map[string]any)["components"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(text, "AKIA") {
		t.Fatal(text)
	}
	if v["components"].([]any)[0].(map[string]any)["text"] != "key AKIAIOSFODNN7EXAMPLE" {
		t.Fatal("input was modified")
	}
}
