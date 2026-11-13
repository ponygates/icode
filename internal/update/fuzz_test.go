package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

// FuzzParseChecksums: parseChecksums consumes the downloaded checksums.txt —
// a release-gate input fully controlled by whoever controls the release page.
// No input may panic, and whatever it accepts must be a well-formed digest:
// a hostile checksums.txt that smuggles a non-hex or wrong-length "sha256"
// through parsing would defeat the first half of the release trust chain.
func FuzzParseChecksums(f *testing.F) {
	f.Add("abc123  icode_windows_amd64.exe\n")
	f.Add("0000000000000000000000000000000000000000000000000000000000000000  a\n")
	f.Add("deadbeef *binary-mode.txt\r\n# comment\n\n")
	f.Add("")
	f.Add("garbage\nno digest here\n")
	f.Add("0000000000000000000000000000000000000000000000000000000000000000  a\n0000000000000000000000000000000000000000000000000000000000000000  a\n")
	f.Add("  \t  \n")
	f.Fuzz(func(t *testing.T, body string) {
		sums := parseChecksums(body)
		for name, digest := range sums {
			if name == "" {
				t.Fatalf("empty name accepted from %q", body)
			}
			if len(digest) != 64 {
				t.Fatalf("digest %q for %q is not 64 hex chars", digest, name)
			}
			if strings.ToLower(digest) != digest {
				t.Fatalf("digest %q for %q is not lowercase", digest, name)
			}
			for _, c := range digest {
				if !strings.ContainsRune("0123456789abcdef", c) {
					t.Fatalf("digest %q for %q is not hex", digest, name)
				}
			}
		}
	})
}

// FuzzVerifyMinisigWithKey: the minisign gate is the second half of the
// release trust chain. The security property is unforgeability: verification
// may only pass for exactly the bytes that were signed. The fuzzer mutates a
// legitimately signed (payload, signature) pair; any mutation that still
// verifies would mean Ed25519 broke or the parser lets crafted signatures
// through (the 74/72/64-byte slice arithmetic on truncated payloads is
// exactly where a bounds bug would live).
func FuzzVerifyMinisigWithKey(f *testing.F) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		f.Fatalf("generate key: %v", err)
	}
	var keyID [8]byte
	copy(keyID[:], pub[:8])

	payload := []byte("iCode release asset — bytes over which the minisign signature is made")
	sig := minisignSign(priv, keyID, payload)
	f.Add(payload, sig)
	f.Add([]byte("tampered payload"), sig)
	f.Add(payload, []byte("untrusted comment: x\nnot base64!!!\n"))
	f.Add([]byte{}, []byte{})
	f.Add(payload, sig[:len(sig)/2])

	f.Fuzz(func(t *testing.T, raw []byte, sigFile []byte) {
		if err := verifyMinisigWithKey(raw, sigFile, pub, keyID[:]); err == nil {
			// Verification passed: the payload must be exactly the signed
			// bytes. Ed25519 makes a collision astronomically unlikely, so
			// any hit here is a real forgery bug (or a parser hole).
			if !bytes.Equal(raw, payload) {
				t.Fatalf("forged verification: mutated payload %q verified against the signature for %q", raw, payload)
			}
		}
		// Arbitrary key material must not panic either.
		_, _, _ = embeddedPublicKeyFor(string(sigFile))
	})
}

// minisignSign produces a minisign "Ed" signature file for raw with the
// given private key (same layout as testKey.sign, without the *testing.T
// dependency fuzz setup cannot provide).
func minisignSign(priv ed25519.PrivateKey, keyID [8]byte, raw []byte) []byte {
	main := ed25519.Sign(priv, raw)
	blob := append([]byte(minisignAlgEd), keyID[:]...)
	blob = append(blob, main...)
	untrusted := "untrusted comment: iCode release signing key"
	globalMsg := append([]byte(nil), raw...)
	globalMsg = append(globalMsg, []byte(untrusted)...)
	global := ed25519.Sign(priv, globalMsg)
	return []byte(untrusted + "\n" + base64.StdEncoding.EncodeToString(blob) +
		"\ntrusted comment: fuzz\n" + base64.StdEncoding.EncodeToString(global) + "\n")
}
