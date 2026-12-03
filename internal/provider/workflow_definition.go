package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/keeperhub/keeperhub-go"
)

var (
	_ basetypes.StringTypable                    = definitionType{}
	_ basetypes.StringValuableWithSemanticEquals = definitionValue{}
	_ xattr.ValidateableAttribute                = definitionValue{}
)

// definitionType is a workflow definition held as JSON text. Two values are
// semantically equal when keeperhub.EqualDefinitions says so.
type definitionType struct {
	basetypes.StringType
}

func (t definitionType) Equal(o attr.Type) bool {
	other, ok := o.(definitionType)
	return ok && t.StringType.Equal(other.StringType)
}

func (t definitionType) String() string {
	return "provider.definitionType"
}

func (t definitionType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return definitionValue{StringValue: in}, nil
}

func (t definitionType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	value, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	str, ok := value.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T", value)
	}
	return definitionValue{StringValue: str}, nil
}

func (t definitionType) ValueType(_ context.Context) attr.Value {
	return definitionValue{}
}

// definitionValue is a value of definitionType.
type definitionValue struct {
	basetypes.StringValue
}

func (v definitionValue) Equal(o attr.Value) bool {
	other, ok := o.(definitionValue)
	return ok && v.StringValue.Equal(other.StringValue)
}

func (v definitionValue) Type(_ context.Context) attr.Type {
	return definitionType{}
}

// StringSemanticEquals keeps the configured text in state when the server's
// copy describes the same workflow.
func (v definitionValue) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	other, ok := newValuable.(definitionValue)
	if !ok {
		diags.AddError("Semantic equality check error",
			fmt.Sprintf("Expected a workflow definition value, got %T. This is a bug in the provider.", newValuable))
		return false, diags
	}
	return sameDefinition(v, other), diags
}

func (v definitionValue) ValidateAttribute(_ context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	if _, err := parseDefinition(v.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid workflow definition", err.Error())
	}
}

// newDefinitionValue is a known definition holding text.
func newDefinitionValue(text string) definitionValue {
	return definitionValue{StringValue: basetypes.NewStringValue(text)}
}

// sameDefinition reports whether a and b are known and describe the same workflow.
func sameDefinition(a, b definitionValue) bool {
	if a.IsNull() || a.IsUnknown() || b.IsNull() || b.IsUnknown() {
		return false
	}
	left, err := parseDefinition(a.ValueString())
	if err != nil {
		return false
	}
	right, err := parseDefinition(b.ValueString())
	if err != nil {
		return false
	}
	equal, err := keeperhub.EqualDefinitions(left, right)
	return err == nil && equal
}

// parseDefinition reads the nodes and edges of a JSON object, ignoring any
// other top-level field an editor export carries.
func parseDefinition(text string) (keeperhub.WorkflowDefinition, error) {
	var fields struct {
		Nodes json.RawMessage `json:"nodes"`
		Edges json.RawMessage `json:"edges"`
	}
	trimmed := bytes.TrimSpace([]byte(text))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return keeperhub.WorkflowDefinition{}, errors.New(`the definition must be a JSON object with "nodes" and "edges" arrays`)
	}
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return keeperhub.WorkflowDefinition{}, fmt.Errorf("the definition is not valid JSON: %w", err)
	}
	if !isJSONArray(fields.Nodes) {
		return keeperhub.WorkflowDefinition{}, errors.New(`the definition must have a "nodes" array`)
	}
	if !isJSONArray(fields.Edges) {
		return keeperhub.WorkflowDefinition{}, errors.New(`the definition must have an "edges" array`)
	}
	def := keeperhub.WorkflowDefinition{Nodes: fields.Nodes, Edges: fields.Edges}
	// Equality reads every value the way the server stores it, so it finds values the server cannot keep.
	if _, err := keeperhub.EqualDefinitions(def, def); err != nil {
		return keeperhub.WorkflowDefinition{}, fmt.Errorf("the definition holds a value KeeperHub cannot store: %s",
			strings.TrimPrefix(err.Error(), "keeperhub: "))
	}
	return def, nil
}

func isEmptyJSONArray(raw json.RawMessage) bool {
	var items []json.RawMessage
	return json.Unmarshal(raw, &items) == nil && len(items) == 0
}

