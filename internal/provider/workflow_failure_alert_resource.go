package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/keeperhub/keeperhub-go"
)

const (
	failureAlertMaxChannels = 20
	failureAlertNotFound    = "The workflow does not exist, or failure alerts are not available to this " +
		"organization."
)

var (
	_ resource.Resource                   = (*failureAlertResource)(nil)
	_ resource.ResourceWithConfigure      = (*failureAlertResource)(nil)
	_ resource.ResourceWithImportState    = (*failureAlertResource)(nil)
	_ resource.ResourceWithValidateConfig = (*failureAlertResource)(nil)
)

type failureAlertResource struct {
	data *providerData
}

type failureAlertModel struct {
	ID               types.String `tfsdk:"id"`
	WorkflowID       types.String `tfsdk:"workflow_id"`
	Threshold        types.Int64  `tfsdk:"threshold"`
	TimeLimitMinutes types.Int64  `tfsdk:"time_limit_minutes"`
	RecipientUserIDs types.Set    `tfsdk:"recipient_user_ids"`
	Channels         types.Set    `tfsdk:"channels"`
	DisableWorkflow  types.Bool   `tfsdk:"disable_workflow"`
	Applies          types.Bool   `tfsdk:"applies"`
	Version          types.Int64  `tfsdk:"version"`
}

type failureAlertChannelModel struct {
	IntegrationID types.String `tfsdk:"integration_id"`
	Destination   types.String `tfsdk:"destination"`
	Role          types.String `tfsdk:"role"`
}

var failureAlertChannelType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"integration_id": types.StringType,
	"destination":    types.StringType,
	"role":           types.StringType,
}}

// NewWorkflowFailureAlertResource returns the keeperhub_workflow_failure_alert resource.
func NewWorkflowFailureAlertResource() resource.Resource {
	return &failureAlertResource{}
}

func (r *failureAlertResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workflow_failure_alert"
}

func (r *failureAlertResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the failure alert settings of one workflow: when KeeperHub tells people that " +
			"a workflow which runs on its own keeps failing, and whom it tells. A setting left out " +
			"follows the organization's failure alert settings. Changing them needs owner or admin " +
			"rights in the organization.\n\n" +
			"Creating this resource replaces whatever settings the workflow already has. Destroying it " +
			"resets the workflow to follow the organization's settings and removes its own channels. " +
			"A pause of the workflow's alerts, set in the KeeperHub app, is not managed here and is kept " +
			"by every change, including destroy.\n\n" +
			"Every change sends the version Terraform last read, so a change made in the app after that " +
			"read is never overwritten: the apply fails, and a refresh and new plan pick it up.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "Same as workflow_id.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"workflow_id": schema.StringAttribute{
				Description:   "Workflow whose failure alerts these settings control. Changing it moves the settings to another workflow.",
				Required:      true,
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"threshold": schema.Int64Attribute{
				Description: "Failed runs in a row before an alert, from 1 to 20. Leave it out to follow the organization.",
				Optional:    true,
				Validators:  []validator.Int64{int64validator.Between(1, 20)},
			},
			"time_limit_minutes": schema.Int64Attribute{
				Description: "Also alert once the workflow has been failing this long: 60, 360 or 1440 " +
					"minutes, or 0 for no time limit on this workflow. Leave it out to follow the organization.",
				Optional:   true,
				Validators: []validator.Int64{int64validator.OneOf(0, 60, 360, 1440)},
			},
			"recipient_user_ids": schema.SetAttribute{
				Description: "User ids of the organization members to email. The list must include an " +
					"owner or admin who can receive email. Leave it out to follow the organization.",
				ElementType: types.StringType,
				Optional:    true,
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
			"channels": schema.SetNestedAttribute{
				Description: "Chat and PagerDuty destinations used for this workflow instead of the " +
					"organization's, up to 20. Leave it out to follow the organization's channels; an " +
					"empty set sends this workflow's alerts by email only. KeeperHub checks each new " +
					"destination when it is saved and refuses one that cannot receive alerts.",
				Optional: true,
				Validators: []validator.Set{
					setvalidator.SizeAtMost(failureAlertMaxChannels),
				},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"integration_id": schema.StringAttribute{
							Description: "Id of a Slack, Discord, Telegram or PagerDuty connection shared " +
								"with the organization, for example from the keeperhub_integration data source.",
							Required:   true,
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"destination": schema.StringAttribute{
							Description: "Where the connection sends alerts: a Slack channel such as " +
								"#alerts, a Telegram chat id, or a PagerDuty service id. Leave it out for " +
								"Discord, which posts where its connection points; a Discord connection " +
								"therefore appears at most once in the set, and a destination given for " +
								"one is refused before anything is saved.",
							Optional:   true,
							Validators: []validator.String{trimmedText()},
						},
						"role": schema.StringAttribute{
							Description: "always sends every alert to this channel; backup sends one only " +
								"when another channel could not deliver it.",
							Required:   true,
							Validators: []validator.String{stringvalidator.OneOf("always", "backup")},
						},
					},
				},
			},
			"disable_workflow": schema.BoolAttribute{
				Description: "Disable the workflow when it reaches the alert limit. Defaults to false.",
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
			},
			"applies": schema.BoolAttribute{
				Description: "Whether the settings take effect. False for a workflow that only runs " +
					"when started by hand, which never sends failure alerts.",
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"version": schema.Int64Attribute{
				Description: "Version of the settings on KeeperHub, which every change sends back so " +
					"that it cannot overwrite a newer change.",
				Computed: true,
			},
		},
	}
}

