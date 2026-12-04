package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/keeperhub/keeperhub-go"
)

var (
	_ resource.Resource                = (*workflowResource)(nil)
	_ resource.ResourceWithConfigure   = (*workflowResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*workflowResource)(nil)
	_ resource.ResourceWithImportState = (*workflowResource)(nil)
)

type workflowResource struct {
	data *providerData
}

type workflowResourceModel struct {
	workflowModel

	PurgeHistoryOnDestroy types.Bool `tfsdk:"purge_history_on_destroy"`
}

// NewWorkflowResource returns the keeperhub_workflow resource.
func NewWorkflowResource() resource.Resource {
	return &workflowResource{}
}

func (r *workflowResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workflow"
}

func (r *workflowResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keepState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "Manages a KeeperHub workflow, identified by its key.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   descWorkflowID,
				Computed:      true,
				PlanModifiers: keepState,
			},
			"key": schema.StringAttribute{
				Description: descWorkflowKey + " Changing it renames the workflow in place.",
				Required:    true,
				Validators:  []validator.String{workflowKeyValidator{}},
			},
			"name": schema.StringAttribute{
				Description: descWorkflowName,
				Required:    true,
				Validators:  []validator.String{nonEmptyString{}},
			},
			"description": schema.StringAttribute{
				Description: descWorkflowDescription,
				Optional:    true,
			},
			"enabled": schema.BoolAttribute{
				Description: descWorkflowEnabled + " Leave it unset to let the app control it: Terraform " +
					"then keeps the value the workflow has, and a new workflow starts disabled.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{keepWhenUnset{}},
			},
			"project_id": schema.StringAttribute{
				Description: descWorkflowProjectID + " Leave it unset for no project.",
				Optional:    true,
				Validators:  []validator.String{nonEmptyString{}},
			},
			"tag_id": schema.StringAttribute{
				Description: descWorkflowTagID + " Leave it unset for no tag.",
				Optional:    true,
				Validators:  []validator.String{nonEmptyString{}},
			},
			"definition": schema.StringAttribute{
				Description: descWorkflowDefinition + " Other top-level fields are ignored, and node " +
					"positions, `data.status` and other editor-only keys never cause a difference. An editor " +
					"export works as is for a workflow without connections. The export leaves out the " +
					"connection a node uses, so set `integrationId` in that node's configuration, for example " +
					"from the `keeperhub_integration` data source, or start from the stored definition " +
					"through the `keeperhub_workflow` data source. Credentials never belong here.",
				Required:   true,
				CustomType: definitionType{},
			},
			"is_listed": schema.BoolAttribute{
				Description: descWorkflowIsListed + " Listing needs `listed_slug` and `input_schema`, and an API " +
					"key cannot list a workflow with a step that sends from the organization's wallet. Leave it " +
					"unset to let the app control it: Terraform then keeps the value the workflow has, and a new " +
					"workflow starts unlisted.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{keepWhenUnset{}},
			},
			"listed_slug": schema.StringAttribute{
				Description: descWorkflowListedSlug + " KeeperHub checks it when it is saved, and refuses a " +
					"reserved word or a slug another workflow uses. To move a listed workflow to another slug, set " +
					"`is_listed = false` with the new slug and apply, then list it again. Leave it unset to keep " +
					"the workflow's slug.",
				Optional:      true,
				Computed:      true,
				Validators:    []validator.String{listedSlugValidator{}},
				PlanModifiers: []planmodifier.String{keepWhenUnset{}},
			},
			"price_usdc_per_call": schema.StringAttribute{
				Description: descWorkflowPrice + " A string keeps every digit, and `\"0.05\"` and `\"0.050\"` are " +
					"the same price. Leave it unset to keep the workflow's price.",
				Optional:      true,
				Computed:      true,
				CustomType:    decimalType{},
				PlanModifiers: []planmodifier.String{keepWhenUnset{}},
			},
			"input_schema": schema.StringAttribute{
				Description: descWorkflowInputSchema + " Use `jsonencode({ type = \"object\" })` for a workflow " +
					"that takes no input. Key order and whitespace never cause a difference. Leave it unset to " +
					"keep the workflow's schema.",
				Optional:      true,
				Computed:      true,
				CustomType:    jsontypes.NormalizedType{},
				Validators:    []validator.String{jsonObjectValidator{}},
				PlanModifiers: []planmodifier.String{keepWhenUnset{}},
			},
			"purge_history_on_destroy": schema.BoolAttribute{
				Description: "Whether destroying the workflow also deletes its run history. " +
					"Defaults to false, which keeps the history.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
			},
			"etag": schema.StringAttribute{
				Description: descWorkflowETag + " Sent as If-Match with every write, so a change made " +
					"outside Terraform is never overwritten.",
				Computed: true,
			},
			"content_hash": schema.StringAttribute{
				Description: descWorkflowContentHash,
				Computed:    true,
			},
			"workflow_type": schema.StringAttribute{
				Description: descWorkflowType,
				Computed:    true,
			},
			"created_at": schema.StringAttribute{
				Description:   descWorkflowCreatedAt,
				Computed:      true,
				PlanModifiers: keepState,
			},
			"updated_at": schema.StringAttribute{
				Description: descWorkflowUpdatedAt,
				Computed:    true,
			},
			"disabled_reason": schema.StringAttribute{
				Description: descWorkflowDisabledReason,
				Computed:    true,
			},
		},
	}
}

