package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/keeperhub/keeperhub-go"
)

var (
	_ basetypes.StringTypable                    = decimalType{}
	_ basetypes.StringValuableWithSemanticEquals = decimalValue{}
	_ xattr.ValidateableAttribute                = decimalValue{}
	_ validator.String                           = listedSlugValidator{}
	_ validator.String                           = jsonObjectValidator{}
)

// decimalType is a non-negative decimal number held as text, so a price keeps every digit.
// Two values are semantically equal when they are the same number, such as "0.05" and "0.050".
type decimalType struct {
	basetypes.StringType
}

func (t decimalType) Equal(o attr.Type) bool {
	other, ok := o.(decimalType)
	return ok && t.StringType.Equal(other.StringType)
}

func (t decimalType) String() string {
	return "provider.decimalType"
}

func (t decimalType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return decimalValue{StringValue: in}, nil
}

func (t decimalType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	value, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	str, ok := value.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T", value)
	}
	return decimalValue{StringValue: str}, nil
}

func (t decimalType) ValueType(_ context.Context) attr.Value {
	return decimalValue{}
}

// decimalValue is a value of decimalType.
type decimalValue struct {
	basetypes.StringValue
}

func (v decimalValue) Equal(o attr.Value) bool {
	other, ok := o.(decimalValue)
	return ok && v.StringValue.Equal(other.StringValue)
}

func (v decimalValue) Type(_ context.Context) attr.Type {
	return decimalType{}
}

// StringSemanticEquals keeps the configured text when the server writes the same number differently.
func (v decimalValue) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	other, ok := newValuable.(decimalValue)
	if !ok {
		diags.AddError("Semantic equality check error",
			fmt.Sprintf("Expected a decimal value, got %T. This is a bug in the provider.", newValuable))
		return false, diags
	}
	return sameDecimal(v, other), diags
}

func (v decimalValue) ValidateAttribute(_ context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {
	if v.IsNull() || v.IsUnknown() || decimalPattern.MatchString(v.ValueString()) {
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid decimal",
		fmt.Sprintf("%q is not a decimal number such as \"0.05\": use digits with an optional fraction after a dot.", v.ValueString()))
}

// decimalPattern is a non-negative decimal without sign, exponent or grouping.
var decimalPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// newDecimalPointerValue is the decimal s holds, or null.
func newDecimalPointerValue(s *string) decimalValue {
	return decimalValue{StringValue: basetypes.NewStringPointerValue(s)}
}

// sameDecimal reports whether a and b are the same number, or both null.
func sameDecimal(a, b decimalValue) bool {
	if a.IsNull() || a.IsUnknown() || b.IsNull() || b.IsUnknown() {
		return a.Equal(b)
	}
	if !decimalPattern.MatchString(a.ValueString()) || !decimalPattern.MatchString(b.ValueString()) {
		return a.Equal(b)
	}
	x, xOK := new(big.Rat).SetString(a.ValueString())
	y, yOK := new(big.Rat).SetString(b.ValueString())
	return xOK && yOK && x.Cmp(y) == 0
}

// jsonValue is the JSON text the server returned, or null for none.
func jsonValue(raw json.RawMessage) jsontypes.Normalized {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return jsontypes.NewNormalizedNull()
	}
	return jsontypes.NewNormalizedValue(string(trimmed))
}

// sameJSON reports whether a and b hold the same JSON, or are both null.
func sameJSON(a, b jsontypes.Normalized) bool {
	if a.IsNull() || a.IsUnknown() || b.IsNull() || b.IsUnknown() {
		return a.Equal(b)
	}
	equal, diags := a.StringSemanticEquals(context.Background(), b)
	return equal && !diags.HasError()
}

// sameListing reports whether m and other agree on every listing attribute.
func (m *workflowModel) sameListing(other *workflowModel) bool {
	return m.IsListed.Equal(other.IsListed) &&
		m.ListedSlug.Equal(other.ListedSlug) &&
		sameDecimal(m.PriceUSDCPerCall, other.PriceUSDCPerCall) &&
		sameJSON(m.InputSchema, other.InputSchema)
}

// keepEquivalentText takes state's text for a planned value that means the same, so the plan
// shows no change for a reformatted definition, input schema or price.
func (m *workflowModel) keepEquivalentText(state *workflowModel) {
	if sameDefinition(m.Definition, state.Definition) {
		m.Definition = state.Definition
	}
	if sameDecimal(m.PriceUSDCPerCall, state.PriceUSDCPerCall) {
		m.PriceUSDCPerCall = state.PriceUSDCPerCall
	}
	if sameJSON(m.InputSchema, state.InputSchema) {
		m.InputSchema = state.InputSchema
	}
}

// Explanations shared by the plan checks and the errors KeeperHub returns for the same refusals.
const (
	listingNeedsSlug   = "A listed workflow needs a slug. Set listed_slug, or set is_listed = false."
	listingNeedsSchema = "A listed workflow needs an input schema. Set input_schema, for example to " +
		"jsonencode({ type = \"object\" }) for a workflow that takes no input."
	listedSlugFixed = "The slug of a listed workflow cannot change, since callers reach it by that slug. " +
		"To move it, set is_listed = false together with the new listed_slug and apply, which unlists it, " +
		"then set is_listed = true and apply again."
)

