package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestDefinitionSemanticEquality(t *testing.T) {
	t.Parallel()
	def, err := parseDefinition(baseDefinition())
	if err != nil {
		t.Fatal(err)
	}
	served, err := definitionText(def.Nodes, def.Edges)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		other string
		want  bool
	}{
		"identical":                          {other: baseDefinition(), want: true},
		"as the server returns it":           {other: served, want: true},
		"reordered, moved and re-run":        {other: testDefinitionMoved, want: true},
		"changed threshold":                  {other: definitionWith("2", "<", "web3/check-balance"), want: false},
		"changed action":                     {other: definitionWith("1", "<", "web3/check-token-balance"), want: false},
		"not JSON":                           {other: "{", want: false},
		"nodes only":                         {other: `{"nodes": []}`, want: false},
		"extra top-level fields are ignored": {other: strings.Replace(baseDefinition(), `"name"`, `"exportedAt": 1, "name"`, 1), want: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			equal, diags := newDefinitionValue(baseDefinition()).StringSemanticEquals(context.Background(), newDefinitionValue(tc.other))
			if diags.HasError() {
				t.Fatalf("unexpected diagnostics: %v", diags)
			}
			if equal != tc.want {
				t.Fatalf("semantic equality = %v, want %v", equal, tc.want)
			}
		})
	}
}

func TestDefinitionSemanticEqualityNeedsKnownValues(t *testing.T) {
	t.Parallel()
	known := newDefinitionValue(baseDefinition())
	for name, other := range map[string]definitionValue{
		"null":    {StringValue: types.StringNull()},
		"unknown": {StringValue: types.StringUnknown()},
	} {
		if sameDefinition(known, other) || sameDefinition(other, known) {
			t.Errorf("%s definition compared equal to a known one", name)
		}
	}
}

func TestParseDefinitionErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"empty":           "",
		"array":           "[]",
		"string":          `"nodes"`,
		"trailing data":   `{"nodes": [], "edges": []} {}`,
		"nodes an object": `{"nodes": {}, "edges": []}`,
		"edges missing":   `{"nodes": []}`,
		"nodes null":      `{"nodes": null, "edges": []}`,
	}
	for name, text := range cases {
		if _, err := parseDefinition(text); err == nil {
			t.Errorf("%s: parsed without an error", name)
		}
	}
	if _, err := parseDefinition(` {"nodes": [], "edges": [], "name": "x"} `); err != nil {
		t.Errorf("a minimal definition failed: %v", err)
	}
}

func TestDefinitionTextKeepsCharacters(t *testing.T) {
	t.Parallel()
	text, err := definitionText([]byte(`[{"id":"a","data":{"condition":"x < 1 && y > 2"}}]`), []byte(`[]`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `"x < 1 && y > 2"`) {
		t.Fatalf("text = %s, want the condition unescaped", text)
	}
}