func (r *workflowResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan keeps a definition, price or input schema that means the same as the stored one,
// leaves server-owned attributes alone when nothing the server holds changes, checks the listing
// and asks the server about the definition.
func (r *workflowResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}

	var plan workflowResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Issues only block plans that send the definition; the rest are reported as warnings.
	writes := true
	if req.State.Raw.IsNull() {
		checkListingPlan(&plan.workflowModel, nil, &resp.Diagnostics)
	} else {
		var state workflowResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		plan.keepEquivalentText(&state.workflowModel)
		writes = !plan.samePutState(&state.workflowModel)
		if plan.sameDesiredState(&state.workflowModel) {
			plan.copyServerFields(&state.workflowModel)
		}
		checkListingPlan(&plan.workflowModel, &state.workflowModel, &resp.Diagnostics)
		resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
	}

	if plan.Definition.IsUnknown() || r.data == nil {
		return
	}
	r.checkDefinition(ctx, &plan, writes, resp)
}

// checkDefinition reports what a save of the planned definition would refuse or warn about. When
// the plan does not write the workflow, refusals are warnings, since nothing is sent.
func (r *workflowResource) checkDefinition(ctx context.Context, plan *workflowResourceModel, writes bool, resp *resource.ModifyPlanResponse) {
	if !r.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}
	def, err := parseDefinition(plan.Definition.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid workflow definition", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	in := keeperhub.CanonicalizeInput{Nodes: def.Nodes, Edges: def.Edges}
	if !plan.Enabled.IsUnknown() {
		in.Enabled = plan.Enabled.ValueBoolPointer()
	}
	if !plan.Key.IsUnknown() {
		in.Key = plan.Key.ValueStringPointer()
	}
	result, err := r.data.Client.CanonicalizeWorkflow(ctx, in)
	if isForbidden(err) {
		resp.Diagnostics.AddAttributeWarning(path.Root("definition"), "Workflow definition not checked",
			"The definition check got HTTP 403: the API key may only read, or an access proxy in "+
				"front of the host refused the request (check headers or the Cloudflare Access settings). "+
				"The definition is checked on apply.")
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to check the workflow definition", err,
			"KeeperHub has no definition check endpoint here. Check that host points at a KeeperHub server.")
		return
	}

	refuse := func(detail string) {
		if writes {
			resp.Diagnostics.AddAttributeError(path.Root("definition"),
				"KeeperHub would not save this workflow definition", detail)
			return
		}
		resp.Diagnostics.AddAttributeWarning(path.Root("definition"),
			"Workflow no longer passes KeeperHub's checks",
			"This workflow no longer passes the server's checks; the next change to it will fail: "+detail)
	}
	for _, issue := range result.Issues {
		refuse(describeDefinitionIssue(issue))
	}
	if !result.Valid && len(result.Issues) == 0 {
		refuse("The server reported the definition as invalid without naming an issue.")
	}
	// An empty definition is checked against default nodes that a PUT by key does not store.
	if result.Valid && !isEmptyJSONArray(def.Nodes) {
		if detail := describeCompletion(def, result.Canonical); detail != "" {
			refuse(detail)
		}
	}
	for _, warning := range result.Warnings {
		// PUT by key stores an empty definition as sent, so the default nodes never appear.
		if warning.Code == warningDefaultNodes {
			continue
		}
		resp.Diagnostics.AddAttributeWarning(path.Root("definition"),
			"Workflow definition warning", describeDefinitionWarning(warning))
	}
}

