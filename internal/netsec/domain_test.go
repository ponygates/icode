package netsec

import (
	"strings"
	"testing"
)

func withPolicy(t *testing.T, allowed, denied []string) {
	t.Helper()
	SetDomainPolicy(allowed, denied)
	t.Cleanup(func() { SetDomainPolicy(nil, nil) })
}

func TestNoPolicyAllowsEverything(t *testing.T) {
	withPolicy(t, nil, nil)
	if err := CheckDomainPolicy("https://example.com/a"); err != nil {
		t.Fatalf("unexpected refusal: %v", err)
	}
}

func TestAllowListRestrictsToNamedHosts(t *testing.T) {
	withPolicy(t, []string{"docs.example.com"}, nil)

	if err := CheckDomainPolicy("https://docs.example.com/page"); err != nil {
		t.Fatalf("allowed host refused: %v", err)
	}
	err := CheckDomainPolicy("https://evil.com/")
	if err == nil {
		t.Fatal("host outside the allowlist was permitted")
	}
	if !strings.Contains(err.Error(), "allowed_domains") {
		t.Fatalf("error does not explain the rule: %v", err)
	}
}

// A pasted entry like "*.example.com" or a bare URL should behave like the
// domain it names — otherwise the rule silently never matches.
func TestAllowListMatchesSubdomainsAndNormalises(t *testing.T) {
	withPolicy(t, []string{"https://*.example.com/path", "api.other.com:8443"}, nil)

	for _, u := range []string{
		"https://example.com/",
		"https://api.example.com/v1",
		"https://deep.api.example.com/x",
		"https://api.other.com/y",
	} {
		if err := CheckDomainPolicy(u); err != nil {
			t.Errorf("%s should be allowed: %v", u, err)
		}
	}
	if err := CheckDomainPolicy("https://notexample.com/"); err == nil {
		t.Fatal("suffix match leaked to a lookalike domain")
	}
}

// Deny wins over allow: an operator adding an exception must not have to
// remove it from the allowlist first.
func TestDenyBeatsAllow(t *testing.T) {
	withPolicy(t, []string{"example.com"}, []string{"secret.example.com"})

	if err := CheckDomainPolicy("https://www.example.com/"); err != nil {
		t.Fatalf("plain subdomain should pass: %v", err)
	}
	err := CheckDomainPolicy("https://secret.example.com/")
	if err == nil {
		t.Fatal("denied host was permitted because it matched the allowlist")
	}
	if !strings.Contains(err.Error(), "denied_domains") {
		t.Fatalf("error does not explain the rule: %v", err)
	}
}

func TestDenyOnlyBlocksNamedHosts(t *testing.T) {
	withPolicy(t, nil, []string{"telemetry.example.com"})

	if err := CheckDomainPolicy("https://docs.example.com/"); err != nil {
		t.Fatalf("unrelated host blocked: %v", err)
	}
	if err := CheckDomainPolicy("https://telemetry.example.com/v1"); err == nil {
		t.Fatal("denied host allowed")
	}
}

func TestPolicyRejectsHostlessURL(t *testing.T) {
	withPolicy(t, []string{"example.com"}, nil)
	if err := CheckDomainPolicy("file:///etc/passwd"); err == nil {
		t.Fatal("URL without a host should be refused once a policy is set")
	}
}

func TestDomainPolicyStatusRoundTrip(t *testing.T) {
	withPolicy(t, []string{"A.example.com"}, []string{"b.example.com"})
	allowed, denied := DomainPolicyStatus()
	if len(allowed) != 1 || allowed[0] != "a.example.com" {
		t.Fatalf("allowed = %v", allowed)
	}
	if len(denied) != 1 || denied[0] != "b.example.com" {
		t.Fatalf("denied = %v", denied)
	}
}
