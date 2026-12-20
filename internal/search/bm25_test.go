package search

import (
	"fmt"
	"testing"
)

func ExampleIndex_Query() {
	idx := NewIndex(1.2, 0.75)
	idx.Add(Document{ID: "generic", Text: "token"})
	idx.Add(Document{ID: "auth", Text: "RefreshToken failed: expired_token"})
	for _, result := range idx.Query("RefreshToken expired_token", 2) {
		fmt.Println(result.ID)
	}
	// Output:
	// auth
	// generic
}

func TestTokenizeCodeIdentifiers(t *testing.T) {
	got := Tokenize("ConstraintPanel targetFloors TS2345 src/auth_handler.go")
	want := map[string]bool{
		"constraint":      true,
		"panel":           true,
		"constraintpanel": true,
		"target":          true,
		"floors":          true,
		"targetfloors":    true,
		"ts2345":          true,
		"src":             true,
		"auth":            true,
		"handler":         true,
		"go":              true,
	}
	seen := make(map[string]bool)
	for _, token := range got {
		seen[token] = true
	}
	for token := range want {
		if !seen[token] {
			t.Fatalf("missing token %q in %v", token, got)
		}
	}
}

func TestQueryRanksExactCodeTerm(t *testing.T) {
	idx := NewIndex(1.2, 0.75)
	idx.Add(Document{ID: "auth", Text: "TS2345 occurs in src/auth_handler.go"})
	idx.Add(Document{ID: "network", Text: "ECONNREFUSED occurs in src/client.go"})

	results := idx.Query("TS2345 auth handler", 2)
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if results[0].ID != "auth" {
		t.Fatalf("got first result %q, want auth", results[0].ID)
	}
}

func TestQueryTieBreaksByID(t *testing.T) {
	idx := NewIndex(1.2, 0.75)
	idx.Add(Document{ID: "b", Text: "same"})
	idx.Add(Document{ID: "a", Text: "same"})

	results := idx.Query("same", 2)
	if len(results) != 2 || results[0].ID != "a" || results[1].ID != "b" {
		t.Fatalf("got %#v, want a then b", results)
	}
}