func (r *workflowResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan, config workflowResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || !r.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}
	in, err := plan.input()
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid workflow definition", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	key := plan.Key.ValueString()
	result, err := r.data.Client.PutWorkflowByKey(ctx, key, in, keeperhub.WithIfNoneMatch("*"))
	if keeperhub.IsPreconditionFailed(err) {
		resp.Diagnostics.AddAttributeError(path.Root("key"), "Workflow key already in use", fmt.Sprintf(
			"A KeeperHub workflow already holds the key %q, and Terraform does not take over an "+
				"existing workflow on create. To manage it with Terraform, import it:\n\n"+
				"  terraform import keeperhub_workflow.<name> %s\n\n"+
				"or add an import block:\n\n"+
				"  import {\n    to = keeperhub_workflow.<name>\n    id = %q\n  }\n\n"+
				"If an earlier apply was interrupted after it created this workflow, importing it is safe.",
			key, key, key))
		return
	}
	if err != nil {
		addWorkflowWriteError(&resp.Diagnostics, "Unable to create the KeeperHub workflow", err)
		return
	}
	tflog.Debug(ctx, "Created KeeperHub workflow", map[string]any{"workflow_id": result.Meta.ID})
	addPutWarnings(&resp.Diagnostics, result.Warnings)

	// PUT by key ignores the listing, so a configured one is sent with a PATCH after it.
	created := plan
	created.setFromServer(&result.Workflow, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	patches := listingPatches(&config.workflowModel, &plan.workflowModel, &created.workflowModel)
	if len(patches) > 0 {
		// Recorded first, so a refused listing leaves the created workflow in state.
		resp.Diagnostics.Append(resp.State.Set(ctx, &created)...)
		listed, ok := r.patchListing(ctx, result.Meta.ID, result.Meta.ETag, patches, "Unable to list the KeeperHub workflow", &resp.Diagnostics)
		if listed != nil {
			created.setFromServer(listed, &resp.Diagnostics)
		}
		if !ok || resp.Diagnostics.HasError() {
			if listed != nil {
				resp.Diagnostics.Append(resp.State.Set(ctx, &created)...)
			}
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &created)...)
}

// patchListing sends patches in order, each with the ETag the one before returned. It returns
// the workflow after the last PATCH that went through, or nil, and whether all of them did.
func (r *workflowResource) patchListing(ctx context.Context, id, etag string, patches []keeperhub.WorkflowPatch, summary string, diags *diag.Diagnostics) (*keeperhub.Workflow, bool) {
	var last *keeperhub.Workflow
	for _, patch := range patches {
		updated, err := r.data.Client.UpdateWorkflow(ctx, id, patch, keeperhub.WithIfMatch(etag))
		if keeperhub.IsPreconditionFailed(err) {
			addWorkflowConflictError(diags, summary)
			return last, false
		}
		if err != nil {
			addListingWriteError(diags, summary, err, !patch.ListedSlug.IsZero())
			return last, false
		}
		last, etag = updated, updated.Meta.ETag
	}
	return last, true
}

