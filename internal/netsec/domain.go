package netsec

import (
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
)

// Domain policy is the second half of network control. The SSRF checks answer
// "is this address safe to dial at all"; this answers "is this destination one
// the operator allows".
//
// It deliberately applies only to model-initiated fetches. Vendor API calls,
// OAuth and MCP transports are configured by the user and must not be broken
// by an allowlist meant for web access.
//
// Semantics:
//   - Denied always wins, even if the host also appears in Allowed.
//   - A non-empty allowlist becomes the complete set of reachable hosts.
//   - An empty allowlist means "no restriction beyond the SSRF checks".
//   - Entries match the host itself and any subdomain ("example.com" covers
//     "api.example.com" but not "notexample.com").
type domainPolicy struct {
	allowed []string
	denied  []string
}

var policy atomic.Pointer[domainPolicy]

func init() {
	policy.Store(&domainPolicy{})
}

// SetDomainPolicy installs the operator's lists. Empty slices mean "no
// restriction"; entries are lowercased and stripped of scheme/port noise so a
// pasted URL still works as a rule.
func SetDomainPolicy(allowed, denied []string) {
	policy.Store(&domainPolicy{
		allowed: normalizeDomains(allowed),
		denied:  normalizeDomains(denied),
	})
}

// DomainPolicyStatus reports the active policy, for `icode doctor` output.
func DomainPolicyStatus() (allowed, denied []string) {
	p := policy.Load()
	if p == nil {
		return nil, nil
	}
	return append([]string(nil), p.allowed...), append([]string(nil), p.denied...)
}

// CheckDomainPolicy enforces the allow/deny lists for a URL.
func CheckDomainPolicy(raw string) error {
	p := policy.Load()
	if p == nil || (len(p.allowed) == 0 && len(p.denied) == 0) {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("URL has no host: %q", raw)
	}

	for _, d := range p.denied {
		if hostMatches(host, d) {
			return fmt.Errorf("network policy: %s is blocked by denied_domains", host)
		}
	}
	if len(p.allowed) == 0 {
		return nil
	}
	for _, a := range p.allowed {
		if hostMatches(host, a) {
			return nil
		}
	}
	return fmt.Errorf("network policy: %s is not in allowed_domains", host)
}

// hostMatches reports whether host equals rule or is a subdomain of it.
func hostMatches(host, rule string) bool {
	if rule == "" {
		return false
	}
	if host == rule {
		return true
	}
	return strings.HasSuffix(host, "."+rule)
}

// normalizeDomains accepts "example.com", "*.example.com", "https://example.com/x"
// and "example.com:8443" and reduces each to a bare host suffix.
func normalizeDomains(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		item := strings.TrimSpace(strings.ToLower(raw))
		if item == "" {
			continue
		}
		if strings.Contains(item, "://") {
			if u, err := url.Parse(item); err == nil {
				item = u.Hostname()
			}
		} else if i := strings.IndexByte(item, '/'); i >= 0 {
			item = item[:i]
		}
		if i := strings.LastIndexByte(item, ':'); i > 0 && !strings.Contains(item[i+1:], "]") {
			// Strip ":port" but keep IPv6 literals intact.
			if !strings.Contains(item, "]:") {
				item = item[:i]
			}
		}
		item = strings.TrimPrefix(item, "*.")
		item = strings.Trim(item, ".")
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}
