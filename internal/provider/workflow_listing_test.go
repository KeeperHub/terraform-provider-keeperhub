package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/keeperhub/keeperhub-go"
)

const testSlug = "low-balance"

// testInputSchema is spaced and ordered unlike the compact, reordered copy the server returns.
const testInputSchema = `{ "type": "object",  "properties": { "threshold": { "type": "number" } } }`

// listingHCL holds the listing arguments; an empty value leaves that argument out.
func listingHCL(listed, slug, price, schema string) string {
	var b strings.Builder
	if listed != "" {
		fmt.Fprintf(&b, "is_listed = %s\n", listed)
	}
	if slug != "" {
		fmt.Fprintf(&b, "  listed_slug = %q\n", slug)
	}
	if price != "" {
		fmt.Fprintf(&b, "  price_usdc_per_call = %q\n", price)
	}
	if schema != "" {
		fmt.Fprintf(&b, "  input_schema = <<-EOT\n%s\nEOT\n", schema)
	}
	return b.String()
}

func listedConfig(host, extra string) string {
	return workflowConfig(host, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), extra))
}

// liveListing fails unless the live workflow under testWorkflowKey has this listing.
func liveListing(srv *fakeServer, listed bool, slug, price string) tfresource.TestCheckFunc {
	return func(*terraform.State) error {
		live := srv.workflows.live(testWorkflowKey)
		if live == nil || live.IsListed != listed || deref(live.ListedSlug) != slug || deref(live.Price) != price {
			return fmt.Errorf("live workflow listed %t at %q for %q, want %t at %q for %q",
				live.IsListed, deref(live.ListedSlug), deref(live.Price), listed, slug, price)
		}
		return nil
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// listedAtTestSlug lists the workflow at testSlug with testInputSchema and price.
func listedAtTestSlug(price string) func(*fakeWorkflow) {
	return func(wf *fakeWorkflow) {
		wf.IsListed, wf.ListedSlug, wf.Price = true, new(testSlug), &price
		wf.InputSchema = fakeJSONB(json.RawMessage(testInputSchema))
	}
}

// writes lists the method of every PUT and PATCH the fake saw, in order.
func (f *fakeServer) writes() []string {
	var out []string
	for _, r := range f.recorded() {
		if r.Method == http.MethodPut || r.Method == http.MethodPatch {
			out = append(out, r.Method)
		}
	}
	return out
}

func expectWrites(srv *fakeServer, want ...string) tfresource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := srv.writes(); strings.Join(got, ",") != strings.Join(want, ",") {
			return fmt.Errorf("writes = %v, want %v", got, want)
		}
		return nil
	}
}

func emptyPlan() tfresource.ConfigPlanChecks {
	return tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
}

func TestWorkflowResourceListing(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	listed := listedConfig(srv.URL, listingHCL("true", testSlug, "0.05", testInputSchema))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: listed,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("is_listed"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("listed_slug"), knownvalue.StringExact(testSlug)),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("price_usdc_per_call"), knownvalue.StringExact("0.05")),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("input_schema"), knownvalue.StringExact(testInputSchema+"\n")),
				},
				// The create PUT ignores the listing, so a PATCH sends it.
				Check: tfresource.ComposeAggregateTestCheckFunc(liveListing(srv, true, testSlug, "0.05"), expectWrites(srv, "PUT", "PATCH")),
			},
			{Config: listed, ConfigPlanChecks: emptyPlan()},
			{
				// The same price written with another digit is no change.
				PreConfig:        func() { srv.workflows.mutate(t, func(wf *fakeWorkflow) { wf.Price = new("0.050") }) },
				Config:           listed,
				ConfigPlanChecks: emptyPlan(),
			},
			{
				Config: listedConfig(srv.URL, listingHCL("true", testSlug, "0.10", testInputSchema)),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
				// A listing change alone does not send the definition.
				Check: tfresource.ComposeAggregateTestCheckFunc(liveListing(srv, true, testSlug, "0.10"), expectWrites(srv, "PUT", "PATCH", "PATCH")),
			},
			{
				// Removing the arguments hands the listing back to the app without a write.
				Config:           listedConfig(srv.URL, ""),
				ConfigPlanChecks: emptyPlan(),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("is_listed"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("price_usdc_per_call"), knownvalue.StringExact("0.10")),
				},
			},
			{
				// The app then owns it: an unlisting and a new price in the app are no drift.
				PreConfig: func() {
					srv.workflows.mutate(t, func(wf *fakeWorkflow) { wf.IsListed, wf.Price = false, new("0.20") })
				},
				Config:           listedConfig(srv.URL, ""),
				ConfigPlanChecks: emptyPlan(),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("is_listed"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("price_usdc_per_call"), knownvalue.StringExact("0.20")),
				},
			},
			{
				// A definition change sends the listing the workflow has, untouched.
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", definitionWith("2", "<", "web3/check-balance"), "")),
				Check:  tfresource.ComposeAggregateTestCheckFunc(liveListing(srv, false, testSlug, "0.20"), expectWrites(srv, "PUT", "PATCH", "PATCH", "PUT")),
			},
		},
	})
}

