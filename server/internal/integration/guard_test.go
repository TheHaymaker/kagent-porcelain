package integration

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealer(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	s, err := NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := s.SealCredential("int_a", Credential{Username: "ops@example.com", Token: "secret-token-1234"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("secret-token")) {
		t.Fatal("ciphertext carries the token")
	}
	c, err := s.OpenCredential("int_a", ct)
	if err != nil || c.Username != "ops@example.com" || c.Token != "secret-token-1234" {
		t.Fatalf("%+v %v", c, err)
	}
	// Another row's ID as associated data, a changed byte or another key: refused.
	if _, err := s.OpenCredential("int_b", ct); err == nil {
		t.Fatal("a ciphertext moved to another row was opened")
	}
	bad := append([]byte{}, ct...)
	bad[len(bad)-1] ^= 1
	if _, err := s.Open("int_a", bad); err == nil {
		t.Fatal("a tampered ciphertext was opened")
	}
	other, _ := NewSealer(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open("int_a", ct); err == nil {
		t.Fatal("opened with another key")
	}
	if _, err := s.Open("int_a", []byte{1, 2}); err == nil {
		t.Fatal("short ciphertext")
	}
	again, _ := s.SealCredential("int_a", Credential{Token: "x"})
	again2, _ := s.SealCredential("int_a", Credential{Token: "x"})
	if bytes.Equal(again, again2) {
		t.Fatal("nonces must differ")
	}
	if _, err := NewSealer([]byte("short")); err == nil {
		t.Fatal("short key")
	}

	dir := t.TempDir()
	for name, body := range map[string][]byte{
		"raw": key, "hex": []byte(hex.EncodeToString(key) + "\n"), "b64": []byte(base64.StdEncoding.EncodeToString(key) + "\n"),
		"b64url": []byte(base64.RawURLEncoding.EncodeToString(key)),
	} {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, body, 0o600)
		ls, err := LoadSealer(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c, err := ls.OpenCredential("int_a", ct); err != nil || c.Token != "secret-token-1234" {
			t.Fatalf("%s: the key read differs: %v", name, err)
		}
	}
	p := filepath.Join(dir, "bad")
	_ = os.WriteFile(p, []byte("too short\n"), 0o600)
	if _, err := LoadSealer(p); err == nil {
		t.Fatal("bad key file accepted")
	}

	if h := (Credential{Username: "ops@example.com", Token: "abcdefghijkl9876"}).Hint(); h != "ops@example.com, token …9876" {
		t.Fatal(h)
	}
	if h := (Credential{Token: "short"}).Hint(); h != "token …" {
		t.Fatal(h)
	}
}

func TestPublicAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "140.82.112.3": true, "2606:4700::1111": true,
		"127.0.0.1": false, "127.9.9.9": false, "10.1.2.3": false, "172.16.0.1": false, "172.31.255.255": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "100.127.255.255": false, "0.0.0.0": false, "0.1.2.3": false, "224.0.0.1": false,
		"255.255.255.255": false, "240.0.0.1": false, "198.18.0.1": false,
		"::1": false, "::": false, "fe80::1": false, "fc00::1": false, "fd12:3456::1": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "::ffff:8.8.8.8": true, "64:ff9b::a00:1": false, "2002:a00:1::": false,
	} {
		if got := PublicAddress(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}

func TestGuardCheckURL(t *testing.T) {
	g := Guard{}
	for raw, ok := range map[string]bool{
		"https://gitlab.com/api/v4/projects": true, "https://acme.atlassian.net/rest/api/2/myself": true,
		"http://gitlab.com/x": false, "ftp://gitlab.com": false, "https://127.0.0.1/x": false, "https://[::1]/x": false,
		"https://169.254.169.254/computeMetadata/v1": false, "https://metadata.google.internal/x": false, "https://localhost/x": false,
		"https://kagent-controller/x": false, "https://svc.ns.svc.cluster.local/x": false, "https://user:pw@gitlab.com/x": false,
		"https://10.0.0.1:443/x": false, "/relative": false,
	} {
		if err := g.CheckURL(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	narrow := Guard{AllowedHosts: []string{"*.atlassian.net", "gitlab.com"}}
	for raw, ok := range map[string]bool{
		"https://acme.atlassian.net/x": true, "https://gitlab.com/x": true, "https://GitLab.com/x": true,
		"https://gitlab.example.com/x": false, "https://atlassian.net.evil.com/x": false,
	} {
		if err := narrow.CheckURL(raw); (err == nil) != ok {
			t.Errorf("allowed hosts %s: %v", raw, err)
		}
	}
	if err := (Guard{AllowInsecure: true}).CheckURL("http://127.0.0.1:8080/x"); err != nil {
		t.Fatal(err)
	}
}

func TestGuardClient(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	// A host name that resolves to loopback is refused at dial time, after
	// resolution: the URL check alone cannot see it.
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	c := Guard{}.Client()
	req, _ := http.NewRequest(http.MethodGet, "https://localhost:"+port+"/", nil)
	if _, err := c.Transport.(guardedTransport).next.RoundTrip(req); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("dial to a name resolving to loopback: %v", err)
	}
	ctl := Guard{}.control
	if err := ctl("tcp", "127.0.0.1:443", nil); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("dial control: %v", err)
	}
	if err := ctl("tcp6", "[::1]:443", nil); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("dial control v6: %v", err)
	}
	if err := ctl("tcp", "8.8.8.8:443", nil); err != nil {
		t.Fatalf("public address: %v", err)
	}
	// Through the real client, an https server on loopback is refused.
	if _, err := c.Get(srv.URL); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("loopback: %v", err)
	}

	// Redirects stay on the same host.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("other")) }))
	defer other.Close()
	mux := http.NewServeMux()
	same := httptest.NewServer(mux)
	defer same.Close()
	mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/x", http.StatusFound) })
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	insecure := Guard{AllowInsecure: true}.Client()
	resp, err := insecure.Get(same.URL + "/same")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("same-host redirect: %v", err)
	}
	_ = resp.Body.Close()
	if _, err := insecure.Get(same.URL + "/away"); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("cross-host redirect: %v", err)
	}
	// Plain http needs AllowInsecure.
	if _, err := c.Get(same.URL + "/ok"); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("http: %v", err)
	}
}
