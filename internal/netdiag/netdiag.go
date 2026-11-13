// Package netdiag provides actionable network diagnostics for
// `icode doctor --network-only`: per-endpoint reachability, latency, and
// failure classification with a concrete next step (proxy / DNS / TLS /
// endpoint config). It never sends credentials — probes are unauthenticated
// GETs, so an HTTP 401 still proves the network path and TLS are healthy.
package netdiag

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Status classifies a probe outcome.
type Status int

const (
	StatusOK      Status = iota // an HTTP response arrived (any code) — network + TLS fine
	StatusDNS                   // name resolution failed
	StatusTimeout               // connect or response timed out
	StatusTLS                   // TLS handshake / certificate failure
	StatusRefused               // TCP connection refused
	StatusOther                 // anything else
)

// Result is one endpoint probe outcome.
type Result struct {
	URL      string
	Status   Status
	HTTPCode int // set when Status == StatusOK
	Latency  time.Duration
	Detail   string // raw error text (empty on success)
}

// OK reports whether the endpoint answered at the HTTP layer.
func (r Result) OK() bool { return r.Status == StatusOK }

// Hint returns a user-actionable next step for a failed probe (Chinese,
// matching doctor's output language). Empty for successful probes.
func (r Result) Hint() string {
	switch r.Status {
	case StatusDNS:
		return "域名解析失败：检查 DNS 与网络连接；使用代理时确认代理能解析该域名"
	case StatusTimeout:
		return "连接超时：检查代理设置（HTTPS_PROXY）与防火墙；境外端点在国内网络常需代理"
	case StatusTLS:
		return "TLS 握手失败：检查系统时间、证书链，或代理/网关的证书拦截"
	case StatusRefused:
		return "连接被拒绝：端点不可达或代理未运行；确认 api_base 配置正确"
	case StatusOther:
		return "网络错误：检查网络、代理与 api_base 配置（详见错误信息）"
	}
	return ""
}

// Probe GETs url with client and classifies the outcome. Any HTTP response
// (including 401/403/404) counts as reachable: the point is the network path,
// not the API's auth opinion. The response body is drained (bounded) so the
// connection can be reused.
func Probe(ctx context.Context, client *http.Client, url string) Result {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Result{URL: url, Status: StatusOther, Detail: err.Error()}
	}
	resp, err := client.Do(req)
	lat := time.Since(start)
	if err != nil {
		return Result{URL: url, Status: classify(err), Latency: lat, Detail: err.Error()}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return Result{URL: url, Status: StatusOK, HTTPCode: resp.StatusCode, Latency: lat}
}

// classify maps a transport error to a Status. Type assertions first (locale
// independent), string fallbacks second (Windows WSA error texts).
func classify(err error) Status {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return StatusDNS
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return StatusTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return StatusTimeout
	}
	var unknownAuthority x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	var hostnameErr x509.HostnameError
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &unknownAuthority) || errors.As(err, &certInvalid) ||
		errors.As(err, &hostnameErr) || errors.As(err, &recordHeader) {
		return StatusTLS
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return StatusRefused
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "dns"):
		return StatusDNS
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline exceeded"):
		return StatusTimeout
	case strings.Contains(msg, "tls:"), strings.Contains(msg, "certificate"), strings.Contains(msg, "x509"):
		return StatusTLS
	case strings.Contains(msg, "refused"):
		return StatusRefused
	}
	return StatusOther
}

// ProxyVar is one proxy-related environment variable (value redacted).
type ProxyVar struct {
	Name  string
	Value string
}

// proxyVarNames lists the proxy variables curl/Go's httpproxy honor, in
// display order. Both cases are checked because Windows env is case-
// insensitive while Go's os.Getenv on Unix is not.
var proxyVarNames = []string{
	"HTTPS_PROXY", "https_proxy",
	"HTTP_PROXY", "http_proxy",
	"ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy",
}

// ProxyFromEnv collects the proxy variables that are actually set, with
// userinfo (user:password@) redacted — proxy URLs frequently embed credentials
// and doctor output ends up in screenshots and bug reports.
func ProxyFromEnv() []ProxyVar {
	var out []ProxyVar
	for _, name := range proxyVarNames {
		if v := os.Getenv(name); v != "" {
			out = append(out, ProxyVar{Name: name, Value: RedactProxy(v)})
		}
	}
	return out
}

var proxyUserinfo = regexp.MustCompile(`://[^/@]*@`)

// RedactProxy strips userinfo from a proxy URL. Works on malformed URLs too
// (best effort): anything between "://" and "@" is replaced.
func RedactProxy(raw string) string {
	return proxyUserinfo.ReplaceAllString(raw, "://***@")
}