// With the listing set, a change in the app is drift that the next apply puts back.
func TestWorkflowResourceListingDrift(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	listed := listedConfig(srv.URL, listingHCL("true", testSlug, "0.05", testInputSchema))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: listed},
			{
				PreConfig: func() { srv.workflows.mutate(t, func(wf *fakeWorkflow) { wf.IsListed = false }) },
				Config:    listed,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("is_listed"), knownvalue.Bool(true)),
					},
				},
				Check: liveListing(srv, true, testSlug, "0.05"),
			},
		},
	})
}

func TestWorkflowResourceImportListed(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string]string{
		"listing configured": listingHCL("true", testSlug, "0.050", testInputSchema),
		"listing unset":      "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
			srv.workflows.mutate(t, listedAtTestSlug("0.05"))

			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []tfresource.TestStep{
					{
						Config: workflowConfig(srv.URL, fmt.Sprintf(`
import {
  to = keeperhub_workflow.test
  id = %q
}
`, testWorkflowKey)+workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), extra)),
						ConfigPlanChecks: tfresource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionNoop)},
						},
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("is_listed"), knownvalue.Bool(true)),
							statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("listed_slug"), knownvalue.StringExact(testSlug)),
						},
						Check: expectWrites(srv),
					},
				},
			})
		})
	}
}

func TestWorkflowResourceListingWithoutSchema(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config:      listedConfig(srv.URL, listingHCL("true", testSlug, "", "")),
				ExpectError: regexp.MustCompile(`(?s)Listing needs an input schema.*jsonencode`),
			},
			{
				Config:      listedConfig(srv.URL, listingHCL("true", "", "", testInputSchema)),
				ExpectError: regexp.MustCompile(`(?s)Listing needs a slug`),
			},
			{Config: listedConfig(srv.URL, "")},
			{
				Config:      listedConfig(srv.URL, listingHCL("true", testSlug, "", "")),
				ExpectError: regexp.MustCompile(`(?s)Listing needs an input schema`),
			},
		},
	})
	if got := srv.writes(); len(got) != 1 {
		t.Fatalf("writes = %v, want only the create's PUT", got)
	}
}

func TestWorkflowResourceListedSlugChange(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	listedAt := func(listed, slug string) string {
		return listedConfig(srv.URL, listingHCL(listed, slug, "", testInputSchema))
	}

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: listedAt("true", testSlug)},
			{
				Config:      listedAt("true", "low-balance-v2"),
				ExpectError: regexp.MustCompile(`(?s)Listed slug cannot change.*set is_listed = false together with the\s+new listed_slug`),
			},
			{
				// Unlisting and the new slug in one apply: the unlist goes first.
				Config: listedAt("false", "low-balance-v2"),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					liveListing(srv, false, "low-balance-v2", ""),
					func(*terraform.State) error {
						patches := srv.workflows.patches()
						last := patches[len(patches)-2:]
						if string(last[0]["isListed"]) != "false" || len(last[0]) != 1 || string(last[1]["listedSlug"]) != `"low-balance-v2"` {
							return fmt.Errorf("patches = %v, want the unlist on its own, then the slug", last)
						}
						return nil
					},
				),
			},
			{Config: listedAt("true", "low-balance-v2"), Check: liveListing(srv, true, "low-balance-v2", "")},
		},
	})
}

