package dedupe

import (
	"reflect"
	"testing"
)

func TestUniqueNormalizesBeforeDeduplicating(t *testing.T) {
	got := Unique([]string{" alpha ", "alpha", "", "  ", "beta", " beta "})
	want := []string{"alpha", "beta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Unique() = %#v, want %#v", got, want)
	}
}
