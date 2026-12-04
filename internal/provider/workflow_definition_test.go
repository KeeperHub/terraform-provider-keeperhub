package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/keeperhub/keeperhub-go"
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

func TestDescribeCompletion(t *testing.T) {
	t.Parallel()
	node := func(id, config string) string {
		return fmt.Sprintf(`{"id":%q,"type":"action","data":{"label":"","type":"action","config":%s}}`, id, config)
	}
	def := func(nodes ...string) keeperhub.WorkflowDefinition {
		return keeperhub.WorkflowDefinition{Nodes: []byte("[" + strings.Join(nodes, ",") + "]"), Edges: []byte("[]")}
	}
	many := make([]string, 0, 150)
	for i := range 150 {
		many = append(many, node(fmt.Sprintf("n%d", i), `{}`))
	}

	if got := describeCompletion(def(node("a", `{}`)), def(node("a", `{}`))); got != "" {
		t.Fatalf("equal definitions described as %q", got)
	}
	if got := describeCompletion(def(node("a", `{}`)), keeperhub.WorkflowDefinition{}); got != "" {
		t.Fatalf("an unreadable canonical form described as %q", got)
	}

	got := describeCompletion(def(node("a", `{"x":1}`)), def(node("a", `{"a.b":"", "x":2}`)))
	for _, want := range []string{
		`nodes[0].data.config["a.b"] (added), nodes[0].data.config.x (changed).`,
		"Canonical form:",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("description = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "first") {
		t.Fatalf("a short list was described as cut: %q", got)
	}

	got = describeCompletion(def(many[0]), def(many...))
	if !strings.Contains(got, "(first 100 differences)") || !strings.Contains(got, "nodes[100] (added).") ||
		strings.Contains(got, "nodes[101]") {
		t.Fatalf("description = %q, want the first 100 differences", got)
	}
	if strings.Contains(got, "Canonical form:") {
		t.Fatal("a large canonical form was quoted")
	}
}
