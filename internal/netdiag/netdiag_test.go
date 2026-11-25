package netdiag

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProbeReachable(t *testing.T) {
	for _, code := range []int{200, 401, 403, 404, 500} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		res := Probe(context.Background(), srv.Client(), srv.URL)
		srv.Close()
		if !res.OK() || res.HTTPCode != code {
			t.Errorf("HTTP %d: expected reachable with code %d, got status=%v code=%d detail=%s",
				code, code, res.Status, res.HTTPCode, res.Detail)
		}
		if res.Latency <= 0 {
			t.Error("latency must be measured")
		}
	}
}

func TestProbeRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // port now closed → connection refused
	res := Probe(context.Background(), &http.Client{Timeout: 3 * time.Second}, url)
	if res.Status != StatusRefused {
		t.Errorf("closed port: expected StatusRefused, got %v (%s)", res.Status, res.Detail)
	}
	if res.Hint() == "" {
		t.Error("failed probe must carry an actionable hint")
	}
}

func TestProbeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	res := Probe(context.Background(), &http.Client{Timeout: 50 * time.Millisecond}, srv.URL)
	if res.Status != StatusTimeout {
		t.Errorf("slow server: expected StatusTimeout, got %v (%s)", res.Status, res.Detail)
	}
}

func TestProbeBadURL(t *testing.T) {
	// Isolate the resolver test from HTTP(S)_PROXY: a proxy can answer for a
	// nonexistent host (e.g. 403), which correctly means "proxy reachable"
	// in production but says nothing about DNS for the target hostname.
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	res := Probe(context.Background(), client, "http://no-such-host-icode-test.invalid")
	if res.OK() {
		t.Fatal("nonexistent host must not be reachable")
	}
	if res.Status != StatusDNS && res.Status != StatusOther && res.Status != StatusTimeout {
		// Depending on the resolver, .invalid may yield DNS or a proxy error.
		t.Errorf("expected DNS/Other/Timeout, got %v", res.Status)
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		err  error
		want Status
	}{
		{&net.DNSError{Err: "no such host", Name: "x"}, StatusDNS},
		{context.DeadlineExceeded, StatusTimeout},
		{x509.UnknownAuthorityError{}, StatusTLS},
		{x509.CertificateInvalidError{}, StatusTLS},
		{x509.HostnameError{}, StatusTLS},
		{syscall.ECONNREFUSED, StatusRefused},
		{fmt.Errorf("wrapped: %w", &net.DNSError{Err: "no such host"}), StatusDNS},
		{errors.New("dial tcp: lookup x: no such host"), StatusDNS},
		{errors.New("net/http: request canceled (Client.Timeout exceeded)"), StatusTimeout},
		{errors.New("tls: failed to verify certificate"), StatusTLS},
		{errors.New("x509: certificate signed by unknown authority"), StatusTLS},
		{errors.New("dial tcp 127.0.0.1:1: connect: connection refused"), StatusRefused},
		{errors.New("No connection could be made because the target machine actively refused it"), StatusRefused},
		{errors.New("something else entirely"), StatusOther},
	}
	for _, c := range cases {
		if got := classify(c.err); got != c.want {
			t.Errorf("classify(%q) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestRedactProxy(t *testing.T) {
	cases := []struct{ in, want string }{
		{"http://user:pass@proxy.local:8080", "http://***@proxy.local:8080"},
		{"http://proxy.local:8080", "http://proxy.local:8080"},
		{"socks5://u:p@127.0.0.1:1080", "socks5://***@127.0.0.1:1080"},
		{"proxy.local:8080", "proxy.local:8080"},
		{"", ""},
	}
	for _, c := range cases {
		if got := RedactProxy(c.in); got != c.want {
			t.Errorf("RedactProxy(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestProxyFromEnv(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://user:secret@proxy.local:8080")
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	vars := ProxyFromEnv()
	found := map[string]string{}
	for _, v := range vars {
		found[v.Name] = v.Value
	}
	if got := found["HTTPS_PROXY"]; got != "http://***@proxy.local:8080" {
		t.Errorf("HTTPS_PROXY not redacted: %q", got)
	}
	if got := found["NO_PROXY"]; got != "localhost,127.0.0.1" {
		t.Errorf("NO_PROXY mangled: %q", got)
	}
	for _, v := range vars {
		if strings.Contains(v.Value, "secret") {
			t.Errorf("credential leaked in %s=%s", v.Name, v.Value)
		}
	}
}
