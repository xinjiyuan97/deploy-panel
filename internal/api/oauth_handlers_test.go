package api

import "testing"

func TestLookupStringClaim(t *testing.T) {
	payload := map[string]any{"data": map[string]any{"name": "admin"}}
	got, ok := lookupStringClaim(payload, "data.name")
	if !ok || got != "admin" {
		t.Fatalf("nested claim not found: %q, %v", got, ok)
	}
	if _, ok := lookupStringClaim(payload, "data.missing"); ok {
		t.Fatal("missing claim should not be found")
	}
}