func TestWorkflowResourceListingInvalidArguments(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	cases := map[string]struct{ extra, want string }{
		"slug empty":      {`listed_slug = ""`, `Invalid listed slug`},
		"slug space":      {`listed_slug = "low balance"`, `Invalid listed slug`},
		"slug tab":        {`listed_slug = "\tlow-balance"`, `Invalid listed slug`},
		"price sign":      {`price_usdc_per_call = "-1"`, `Invalid decimal`},
		"price exponent":  {`price_usdc_per_call = "1e2"`, `Invalid decimal`},
		"price comma":     {`price_usdc_per_call = "0,05"`, `Invalid decimal`},
		"schema array":    {`input_schema = "[]"`, `must be a JSON object`},
		"schema not json": {`input_schema = "{type"`, `Invalid JSON String Value`},
	}
	steps := make([]tfresource.TestStep, 0, len(cases))
	for _, tc := range cases {
		steps = append(steps, tfresource.TestStep{
			Config:      listedConfig(srv.URL, tc.extra),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(tc.want),
		})
	}
	tfresource.UnitTest(t, tfresource.TestCase{ProtoV6ProviderFactories: factories(testProvider(emptyEnv)), Steps: steps})
}

func TestWorkflowDataSourceListing(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	srv.workflows.mutate(t, listedAtTestSlug("0.05"))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, fmt.Sprintf(`
data "keeperhub_workflow" "test" {
  key = %q
}
`, testWorkflowKey)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.keeperhub_workflow.test", tfjsonpath.New("is_listed"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue("data.keeperhub_workflow.test", tfjsonpath.New("listed_slug"), knownvalue.StringExact(testSlug)),
					statecheck.ExpectKnownValue("data.keeperhub_workflow.test", tfjsonpath.New("price_usdc_per_call"), knownvalue.StringExact("0.05")),
					statecheck.ExpectKnownValue("data.keeperhub_workflow.test", tfjsonpath.New("input_schema"),
						knownvalue.StringExact(`{"properties":{"threshold":{"type":"number"}},"type":"object"}`)),
				},
			},
		},
	})
}

// listedPlan is model listed at testSlug, as a configuration that sets every listing argument plans it.
func listedPlan(model workflowResourceModel) workflowResourceModel {
	model.IsListed = types.BoolValue(true)
	model.ListedSlug = types.StringValue(testSlug)
	model.PriceUSDCPerCall = newDecimalPointerValue(new("0.05"))
	model.InputSchema = jsontypes.NewNormalizedValue(testInputSchema)
	return model
}

// When the definition and the listing both change, the PUT goes first and the PATCH carries the
// ETag the PUT returned. A refused PATCH leaves the saved definition in state.
func TestWorkflowUpdatePutThenRefusedListing(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, "acme/other", "Other", baseDefinition())
	srv.workflows.mutateKey(t, "acme/other", listedAtTestSlug("0"))
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	h := newHarness(t, srv)
	prior := h.stored(testWorkflowKey)

	changed := definitionWith("2", "<", "web3/check-balance")
	planned := listedPlan(prior)
	planned.Definition = newDefinitionValue(changed)
	diags, after := h.update(planned, prior)
	errs := diags.Errors()
	if len(errs) != 1 || !attachedTo(errs[0], path.Root("listed_slug")) || !strings.Contains(errs[0].Detail(), "already uses this slug") {
		t.Fatalf("errors = %q, want the slug conflict on listed_slug", errorDetails(diags))
	}
	if got := srv.writes(); strings.Join(got, ",") != "PUT,PATCH" {
		t.Fatalf("writes = %v, want the PUT, then the PATCH", got)
	}
	live := h.stored(testWorkflowKey)
	if !sameDefinition(after.Definition, newDefinitionValue(changed)) || !after.ETag.Equal(live.ETag) || after.IsListed.ValueBool() {
		t.Fatalf("state = etag %s listed %s, want the saved definition, etag %s and the listing as it is", after.ETag, after.IsListed, live.ETag)
	}

	planned.ListedSlug = types.StringValue("low-balance-v2")
	diags, after = h.update(planned, after)
	if diags.HasError() {
		t.Fatalf("the retry failed: %s", errorDetails(diags))
	}
	if got := srv.writes(); strings.Join(got, ",") != "PUT,PATCH,PATCH" {
		t.Fatalf("writes = %v, want only the listing PATCH on the retry", got)
	}
	if !after.IsListed.ValueBool() || after.ListedSlug.ValueString() != "low-balance-v2" {
		t.Fatalf("state = listed %s at %s, want listed at low-balance-v2", after.IsListed, after.ListedSlug)
	}
}