func (r *failureAlertResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var channels types.Set
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("channels"), &channels)...)
	if resp.Diagnostics.HasError() || channels.IsNull() || channels.IsUnknown() {
		return
	}
	var items []failureAlertChannelModel
	resp.Diagnostics.Append(channels.ElementsAs(ctx, &items, true)...)
	if resp.Diagnostics.HasError() {
		return
	}
	seen := make(map[[2]string]bool, len(items))
	for _, c := range items {
		if c.IntegrationID.IsUnknown() || c.Destination.IsUnknown() {
			continue
		}
		key := [2]string{c.IntegrationID.ValueString(), c.Destination.ValueString()}
		if seen[key] {
			resp.Diagnostics.AddAttributeError(path.Root("channels"), "Duplicate failure alert channel",
				fmt.Sprintf("Connection %s is listed more than once for destination %q. Each connection "+
					"and destination may appear once.", key[0], key[1]))
			continue
		}
		seen[key] = true
	}
}

func (r *failureAlertResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *failureAlertResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan failureAlertModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	current, err := r.data.Client.GetFailureAlerts(ctx, plan.WorkflowID.ValueString())
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub failure alert settings", err, failureAlertNotFound)
		return
	}
	r.save(ctx, plan, current.Version, current, &resp.State, &resp.Diagnostics)
}

func (r *failureAlertResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state failureAlertModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	current, err := r.data.Client.GetFailureAlerts(ctx, state.WorkflowID.ValueString())
	if keeperhub.IsNotFound(err) {
		tflog.Info(ctx, "Workflow failure alert settings are gone, removing them from state",
			map[string]any{"workflow_id": state.WorkflowID.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub failure alert settings", err, "")
		return
	}

	got, diags := failureAlertModelFrom(ctx, state.WorkflowID.ValueString(), current)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &got)...)
}

func (r *failureAlertResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan, state failureAlertModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	// Read for the pause and the channel ids only; the version stays the one in state.
	current, err := r.data.Client.GetFailureAlerts(ctx, plan.WorkflowID.ValueString())
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub failure alert settings", err, failureAlertNotFound)
		return
	}
	r.save(ctx, plan, int(state.Version.ValueInt64()), current, &resp.State, &resp.Diagnostics)
}

