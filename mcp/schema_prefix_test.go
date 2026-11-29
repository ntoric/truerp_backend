package mcp

import "testing"

func TestValidateArgsStripsSearchPrefixFromUUID(t *testing.T) {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"id": map[string]any{"type": "string", "format": "uuid"}},
		"required":   []any{"id"},
	}
	const id = "88427ff1-36aa-4062-b5ac-296401c657ed"
	got, err := validateArgs(schema, map[string]any{"id": "invoice:" + id})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got["id"] != id {
		t.Fatalf("id = %v, want %v", got["id"], id)
	}
	if _, err := validateArgs(schema, map[string]any{"id": "invoice:not-a-uuid"}); err == nil {
		t.Fatal("expected invalid uuid error")
	}
}