// The server's refusals reach the attribute at fault even when the plan could not check them.
func TestWorkflowUpdateListingRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change    func(m *workflowResourceModel)
		attribute string
		want      string
	}{
		"no schema": {
			change:    func(m *workflowResourceModel) { m.InputSchema = jsontypes.NewNormalizedNull() },
			attribute: "input_schema", want: "needs an input schema",
		},
		"no slug": {
			change:    func(m *workflowResourceModel) { m.ListedSlug = types.StringNull() },
			attribute: "listed_slug", want: "needs a slug",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
			h := newHarness(t, srv)
			prior := h.stored(testWorkflowKey)
			planned := listedPlan(prior)
			tc.change(&planned)

			diags, _ := h.update(planned, prior)
			errs := diags.Errors()
			if len(errs) != 1 || !attachedTo(errs[0], path.Root(tc.attribute)) || !strings.Contains(errs[0].Detail(), tc.want) {
				t.Fatalf("errors = %q, want %q on %s", errorDetails(diags), tc.want, tc.attribute)
			}
		})
	}

	t.Run("slug change while listed", func(t *testing.T) {
		t.Parallel()
		srv := newFakeServer(t)
		srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
		srv.workflows.mutate(t, listedAtTestSlug("0.05"))
		h := newHarness(t, srv)
		prior := h.stored(testWorkflowKey)
		planned := prior
		planned.ListedSlug = types.StringValue("low-balance-v2")

		if resp := h.modifyPlan(planned, &prior); !strings.Contains(errorDetails(resp.Diagnostics), "Listed slug cannot change") {
			t.Fatalf("plan errors = %q, want the fixed slug", errorDetails(resp.Diagnostics))
		}
		diags, _ := h.update(planned, prior)
		errs := diags.Errors()
		if len(errs) != 1 || !attachedTo(errs[0], path.Root("listed_slug")) || !strings.Contains(errs[0].Detail(), "set is_listed = false") {
			t.Fatalf("errors = %q, want the fixed slug on listed_slug", errorDetails(diags))
		}
	})
}

// create runs Create for model and returns the diagnostics and the state the framework would keep.
func (h *harness) create(model workflowResourceModel) (diag.Diagnostics, workflowResourceModel) {
	h.t.Helper()
	ctx := context.Background()
	raw := h.raw(&model)
	req := resource.CreateRequest{
		Plan:   tfsdk.Plan{Schema: h.schema.Schema, Raw: raw},
		Config: tfsdk.Config{Schema: h.schema.Schema, Raw: raw},
	}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: h.schema.Schema, Raw: h.raw(nil)}}
	h.r.Create(ctx, req, &resp)
	var after workflowResourceModel
	if !resp.State.Raw.IsNull() {
		if diags := resp.State.Get(ctx, &after); diags.HasError() {
			h.t.Fatalf("reading the new state: %v", diags)
		}
	}
	return resp.Diagnostics, after
}

// A refused listing after the create keeps the created workflow in state.
func TestWorkflowCreateThenRefusedListing(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, "acme/other", "Other", baseDefinition())
	srv.workflows.mutateKey(t, "acme/other", listedAtTestSlug("0"))
	h := newHarness(t, srv)

	diags, after := h.create(listedPlan(plannedWorkflow(baseDefinition())))
	if !strings.Contains(errorDetails(diags), "already uses this slug") {
		t.Fatalf("errors = %q, want the slug conflict", errorDetails(diags))
	}
	live := srv.workflows.live(testWorkflowKey)
	if live == nil || after.ID.ValueString() != live.ID || after.IsListed.ValueBool() {
		t.Fatalf("state = %s listed %s, want the created workflow %+v, unlisted", after.ID, after.IsListed, live)
	}
}