func isJSONArray(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("["))
}

// definitionText is the JSON text state holds for a definition the server returned.
func definitionText(nodes, edges json.RawMessage) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(keeperhub.WorkflowDefinition{Nodes: nodes, Edges: edges}); err != nil {
		return "", fmt.Errorf("the server returned a definition that is not valid JSON: %w", err)
	}
	return string(bytes.TrimSpace(buf.Bytes())), nil
}

// maxQuotedCanonical bounds the canonical definition quoted in a diagnostic.
const maxQuotedCanonical = 4 << 10

// describeCompletion explains what the server adds or changes when it saves def, or returns ""
// when the stored definition would be the same. A definition the server completes never matches
// what it stores, so every plan after it would show a change.
func describeCompletion(def, canonical keeperhub.WorkflowDefinition) string {
	if equal, err := keeperhub.EqualDefinitions(def, canonical); err != nil || equal {
		return ""
	}
	detail := "KeeperHub completes this definition when it saves it, so what it stores would differ " +
		"from the file and every later plan would show a change. Add these to the file, or copy the " +
		"canonical form: " + strings.Join(definitionDifferences(def, canonical), ", ") + "."
	if text, err := definitionText(canonical.Nodes, canonical.Edges); err == nil && len(text) <= maxQuotedCanonical {
		detail += "\n\nCanonical form:\n" + text
	}
	return detail
}

// definitionDifferences lists, for a diagnostic, the paths where canonical differs from sent
// among the values definition equality compares.
func definitionDifferences(sent, canonical keeperhub.WorkflowDefinition) []string {
	var out []string
	diffItems("nodes", sent.Nodes, canonical.Nodes, []string{"id", "type", "data"}, true, &out)
	diffItems("edges", sent.Edges, canonical.Edges,
		[]string{"id", "source", "target", "sourceHandle", "targetHandle", "data"}, false, &out)
	return out
}

func diffItems(path string, sentRaw, canonicalRaw json.RawMessage, keys []string, dropStatus bool, out *[]string) {
	var sent, canonical []map[string]any
	_ = json.Unmarshal(sentRaw, &sent)
	_ = json.Unmarshal(canonicalRaw, &canonical)
	for i := range max(len(sent), len(canonical)) {
		item := fmt.Sprintf("%s[%d]", path, i)
		switch {
		case i >= len(sent):
			*out = append(*out, item+" (added)")
		case i >= len(canonical):
			*out = append(*out, item+" (removed)")
		default:
			for _, key := range keys {
				a, aok := sent[i][key]
				b, bok := canonical[i][key]
				if key == "data" && dropStatus {
					a, b = withoutStatus(a), withoutStatus(b)
				}
				diffValues(item+"."+key, a, aok, b, bok, out)
			}
		}
	}
}

func withoutStatus(v any) any {
	data, ok := v.(map[string]any)
	if !ok {
		return v
	}
	trimmed := make(map[string]any, len(data))
	for k, value := range data {
		if k != "status" {
			trimmed[k] = value
		}
	}
	return trimmed
}

func diffValues(path string, a any, aok bool, b any, bok bool, out *[]string) {
	switch {
	case !aok && !bok:
		return
	case !aok:
		*out = append(*out, path+" (added)")
		return
	case !bok:
		*out = append(*out, path+" (removed)")
		return
	}
	am, aIsMap := a.(map[string]any)
	bm, bIsMap := b.(map[string]any)
	as, aIsList := a.([]any)
	bs, bIsList := b.([]any)
	switch {
	case aIsMap && bIsMap:
		keys := slices.Collect(maps.Keys(am))
		for k := range bm {
			if _, ok := am[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			av, aok := am[k]
			bv, bok := bm[k]
			diffValues(path+"."+k, av, aok, bv, bok, out)
		}
	case aIsList && bIsList:
		for i := range max(len(as), len(bs)) {
			var av, bv any
			if i < len(as) {
				av = as[i]
			}
			if i < len(bs) {
				bv = bs[i]
			}
			diffValues(fmt.Sprintf("%s[%d]", path, i), av, i < len(as), bv, i < len(bs), out)
		}
	case !reflect.DeepEqual(a, b):
		*out = append(*out, path+" (changed)")
	}
}