// checkListingPlan reports a listing change KeeperHub would refuse, so the plan fails instead of
// the apply. state is nil for a create. A plan that leaves the listing as it is is not checked.
func checkListingPlan(plan, state *workflowModel, diags *diag.Diagnostics) {
	if state != nil && plan.sameListing(state) {
		return
	}
	wasListed := state != nil && state.IsListed.ValueBool()
	staysListed := !plan.IsListed.IsUnknown() && plan.IsListed.ValueBool()
	if wasListed && staysListed && !state.ListedSlug.IsNull() &&
		!plan.ListedSlug.IsUnknown() && !plan.ListedSlug.Equal(state.ListedSlug) {
		diags.AddAttributeError(path.Root("listed_slug"), "Listed slug cannot change", listedSlugFixed)
	}
	if !staysListed {
		return
	}
	if plan.ListedSlug.IsNull() {
		diags.AddAttributeError(path.Root("listed_slug"), "Listing needs a slug", listingNeedsSlug)
	}
	// The server checks the schema only when a workflow becomes listed, so older listings without one stay editable.
	if !wasListed && plan.InputSchema.IsNull() {
		diags.AddAttributeError(path.Root("input_schema"), "Listing needs an input schema", listingNeedsSchema)
	}
}

// listingPatches are the PATCH bodies, in order, that give current the listing plan asks for.
// Attributes config leaves unset are never sent, so the app keeps control of them. Unlisting
// goes first and on its own, since KeeperHub refuses a slug change while the workflow is listed.
func listingPatches(config, plan, current *workflowModel) []keeperhub.WorkflowPatch {
	var change keeperhub.WorkflowPatch
	changed := false
	if !config.ListedSlug.IsNull() && !plan.ListedSlug.Equal(current.ListedSlug) {
		change.ListedSlug = keeperhub.Set(plan.ListedSlug.ValueString())
		changed = true
	}
	if !config.PriceUSDCPerCall.IsNull() && !sameDecimal(plan.PriceUSDCPerCall, current.PriceUSDCPerCall) {
		change.PriceUSDCPerCall = keeperhub.Set(plan.PriceUSDCPerCall.ValueString())
		changed = true
	}
	if !config.InputSchema.IsNull() && !sameJSON(plan.InputSchema, current.InputSchema) {
		change.InputSchema = json.RawMessage(plan.InputSchema.ValueString())
		changed = true
	}

	var patches []keeperhub.WorkflowPatch
	if !config.IsListed.IsNull() && !plan.IsListed.Equal(current.IsListed) {
		listed := plan.IsListed.ValueBool()
		if !listed {
			patches = append(patches, keeperhub.WorkflowPatch{IsListed: &listed})
		} else {
			change.IsListed = &listed
			changed = true
		}
	}
	if changed {
		patches = append(patches, change)
	}
	return patches
}

// addListingWriteError explains a refused listing PATCH, pointing at the attribute at fault.
// sentSlug is whether the PATCH set listed_slug.
func addListingWriteError(diags *diag.Diagnostics, summary string, err error, sentSlug bool) {
	var apiErr *keeperhub.APIError
	if !errors.As(err, &apiErr) {
		addAPIError(diags, summary, err, "")
		return
	}
	attribute := func(name, detail string) {
		diags.AddAttributeError(path.Root(name), summary, detail+"\n\n"+apiErr.Error())
	}
	message := strings.ToLower(apiErr.Message)
	switch {
	case apiErr.Code == "SLUG_REQUIRED":
		attribute("listed_slug", listingNeedsSlug)
	case apiErr.Code == "INPUT_SCHEMA_REQUIRED":
		attribute("input_schema", listingNeedsSchema)
	case strings.Contains(message, "cannot be changed after listing"):
		attribute("listed_slug", listedSlugFixed)
	case sentSlug && isSlugInUse(apiErr):
		attribute("listed_slug", "Another KeeperHub workflow uses this slug, or used it: KeeperHub never "+
			"frees a slug once a workflow was listed under it, even after that workflow is deleted. "+
			"Choose another listed_slug.")
	case sentSlug && strings.Contains(message, "reserved word"):
		attribute("listed_slug", "KeeperHub reserves this slug. Choose another listed_slug.")
	default:
		addAPIError(diags, summary, err, "The workflow does not exist on KeeperHub.")
	}
}

// isSlugInUse reports whether a refused PATCH says another workflow holds the slug. A 5xx is
// never read as one: the route answers a taken slug with a 400.
func isSlugInUse(e *keeperhub.APIError) bool {
	if e.Code == "SLUG_CONFLICT" {
		return true
	}
	message := strings.ToLower(e.Message)
	if e.StatusCode >= http.StatusInternalServerError || !strings.Contains(message, "slug") {
		return false
	}
	for _, hint := range []string{"in use", "taken", "duplicate", "unique", "exists"} {
		if strings.Contains(message, hint) {
			return true
		}
	}
	return false
}

// listedSlugValidator refuses an empty slug or one with whitespace; KeeperHub checks the rest when it saves it.
type listedSlugValidator struct{}

func (listedSlugValidator) Description(_ context.Context) string {
	return "value must not be empty or contain whitespace"
}

func (v listedSlugValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (listedSlugValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	slug := req.ConfigValue.ValueString()
	if slug == "" || strings.IndexFunc(slug, unicode.IsSpace) >= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid listed slug",
			fmt.Sprintf("%q is not a valid slug. Use a slug without whitespace, such as \"low-balance-alert\".", slug))
	}
}

// jsonObjectValidator refuses JSON that is not an object; an input schema is always one.
type jsonObjectValidator struct{}

func (jsonObjectValidator) Description(_ context.Context) string {
	return "value must be a JSON object"
}

func (v jsonObjectValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (jsonObjectValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Text that is not JSON at all is reported by the attribute's type.
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() || !json.Valid([]byte(req.ConfigValue.ValueString())) {
		return
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(req.ConfigValue.ValueString()), &object) != nil || object == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid input schema",
			"The input schema must be a JSON object, such as jsonencode({ type = \"object\" }).")
	}
}