func TestListingPatches(t *testing.T) {
	t.Parallel()
	current := plannedWorkflow(baseDefinition())
	current.IsListed = types.BoolValue(true)
	current.ListedSlug = types.StringValue(testSlug)
	current.PriceUSDCPerCall = newDecimalPointerValue(new("0.05"))
	current.InputSchema = jsontypes.NewNormalizedValue(`{"type":"object"}`)

	encode := func(patches []keeperhub.WorkflowPatch) string {
		var parts []string
		for _, p := range patches {
			b, _ := json.Marshal(p)
			parts = append(parts, string(b))
		}
		return strings.Join(parts, " ")
	}
	cases := map[string]struct {
		change func(m *workflowResourceModel)
		want   string
	}{
		"nothing":     {func(*workflowResourceModel) {}, ""},
		"same price":  {func(m *workflowResourceModel) { m.PriceUSDCPerCall = newDecimalPointerValue(new("0.050")) }, ""},
		"same schema": {func(m *workflowResourceModel) { m.InputSchema = jsontypes.NewNormalizedValue(`{ "type": "object" }`) }, ""},
		"price":       {func(m *workflowResourceModel) { m.PriceUSDCPerCall = newDecimalPointerValue(new("1")) }, `{"priceUsdcPerCall":"1"}`},
		"schema":      {func(m *workflowResourceModel) { m.InputSchema = jsontypes.NewNormalizedValue(`{}`) }, `{"inputSchema":{}}`},
		"unlist":      {func(m *workflowResourceModel) { m.IsListed = types.BoolValue(false) }, `{"isListed":false}`},
		"unlist then rename": {func(m *workflowResourceModel) {
			m.IsListed, m.ListedSlug = types.BoolValue(false), types.StringValue("x")
		}, `{"isListed":false} {"listedSlug":"x"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := current
			tc.change(&plan)
			if got := encode(listingPatches(&plan.workflowModel, &plan.workflowModel, &current.workflowModel)); got != tc.want {
				t.Fatalf("patches = %s, want %s", got, tc.want)
			}
		})
	}

	t.Run("list with everything", func(t *testing.T) {
		t.Parallel()
		unlisted := plannedWorkflow(baseDefinition())
		unlisted.IsListed = types.BoolValue(false)
		plan := listedPlan(unlisted)
		want := `{"isListed":true,"listedSlug":"low-balance","priceUsdcPerCall":"0.05",` +
			`"inputSchema":{"type":"object","properties":{"threshold":{"type":"number"}}}}`
		if got := encode(listingPatches(&plan.workflowModel, &plan.workflowModel, &unlisted.workflowModel)); got != want {
			t.Fatalf("patches = %s, want %s", got, want)
		}
	})

	t.Run("unset arguments are never sent", func(t *testing.T) {
		t.Parallel()
		plan := current
		plan.IsListed, plan.ListedSlug = types.BoolValue(false), types.StringValue("x")
		plan.PriceUSDCPerCall = newDecimalPointerValue(new("9"))
		plan.InputSchema = jsontypes.NewNormalizedValue(`{}`)
		var config workflowResourceModel
		if got := listingPatches(&config.workflowModel, &plan.workflowModel, &current.workflowModel); len(got) != 0 {
			t.Fatalf("patches = %s, want none", encode(got))
		}
	})
}

func TestAddListingWriteError(t *testing.T) {
	t.Parallel()
	apiError := func(status int, body string) error {
		return keeperhub.NewAPIError(&http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))})
	}
	cases := map[string]struct {
		err       error
		sentSlug  bool
		attribute string
		want      string
	}{
		"slug required":  {apiError(422, `{"error":"SLUG_REQUIRED","message":"Listed workflows must have a slug."}`), false, "listed_slug", "needs a slug"},
		"schema missing": {apiError(422, `{"error":"INPUT_SCHEMA_REQUIRED","message":"x"}`), false, "input_schema", "needs an input schema"},
		"slug fixed":     {apiError(400, `{"error":"This slug cannot be changed after listing."}`), true, "listed_slug", "cannot change"},
		"slug taken 400": {apiError(400, `{"error":"This slug is already in use. Choose a different slug."}`), true, "listed_slug", "already uses this slug"},
		"slug taken 409": {apiError(409, `{"error":"SLUG_CONFLICT","message":"slug taken"}`), true, "listed_slug", "already uses this slug"},
		"duplicate 500":  {apiError(500, `{"error":"duplicate key value violates unique constraint \"idx_workflows_listed_slug\""}`), true, "", "KeeperHub returned an error"},
		"500 with slug":  {apiError(500, `{"error":"Failed query: update workflows"}`), true, "", "KeeperHub returned an error"},
		"500 no slug":    {apiError(500, `{"error":"Failed query: update workflows"}`), false, "", "KeeperHub returned an error"},
		"reserved slug":  {apiError(400, `{"error":"\"admin\" is a reserved word and cannot be used."}`), true, "listed_slug", "reserves this slug"},
		"wallet step":    {apiError(422, `{"error":"invalid","message":"sends from the wallet"}`), true, "", "sends from the wallet"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var diags diag.Diagnostics
			addListingWriteError(&diags, "Unable to update", tc.err, tc.sentSlug)
			errs := diags.Errors()
			if len(errs) != 1 || !strings.Contains(errs[0].Detail(), tc.want) {
				t.Fatalf("errors = %q, want %q", errorDetails(diags), tc.want)
			}
			if tc.attribute != "" && !attachedTo(errs[0], path.Root(tc.attribute)) {
				t.Fatalf("error not on %s: %q", tc.attribute, errorDetails(diags))
			}
			if tc.attribute == "" {
				if _, ok := errs[0].(diag.DiagnosticWithPath); ok {
					t.Fatalf("error is on an attribute: %q", errorDetails(diags))
				}
			}
		})
	}
}

func TestSameDecimal(t *testing.T) {
	t.Parallel()
	d := func(s string) decimalValue { return newDecimalPointerValue(&s) }
	null := newDecimalPointerValue(nil)
	cases := []struct {
		a, b decimalValue
		want bool
	}{
		{d("0.05"), d("0.050"), true},
		{d("0"), d("0.00"), true},
		{d("10"), d("10.0"), true},
		{d("0.05"), d("0.5"), false},
		{d("1"), null, false},
		{null, null, true},
		{d("1e1"), d("10"), false},
	}
	for _, tc := range cases {
		if got := sameDecimal(tc.a, tc.b); got != tc.want {
			t.Errorf("sameDecimal(%s, %s) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestKeepWhenUnsetString(t *testing.T) {
	t.Parallel()
	unknown, null, slug := types.StringUnknown(), types.StringNull(), types.StringValue(testSlug)
	cases := map[string]struct {
		config, state, plan, want types.String
	}{
		"unset on create":       {config: null, state: null, plan: unknown, want: null},
		"unset keeps state":     {config: null, state: slug, plan: unknown, want: slug},
		"set wins over state":   {config: types.StringValue("x"), state: slug, plan: types.StringValue("x"), want: types.StringValue("x")},
		"unknown stays unknown": {config: unknown, state: slug, plan: unknown, want: unknown},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := planmodifier.StringRequest{ConfigValue: tc.config, StateValue: tc.state, PlanValue: tc.plan}
			resp := planmodifier.StringResponse{PlanValue: tc.plan}
			keepWhenUnset{}.PlanModifyString(context.Background(), req, &resp)
			if !resp.PlanValue.Equal(tc.want) {
				t.Fatalf("plan = %s, want %s", resp.PlanValue, tc.want)
			}
		})
	}
}

// A workflow listed before the server required a slug plans without error while nothing changes.
func TestWorkflowModifyPlanLegacyListing(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	srv.workflows.mutate(t, func(wf *fakeWorkflow) { wf.IsListed = true })
	h := newHarness(t, srv)
	prior := h.stored(testWorkflowKey)

	if resp := h.modifyPlan(prior, &prior); resp.Diagnostics.HasError() {
		t.Fatalf("an unchanged plan failed: %s", errorDetails(resp.Diagnostics))
	}
}

// The slug format beyond whitespace is the server's to decide.
func TestListedSlugValidator(t *testing.T) {
	t.Parallel()
	for slug, valid := range map[string]bool{
		"low-balance": true, "Low_Balance-": true, "a": true,
		"": false, "low balance": false, " low": false, "low\n": false,
	} {
		req := validator.StringRequest{Path: path.Root("listed_slug"), ConfigValue: types.StringValue(slug)}
		var resp validator.StringResponse
		listedSlugValidator{}.ValidateString(context.Background(), req, &resp)
		if resp.Diagnostics.HasError() == valid {
			t.Errorf("slug %q: errors = %q, want valid %t", slug, errorDetails(resp.Diagnostics), valid)
		}
	}
}
