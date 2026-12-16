package setupbrowser

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Egress is the setup browsers' only way out of the cluster: an HTTP
// CONNECT proxy that opens a tunnel only to an allowed host on port 443,
// and only to a public address. It runs in its own pod, so the limit on
// where a browser goes does not rest on the browser (which runs without
// Chromium's sandbox) but on a small program the browser cannot change.
//
// It resolves the name itself and dials the address it checked, so a name
// that resolves to a private address, or changes between check and dial,
// gets nowhere.
type Egress struct {
	Hosts Hosts
	// Blocked are ranges never dialled, on top of the ones every Egress
	// refuses (see alwaysBlocked).
	Blocked []netip.Prefix
	Log     *slog.Logger

	// MaxTunnels bounds open tunnels; zero means 64.
	MaxTunnels int
	// IdleTimeout ends a tunnel with no traffic either way; zero means 2
	// minutes.
	IdleTimeout time.Duration
	// Resolver and Dial are for tests; nil means the system's.
	Resolver interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	}
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)

	open atomic.Int64
}

// alwaysBlocked are ranges that are never public: private, shared, loopback,
// link-local (the metadata server), multicast, reserved, documentation and
// benchmarking ranges, for IPv4 and IPv6.
var alwaysBlocked = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"::/128", "::1/128", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64",
	"2001::/23", "2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
)

func mustPrefixes(list ...string) []netip.Prefix {
	out, err := ParsePrefixes(list)
	if err != nil {
		panic(err)
	}
	return out
}

// ParsePrefixes reads CIDR ranges such as 10.0.0.0/8; a bare address is
// one host.
func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("blocked range %q: %w", s, err)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("blocked range %q: %w", s, err)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Public reports whether a may be dialled: not in a blocked range.
func (e *Egress) Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() || a.IsMulticast() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range alwaysBlocked {
		if p.Contains(a) {
			return false
		}
	}
	for _, p := range e.Blocked {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func (e *Egress) log() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

// Handler serves CONNECT, and GET /healthz for the pod's probe.
func (e *Egress) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			_, _ = io.WriteString(w, "ok\n")
			return
		}
		if r.Method != http.MethodConnect {
			http.Error(w, "only CONNECT to port 443 is served", http.StatusMethodNotAllowed)
			return
		}
		e.connect(w, r)
	})
}

// errRefused is a tunnel the rules do not allow; its text goes back to the
// browser and to the log.
type errRefused string

func (e errRefused) Error() string { return string(e) }

// Resolve checks a CONNECT target and returns the address to dial.
func (e *Egress) Resolve(ctx context.Context, target string) (netip.AddrPort, string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return netip.AddrPort{}, "", errRefused("the target is not host:port")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if port != "443" {
		return netip.AddrPort{}, host, errRefused("only port 443 is allowed")
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return netip.AddrPort{}, host, errRefused("an address is not a host name")
	}
	allowed := false
	for _, p := range e.Hosts {
		if p.Match(host) {
			allowed = true
			break
		}
	}
	if !allowed {
		return netip.AddrPort{}, host, errRefused("the host is not on the setup browser's list")
	}
	var res interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	} = net.DefaultResolver
	if e.Resolver != nil {
		res = e.Resolver
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := res.LookupNetIP(rctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return netip.AddrPort{}, host, fmt.Errorf("looking up %s: %w", host, errors.Join(err, errNoAddress(len(addrs))))
	}
	// Every address must be public: a name that also points inside is not
	// one a browser should be using.
	for _, a := range addrs {
		if !e.Public(a) {
			return netip.AddrPort{}, host, errRefused("the host resolves to an address that is not public")
		}
	}
	p, _ := strconv.ParseUint(port, 10, 16)
	return netip.AddrPortFrom(addrs[0].Unmap(), uint16(p)), host, nil
}

func errNoAddress(n int) error {
	if n == 0 {
		return errors.New("no address")
	}
	return nil
}

func (e *Egress) connect(w http.ResponseWriter, r *http.Request) {
	max := int64(e.MaxTunnels)
	if max <= 0 {
		max = 64
	}
	if e.open.Add(1) > max {
		e.open.Add(-1)
		http.Error(w, "too many tunnels", http.StatusServiceUnavailable)
		return
	}
	defer e.open.Add(-1)

	addr, host, err := e.Resolve(r.Context(), r.Host)
	if err != nil {
		var ref errRefused
		if errors.As(err, &ref) {
			e.log().Info("tunnel refused", "host", host, "why", err.Error())
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		e.log().Info("tunnel failed", "host", host, "err", err)
		http.Error(w, "the host could not be looked up", http.StatusBadGateway)
		return
	}
	dial := e.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: 10 * time.Second}
		dial = d.DialContext
	}
	upstream, err := dial(r.Context(), "tcp", addr.String())
	if err != nil {
		e.log().Info("tunnel failed", "host", host, "err", err)
		http.Error(w, "the host could not be reached", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tunnels are not supported here", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	e.pipe(client, buf, upstream)
}

// pipe copies both ways until either side ends or neither sends for the
// idle timeout.
func (e *Egress) pipe(client net.Conn, buf *bufio.ReadWriter, upstream net.Conn) {
	idle := e.IdleTimeout
	if idle <= 0 {
		idle = 2 * time.Minute
	}
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done); _ = client.Close(); _ = upstream.Close() }) }
	copyOne := func(dst net.Conn, src io.Reader) {
		defer stop()
		b := make([]byte, 32<<10)
		for {
			n, err := src.Read(b)
			if n > 0 {
				last.Store(time.Now().UnixNano())
				if _, werr := dst.Write(b[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	// Bytes the client sent after the CONNECT line are already buffered.
	var fromClient io.Reader = client
	if buf != nil && buf.Reader.Buffered() > 0 {
		fromClient = io.MultiReader(io.LimitReader(buf.Reader, int64(buf.Reader.Buffered())), client)
	}
	go copyOne(upstream, fromClient)
	go copyOne(client, upstream)
	t := time.NewTicker(idle / 4)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if time.Since(time.Unix(0, last.Load())) > idle {
				stop()
				return
			}
		}
	}
}

// Open is the number of tunnels open now.
func (e *Egress) Open() int { return int(e.open.Load()) }

// ProbeClosed checks that none of addrs can be reached from here: each
// is a host:port that NetworkPolicy should drop. It returns an error naming
// the first one that answered, refused connections included (a refusal
// means the packet got there). A timeout or no route counts as closed.
func ProbeClosed(ctx context.Context, timeout time.Duration, addrs ...string) error {
	errs := make([]error, len(addrs))
	var wg sync.WaitGroup
	for i, a := range addrs {
		if a == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := net.Dialer{Timeout: timeout}
			c, err := d.DialContext(ctx, "tcp", a)
			switch {
			case err == nil:
				_ = c.Close()
				errs[i] = fmt.Errorf("%s is reachable: the cluster does not enforce the network policy this pod needs", a)
			case isRefused(err):
				errs[i] = fmt.Errorf("%s answered: the cluster does not enforce the network policy this pod needs", a)
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func isRefused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