func (r *failureAlertResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state failureAlertModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	workflowID := state.WorkflowID.ValueString()
	current, err := r.data.Client.GetFailureAlerts(ctx, workflowID)
	if keeperhub.IsNotFound(err) {
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub failure alert settings", err, "")
		return
	}

	// An input with no rules makes the workflow follow the organization again.
	in := keeperhub.FailureAlertsInput{Version: int(state.Version.ValueInt64())}
	keepPause(&in, current)
	if _, err := r.data.Client.UpdateFailureAlerts(ctx, workflowID, in); err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to reset KeeperHub failure alert settings", err, "")
	}
}

func (r *failureAlertResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workflow_id"), req.ID)...)
}

// save PUTs plan with version, then stores what KeeperHub saved and reports any value it changed.
func (r *failureAlertResource) save(ctx context.Context, plan failureAlertModel, version int,
	current *keeperhub.FailureAlerts, state *tfsdk.State, diags *diag.Diagnostics,
) {
	workflowID := plan.WorkflowID.ValueString()
	in, d := plan.input(ctx, version, current)
	diags.Append(d...)
	r.checkDiscordChannels(ctx, in.Channels, diags)
	if diags.HasError() {
		return
	}

	saved, err := r.data.Client.UpdateFailureAlerts(ctx, workflowID, in)
	if err != nil {
		addAPIError(diags, "Unable to save KeeperHub failure alert settings", err, failureAlertNotFound)
		return
	}
	tflog.Debug(ctx, "Saved KeeperHub failure alert settings",
		map[string]any{"workflow_id": workflowID, "version": saved.Version})

	got, d := failureAlertModelFrom(ctx, workflowID, saved)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	reportChangedOnSave(plan, got, diags)
	diags.Append(state.Set(ctx, &got)...)
}

// checkDiscordChannels refuses, before anything is saved, a destination on a Discord channel:
// KeeperHub would drop it, so two such channels on one connection would also be duplicates.
func (r *failureAlertResource) checkDiscordChannels(ctx context.Context, channels []keeperhub.FailureAlertChannel, diags *diag.Diagnostics) {
	withDestination := slices.ContainsFunc(channels, func(c keeperhub.FailureAlertChannel) bool {
		return c.Destination != ""
	})
	if !withDestination {
		return
	}
	discord, err := r.data.Client.ListIntegrations(ctx, "discord")
	if err != nil {
		addAPIError(diags, "Unable to list KeeperHub integrations", err, integrationsNotFound)
		return
	}
	for _, c := range channels {
		if c.Destination == "" || !slices.ContainsFunc(discord, func(i keeperhub.Integration) bool {
			return i.ID == c.IntegrationID
		}) {
			continue
		}
		diags.AddAttributeError(path.Root("channels"), "Discord channel with a destination", fmt.Sprintf(
			"Connection %s is a Discord connection, which posts where the connection points and takes "+
				"no destination. Leave destination out; each Discord connection can be listed once.",
			c.IntegrationID))
	}
}

// input builds the PUT body for m, keeping current's pause and its channel ids.
func (m failureAlertModel) input(ctx context.Context, version int, current *keeperhub.FailureAlerts) (keeperhub.FailureAlertsInput, diag.Diagnostics) {
	var diags diag.Diagnostics
	in := keeperhub.FailureAlertsInput{
		Version:          version,
		Threshold:        int64Pointer(m.Threshold),
		TimeLimitMinutes: int64Pointer(m.TimeLimitMinutes),
		DisableWorkflow:  m.DisableWorkflow.ValueBool(),
	}
	keepPause(&in, current)

	if !m.RecipientUserIDs.IsNull() {
		in.RecipientUserIDs = []string{}
		diags.Append(m.RecipientUserIDs.ElementsAs(ctx, &in.RecipientUserIDs, false)...)
	}

	if !m.Channels.IsNull() {
		var channels []failureAlertChannelModel
		diags.Append(m.Channels.ElementsAs(ctx, &channels, false)...)
		in.CustomChannels = true
		in.Channels = make([]keeperhub.FailureAlertChannel, 0, len(channels))
		for _, c := range channels {
			ch := keeperhub.FailureAlertChannel{
				IntegrationID: c.IntegrationID.ValueString(),
				Destination:   c.Destination.ValueString(),
				Role:          c.Role.ValueString(),
			}
			// A known id tells KeeperHub the channel is unchanged, so it is not checked again.
			for _, saved := range current.Override.Channels {
				if saved.IntegrationID == ch.IntegrationID && saved.Destination == ch.Destination {
					ch.ID = saved.ID
					break
				}
			}
			in.Channels = append(in.Channels, ch)
		}
	}
	return in, diags
}

