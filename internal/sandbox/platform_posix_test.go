//go:build linux || darwin

package sandbox

import (
	"slices"
	"testing"
)

// The deny lists are the security boundary for reads on POSIX: a candidate
// that silently disappears from the list is a leak nobody notices. This pins
// every credential store the backends promise to mask.
func TestSecretCandidatesCoverTheRequiredStores(t *testing.T) {
	requiredDirs := []string{
		".ssh", ".aws", ".gnupg", ".kube",
		".config/gh", ".config/gcloud",
		".docker", ".azure", ".icode",
	}
	for _, want := range requiredDirs {
		if !slices.Contains(secretDirCandidates, want) {
			t.Errorf("secret directory %q is missing from the deny list", want)
		}
	}
	for _, want := range []string{".netrc", ".kubeconfig"} {
		if !slices.Contains(secretFileCandidates, want) {
			t.Errorf("secret file %q is missing from the deny list", want)
		}
	}
}