func (r *workflowResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state workflowResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	w, err := r.data.Client.GetWorkflow(ctx, state.ID.ValueString())
	if keeperhub.IsNotFound(err) || (err == nil && w.Meta.DeletedAt != nil) {
		tflog.Info(ctx, "KeeperHub workflow is gone, removing it from state", map[string]any{"workflow_id": state.ID.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read the KeeperHub workflow", err, "")
		return
	}

	prior := state.Description
	state.setFromServer(w, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	state.unsetEmptyDescription(prior)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *workflowResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan, state, config workflowResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only Terraform-side settings, such as purge_history_on_destroy, changed.
	if plan.sameDesiredState(&state.workflowModel) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	if !r.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	const summary = "Unable to update the KeeperHub workflow"
	id, etag := state.ID.ValueString(), state.ETag.ValueString()
	// next becomes the new state as each write lands; current is what the server holds.
	next, current := plan, &state.workflowModel
	if !plan.samePutState(&state.workflowModel) {
		written, ok := r.putDefinition(ctx, &plan, &state, summary, resp)
		if !ok {
			return
		}
		next.setFromServer(written, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		// Recorded now, so a refused listing below leaves the saved definition in state.
		resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
		after := next
		current, etag = &after.workflowModel, written.Meta.ETag
	}

	if patches := listingPatches(&config.workflowModel, &plan.workflowModel, current); len(patches) > 0 {
		listed, ok := r.patchListing(ctx, id, etag, patches, summary, &resp.Diagnostics)
		if listed != nil {
			next.setFromServer(listed, &resp.Diagnostics)
		}
		if !ok || resp.Diagnostics.HasError() {
			if listed != nil {
				resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
			}
			return
		}
	}
	tflog.Debug(ctx, "Updated KeeperHub workflow", map[string]any{"workflow_id": id})
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

// putDefinition renames the workflow when the key changed, then replaces it by key with
// everything PUT sends, and returns the workflow the server then holds.
func (r *workflowResource) putDefinition(ctx context.Context, plan, state *workflowResourceModel, summary string, resp *resource.UpdateResponse) (*keeperhub.Workflow, bool) {
	in, err := plan.input()
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid workflow definition", err.Error())
		return nil, false
	}
	id, key, etag := state.ID.ValueString(), plan.Key.ValueString(), state.ETag.ValueString()
	if !plan.Key.Equal(state.Key) {
		renamed, err := r.data.Client.UpdateWorkflow(ctx, id, keeperhub.WorkflowPatch{Key: keeperhub.Set(key)}, keeperhub.WithIfMatch(etag))
		if keeperhub.IsPreconditionFailed(err) {
			addWorkflowConflictError(&resp.Diagnostics, summary)
			return nil, false
		}
		if err != nil {
			addWorkflowWriteError(&resp.Diagnostics, summary, err)
			return nil, false
		}
		etag = renamed.Meta.ETag
		// Record the rename so state stays true if the PUT below fails.
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("key"), plan.Key)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("etag"), types.StringValue(etag))...)
	}

	result, err := r.data.Client.PutWorkflowByKey(ctx, key, in, keeperhub.WithIfMatch(etag))
	switch {
	case keeperhub.IsPreconditionFailed(err):
		// A retried PUT whose first attempt went through also fails its If-Match.
		latest, getErr := r.data.Client.GetWorkflow(ctx, id)
		if getErr != nil || !workflowMatches(latest, key, in) {
			addWorkflowConflictError(&resp.Diagnostics, summary)
			return nil, false
		}
		return latest, true
	case err != nil:
		addWorkflowWriteError(&resp.Diagnostics, summary, err)
		return nil, false
	default:
		addPutWarnings(&resp.Diagnostics, result.Warnings)
		return &result.Workflow, true
	}
}

func (r *workflowResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state workflowResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}
	const summary = "Unable to delete the KeeperHub workflow"
	if state.Key.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("key"), summary,
			"The workflow has no key on KeeperHub, so Terraform cannot delete it by key. Give it a key "+
				"again with terraform apply, or delete it in KeeperHub and run terraform state rm.")
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	// State can be stale (a saved plan, -refresh=false), so the key must still name this workflow.
	id, key := state.ID.ValueString(), state.Key.ValueString()
	holder, err := r.data.Client.GetWorkflowByKey(ctx, key)
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, summary, err, "")
		return
	}
	if err != nil || holder.Meta.ID != id {
		own, err := r.data.Client.GetWorkflow(ctx, id)
		switch {
		case keeperhub.IsNotFound(err) || (err == nil && own.Meta.DeletedAt != nil):
			return
		case err != nil:
			addAPIError(&resp.Diagnostics, summary, err, "")
		default:
			current := "no key"
			if own.Key != nil {
				current = fmt.Sprintf("the key %q", *own.Key)
			}
			resp.Diagnostics.AddAttributeError(path.Root("key"), summary, fmt.Sprintf(
				"The workflow now has %s on KeeperHub, so Terraform did not delete by the key %q it last "+
					"read, which may belong to another workflow. Run terraform apply -refresh-only, then "+
					"destroy again.", current, key))
		}
		return
	}

	err = r.data.Client.DeleteWorkflowByKey(ctx, key, state.PurgeHistoryOnDestroy.ValueBool())
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, summary, err, "")
	}
}