// keepPause sends current's pause back unchanged, since leaving it out would resume alerts.
func keepPause(in *keeperhub.FailureAlertsInput, current *keeperhub.FailureAlerts) {
	in.PausedUntil = current.Override.PausedUntil
	in.PauseUntilSuccess = current.Override.PauseUntilSuccess
	if current.Override.PauseReason != nil {
		in.PauseReason = *current.Override.PauseReason
	}
}

// failureAlertModelFrom converts the server's settings of workflowID into the resource model.
func failureAlertModelFrom(ctx context.Context, workflowID string, fa *keeperhub.FailureAlerts) (failureAlertModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	o := fa.Override
	m := failureAlertModel{
		ID:               types.StringValue(workflowID),
		WorkflowID:       types.StringValue(workflowID),
		Threshold:        intValue(o.Threshold),
		TimeLimitMinutes: intValue(o.TimeLimitMinutes),
		RecipientUserIDs: types.SetNull(types.StringType),
		Channels:         types.SetNull(failureAlertChannelType),
		DisableWorkflow:  types.BoolValue(o.DisableWorkflow),
		Applies:          types.BoolValue(fa.Applies),
		Version:          types.Int64Value(int64(fa.Version)),
	}

	if o.RecipientUserIDs != nil {
		var d diag.Diagnostics
		m.RecipientUserIDs, d = types.SetValueFrom(ctx, types.StringType, o.RecipientUserIDs)
		diags.Append(d...)
	}

	if o.CustomChannels {
		channels := make([]failureAlertChannelModel, 0, len(o.Channels))
		for _, c := range o.Channels {
			destination := types.StringNull()
			if c.Destination != "" {
				destination = types.StringValue(c.Destination)
			}
			channels = append(channels, failureAlertChannelModel{
				IntegrationID: types.StringValue(c.IntegrationID),
				Destination:   destination,
				Role:          types.StringValue(c.Role),
			})
		}
		var d diag.Diagnostics
		m.Channels, d = types.SetValueFrom(ctx, failureAlertChannelType, channels)
		diags.Append(d...)
	}
	return m, diags
}

// reportChangedOnSave adds an error for each setting KeeperHub saved differently from the plan.
func reportChangedOnSave(plan, got failureAlertModel, diags *diag.Diagnostics) {
	const summary = "KeeperHub saved a different failure alert setting"
	checks := []struct {
		name     string
		planned  attr.Value
		saved    attr.Value
		guidance string
	}{
		{"threshold", plan.Threshold, got.Threshold, ""},
		{"time_limit_minutes", plan.TimeLimitMinutes, got.TimeLimitMinutes, ""},
		{"recipient_user_ids", plan.RecipientUserIDs, got.RecipientUserIDs,
			" Every id must belong to a member of the organization: KeeperHub leaves out other ids, " +
				"and adds the owners when no owner or admin on the list can receive email."},
		{"channels", plan.Channels, got.Channels,
			" A Discord channel takes no destination, so leave destination out for Discord connections."},
		{"disable_workflow", plan.DisableWorkflow, got.DisableWorkflow, ""},
	}
	for _, c := range checks {
		if c.planned.Equal(c.saved) {
			continue
		}
		diags.AddAttributeError(path.Root(c.name), summary, fmt.Sprintf(
			"Terraform planned %s = %s, but KeeperHub saved %s.%s Change the configuration to match "+
				"what KeeperHub saves.", c.name, c.planned, c.saved, c.guidance))
	}
}

// int64Pointer returns v as an *int, or nil when v is null or unknown.
func int64Pointer(v types.Int64) *int {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	n := int(v.ValueInt64())
	return &n
}

// intValue converts an optional server integer to a Terraform value.
func intValue(v *int) types.Int64 {
	if v == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*v))
}
