package setupbrowser

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type fakeResolver map[string][]netip.Addr

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	return f[host], nil
}

func testEgress(t *testing.T) *Egress {
	t.Helper()
	hs, err := ParseHosts([]string{"gitlab.com", "*.gitlab-static.net"})
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := ParsePrefixes([]string{"34.1.2.3", "35.0.0.0/16"})
	if err != nil {
		t.Fatal(err)
	}
	return &Egress{Hosts: hs, Blocked: blocked, Resolver: fakeResolver{
		"gitlab.com":                {netip.MustParseAddr("172.65.251.78")},
		"assets.gitlab-static.net":  {netip.MustParseAddr("104.18.26.123")},
		"rebind.gitlab-static.net":  {netip.MustParseAddr("104.18.26.1"), netip.MustParseAddr("10.0.0.5")},
		"meta.gitlab-static.net":    {netip.MustParseAddr("169.254.169.254")},
		"api.gitlab-static.net":     {netip.MustParseAddr("34.1.2.3")},
		"pod.gitlab-static.net":     {netip.MustParseAddr("35.0.9.9")},
		"mapped.gitlab-static.net":  {netip.MustParseAddr("::ffff:10.1.1.1")},
		"bench.gitlab-static.net":   {netip.MustParseAddr("198.18.0.1")},
		"v6.gitlab-static.net":      {netip.MustParseAddr("2606:4700::6812:1a7b")},
		"v6local.gitlab-static.net": {netip.MustParseAddr("fd00::1")},
	}}
}

func TestEgressResolve(t *testing.T) {
	e := testEgress(t)
	ok := map[string]string{
		"gitlab.com:443":               "172.65.251.78:443",
		"GitLab.com.:443":              "172.65.251.78:443",
		"assets.gitlab-static.net:443": "104.18.26.123:443",
		"v6.gitlab-static.net:443":     "[2606:4700::6812:1a7b]:443",
	}
	for target, want := range ok {
		got, _, err := e.Resolve(context.Background(), target)
		if err != nil || got.String() != want {
			t.Errorf("%s: got %v, %v; want %s", target, got, err, want)
		}
	}
	refused := []string{
		"gitlab.com:80", "gitlab.com:8443", "evil.example:443", "gitlab-static.net:443",
		"172.65.251.78:443", "[::1]:443", "rebind.gitlab-static.net:443", "meta.gitlab-static.net:443",
		"api.gitlab-static.net:443", "pod.gitlab-static.net:443", "mapped.gitlab-static.net:443",
		"bench.gitlab-static.net:443", "v6local.gitlab-static.net:443", "gitlab.com",
		"none.gitlab-static.net:443",
	}
	for _, target := range refused {
		if got, _, err := e.Resolve(context.Background(), target); err == nil {
			t.Errorf("%s: allowed (%v), want refused", target, got)
		}
	}
}

func TestEgressPublic(t *testing.T) {
	e := &Egress{}
	for _, a := range []string{"10.1.2.3", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.31.0.1",
		"192.0.0.10", "192.168.1.1", "198.19.255.255", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"0.1.2.3", "::1", "fe80::1", "fc00::1", "::ffff:192.168.0.1", "64:ff9b::a00:1"} {
		if e.Public(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as public", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "172.65.251.78", "104.18.26.123", "2606:4700::1"} {
		if !e.Public(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as not public", a)
		}
	}
}

// TestEgressTunnel opens a real tunnel through the handler to a local
// listener standing in for gitlab.com, and checks refusals over HTTP.
func TestEgressTunnel(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		c, err := up.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, 5)
		if _, err := io.ReadFull(c, b); err == nil {
			_, _ = c.Write([]byte("pong:" + string(b)))
		}
	}()
	e := testEgress(t)
	var dialled string
	e.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialled = addr
		return (&net.Dialer{}).DialContext(ctx, network, up.Addr().String())
	}
	srv := httptest.NewServer(e.Handler())
	defer srv.Close()

	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	// The first bytes of the tunnel ride along with the CONNECT request.
	if _, err := io.WriteString(c, "CONNECT gitlab.com:443 HTTP/1.1\r\nHost: gitlab.com:443\r\n\r\nhello"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	got := make([]byte, 10)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "pong:hello" {
		t.Fatalf("tunnel read %q, %v", got, err)
	}
	if dialled != "172.65.251.78:443" {
		t.Errorf("dialled %s, want the checked address", dialled)
	}

	for target, code := range map[string]int{"evil.example:443": 403, "gitlab.com:22": 403, "meta.gitlab-static.net:443": 403, "none.gitlab-static.net:443": 502} {
		req, _ := http.NewRequest(http.MethodConnect, srv.URL, nil)
		req.Host = target
		resp, err := http.DefaultTransport.(*http.Transport).RoundTrip(req)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		resp.Body.Close()
		if resp.StatusCode != code {
			t.Errorf("%s: status %d, want %d", target, resp.StatusCode, code)
		}
	}
	resp, err = http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	resp.Body.Close()
	resp, err = http.Get(srv.URL + "/https://gitlab.com/")
	if err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("plain GET: %v %v", resp, err)
	}
	resp.Body.Close()
}

func TestEgressTunnelCap(t *testing.T) {
	e := testEgress(t)
	e.MaxTunnels = 1
	e.open.Store(1)
	srv := httptest.NewServer(e.Handler())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodConnect, srv.URL, nil)
	req.Host = "gitlab.com:443"
	resp, err := http.DefaultTransport.(*http.Transport).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d, want 503 at the cap", resp.StatusCode)
	}
}

func TestProbeClosed(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := ProbeClosed(context.Background(), time.Second, l.Addr().String()); err == nil {
		t.Error("an open port counted as closed")
	}
	addr := l.Addr().String()
	l.Close()
	if err := ProbeClosed(context.Background(), time.Second, addr); err == nil {
		t.Error("a refused port counted as closed: a refusal means the packet got through")
	}
	if err := ProbeClosed(context.Background(), time.Second, "", ""); err != nil {
		t.Errorf("no addresses: %v", err)
	}
}