// ImportState adopts the live workflow that holds the key given as the import ID.
func (r *workflowResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	if err := keeperhub.ValidateWorkflowKey(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import a workflow by its key. "+err.Error())
		return
	}
	if !r.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	w, err := r.data.Client.GetWorkflowByKey(ctx, req.ID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to import the KeeperHub workflow", err,
			fmt.Sprintf("No live KeeperHub workflow holds the key %q.", req.ID))
		return
	}

	var state workflowResourceModel
	state.setFromServer(w, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	state.unsetEmptyDescription(types.StringNull())
	state.PurgeHistoryOnDestroy = types.BoolValue(false)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// warningDefaultNodes is the canonicalize warning that an empty definition would be saved
// with a default trigger and action, which holds for the editor but not for PUT by key.
const warningDefaultNodes = "DEFAULT_NODES"

// keepWhenUnset plans the state's value when the configuration leaves the attribute unset, so
// the app owns it: false or null for a new workflow.
type keepWhenUnset struct{}

var (
	_ planmodifier.Bool   = keepWhenUnset{}
	_ planmodifier.String = keepWhenUnset{}
)

func (keepWhenUnset) Description(_ context.Context) string {
	return "When unset, keeps the workflow's current value, and false or null on create."
}

func (m keepWhenUnset) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (keepWhenUnset) PlanModifyBool(_ context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	if req.StateValue.IsNull() {
		resp.PlanValue = types.BoolValue(false)
		return
	}
	resp.PlanValue = req.StateValue
}

func (keepWhenUnset) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.ConfigValue.IsNull() {
		resp.PlanValue = req.StateValue
	}
}

// isForbidden reports whether err is a 403, from an API key without write access or an access proxy.
func isForbidden(err error) bool {
	var apiErr *keeperhub.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// addPutWarnings surfaces the warnings a PUT by key returned.
func addPutWarnings(diags *diag.Diagnostics, warnings []keeperhub.DefinitionWarning) {
	for _, warning := range warnings {
		diags.AddWarning("KeeperHub workflow warning", describeDefinitionWarning(warning))
	}
}
