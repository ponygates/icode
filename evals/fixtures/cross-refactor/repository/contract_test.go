package repository

import (
	"testing"

	"evalrefactor/internal/refactorguard"
)

func TestRefactorAndBehavior(t *testing.T) {
	refactorguard.RequireSplit(t, "store.go", []string{"type Item struct"}, "model.go", "store.go")
	store := NewStore()
	if err := store.Add(Item{ID: "1", Name: "one"}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get("1")
	if err != nil || got.Name != "one" || len(store.All()) != 1 {
		t.Fatalf("store behavior broken: %+v, %v", got, err)
	}
	if err := store.Add(Item{}); err == nil {
		t.Fatal("empty id must fail")
	}
}
