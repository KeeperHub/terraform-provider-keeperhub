package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/keeperhub/keeperhub-go"
)

const (
	// orgFailureAlertImportID is the id every import of the singleton settings uses.
	orgFailureAlertImportID = "organization"

	orgFailureAlertNotFound = "Failure alerts are not available to this organization."

	// recipientsDefaultKey is the private state key that records whether KeeperHub emails the owners.
	recipientsDefaultKey = "recipients_default"
	// recipientsNamedKey is the private state key that records whether the last apply named the
	// recipients, which KeeperHub may keep as a chosen list even when it reports them as the default.
	recipientsNamedKey = "recipients_named"

	// KeeperHub's defaults, which leaving a setting out and destroying the resource restore.
	orgAlertDefaultThreshold = 3
	orgAlertDefaultTimeLimit = 360
)

var (
	_ resource.Resource                   = (*orgFailureAlertResource)(nil)
	_ resource.ResourceWithConfigure      = (*orgFailureAlertResource)(nil)
	_ resource.ResourceWithImportState    = (*orgFailureAlertResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*orgFailureAlertResource)(nil)
	_ resource.ResourceWithValidateConfig = (*orgFailureAlertResource)(nil)
)

type orgFailureAlertResource struct {
	data *providerData
}

type orgFailureAlertModel struct {
	ID               types.String `tfsdk:"id"`
	OrganizationID   types.String `tfsdk:"organization_id"`
	Threshold        types.Int64  `tfsdk:"threshold"`
	TimeLimitMinutes types.Int64  `tfsdk:"time_limit_minutes"`
	RemindDaily      types.Bool   `tfsdk:"remind_daily"`
	NotifyRecovery   types.Bool   `tfsdk:"notify_recovery"`
	RecipientUserIDs types.Set    `tfsdk:"recipient_user_ids"`
	Channels         types.Set    `tfsdk:"channels"`
	Version          types.Int64  `tfsdk:"version"`
}

// NewOrgFailureAlertResource returns the keeperhub_org_failure_alert resource.
func NewOrgFailureAlertResource() resource.Resource {
	return &orgFailureAlertResource{}
}

func (r *orgFailureAlertResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_org_failure_alert"
}

func (r *orgFailureAlertResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the failure alert settings of the organization of the API key: when " +
			"KeeperHub tells people that a workflow which runs on its own keeps failing, and whom it " +
			"tells. Every workflow follows these settings unless keeperhub_workflow_failure_alert " +
			"overrides them. Changing them needs owner or admin rights in the organization.\n\n" +
			"The organization has one set of settings, so declare this resource once. Every setting " +
			"left out takes KeeperHub's default, and creating the resource replaces whatever settings " +
			"the organization already has. Destroying it restores the defaults: 3 failed runs in a " +
			"row, a 6 hour time limit, a daily reminder, a notice on recovery, email to the owners " +
			"and no chat or PagerDuty channels. While no owner can receive email, KeeperHub refuses to " +
			"email only the owners, so destroying keeps the current recipients. Failure alerts cannot be " +
			"turned off.\n\n" +
			"The provider asks KeeperHub which organization the API key acts in, which needs a " +
			"KeeperHub version that reports it.\n\n" +
			"Every change sends the version Terraform last read, so a change made in the app after that " +
			"read is never overwritten: the apply fails, and a refresh and new plan pick it up.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "Same as organization_id.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"organization_id": schema.StringAttribute{
				Description:   "Organization the settings belong to: the organization of the API key.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"threshold": schema.Int64Attribute{
				Description: "Failed runs in a row before an alert, from 1 to 20. Defaults to 3.",
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(orgAlertDefaultThreshold),
				Validators:  []validator.Int64{int64validator.Between(1, 20)},
			},
			"time_limit_minutes": schema.Int64Attribute{
				Description: "Also alert once a workflow has been failing this long: 60, 360 or 1440 " +
					"minutes, or 0 for no time limit. Defaults to 360.",
				Optional:   true,
				Computed:   true,
				Default:    int64default.StaticInt64(orgAlertDefaultTimeLimit),
				Validators: []validator.Int64{int64validator.OneOf(0, 60, 360, 1440)},
			},
			"remind_daily": schema.BoolAttribute{
				Description: "Send a daily reminder while a workflow keeps failing. Defaults to true.",
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
			},
			"notify_recovery": schema.BoolAttribute{
				Description: "Send a notice when a failing workflow succeeds again. Defaults to true.",
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
			},
			"recipient_user_ids": schema.SetAttribute{
				Description: "User ids of the organization members to email. The list must include an " +
					"owner or admin who can receive email. Leave it out to email the owners, which " +
					"keeps following a change of owners. A list of exactly the owners is stored as that " +
					"default, which emails the owners who can receive email, or the admins when none can.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
			"channels": schema.SetNestedAttribute{
				Description: "Chat and PagerDuty destinations that receive the alerts, up to 20, as well " +
					"as email. Leave it out for email only. KeeperHub checks each new destination when " +
					"it is saved and refuses one that cannot receive alerts.",
				Optional: true,
				Validators: []validator.Set{
					setvalidator.SizeBetween(1, failureAlertMaxChannels),
				},
				NestedObject: failureAlertChannelObject(),
			},
			"version": schema.Int64Attribute{
				Description: "Version of the settings on KeeperHub, which every change sends back so " +
					"that it cannot overwrite a newer change.",
				Computed: true,
			},
		},
	}
}

func (r *orgFailureAlertResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateFailureAlertChannels(ctx, req.Config, &resp.Diagnostics)
}

// ModifyPlan plans recipient_user_ids when the configuration leaves it out: the owners in state
// while KeeperHub emails them by default, and otherwise, or after an apply that named recipients,
// a return to the owners.
func (r *orgFailureAlertResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	recipients := path.Root("recipient_user_ids")
	var configured, prior types.Set
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, recipients, &configured)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, recipients, &prior)...)
	isDefault, diags := req.Private.GetKey(ctx, recipientsDefaultKey)
	resp.Diagnostics.Append(diags...)
	named, diags := req.Private.GetKey(ctx, recipientsNamedKey)
	resp.Diagnostics.Append(diags...)
	switch {
	case resp.Diagnostics.HasError() || !configured.IsNull() || prior.IsNull():
		return
	case string(isDefault) == "true" && string(named) != "true":
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, recipients, prior)...)
	default:
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, recipients, types.SetUnknown(types.StringType))...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("version"), types.Int64Unknown())...)
	}
}

func (r *orgFailureAlertResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *orgFailureAlertResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan orgFailureAlertModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	orgID := r.organizationID(ctx, &resp.Diagnostics)
	if orgID == "" {
		return
	}
	current, err := r.data.Client.GetOrgFailureAlerts(ctx, orgID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub organization failure alert settings", err, orgFailureAlertNotFound)
		return
	}
	r.save(ctx, orgID, plan, recipientsOmitted(ctx, req.Config, &resp.Diagnostics), current.Version, current,
		&resp.State, resp.Private, &resp.Diagnostics)
}

func (r *orgFailureAlertResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state orgFailureAlertModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	// An import knows only the fixed id, so the organization is looked up.
	orgID := state.OrganizationID.ValueString()
	if orgID == "" {
		if orgID = r.organizationID(ctx, &resp.Diagnostics); orgID == "" {
			return
		}
	}
	current, err := r.data.Client.GetOrgFailureAlerts(ctx, orgID)
	if keeperhub.IsNotFound(err) {
		removeDeleted(ctx, resp, "organization", orgID, "its failure alert settings were")
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub organization failure alert settings", err, "")
		return
	}

	got, diags := orgFailureAlertModelFrom(ctx, orgID, current, state.RecipientUserIDs)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(setRecipientsDefault(ctx, resp.Private, current)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &got)...)
}

func (r *orgFailureAlertResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan, state orgFailureAlertModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	// Read for the owners and the channel ids only; the version stays the one in state.
	orgID := state.OrganizationID.ValueString()
	current, err := r.data.Client.GetOrgFailureAlerts(ctx, orgID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub organization failure alert settings", err, orgFailureAlertNotFound)
		return
	}
	r.save(ctx, orgID, plan, recipientsOmitted(ctx, req.Config, &resp.Diagnostics), int(state.Version.ValueInt64()),
		current, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *orgFailureAlertResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state orgFailureAlertModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	orgID := state.OrganizationID.ValueString()
	current, err := r.data.Client.GetOrgFailureAlerts(ctx, orgID)
	if keeperhub.IsNotFound(err) {
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub organization failure alert settings", err, "")
		return
	}

	defaults := orgFailureAlertModel{
		Threshold:        types.Int64Value(orgAlertDefaultThreshold),
		TimeLimitMinutes: types.Int64Value(orgAlertDefaultTimeLimit),
		RemindDaily:      types.BoolValue(true),
		NotifyRecovery:   types.BoolValue(true),
		RecipientUserIDs: types.SetNull(types.StringType),
		Channels:         types.SetNull(failureAlertChannelType),
	}
	in, diags := defaults.input(ctx, int(state.Version.ValueInt64()), current)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err = r.data.Client.UpdateOrgFailureAlerts(ctx, orgID, in)
	if refusesOwners(err) {
		// No owner can receive email, so KeeperHub refuses its own default; keep who is emailed now.
		in.RecipientUserIDs = current.RecipientUserIDs
		_, err = r.data.Client.UpdateOrgFailureAlerts(ctx, orgID, in)
		if err == nil {
			resp.Diagnostics.AddWarning("Recipients kept",
				"KeeperHub refuses to email only the owners while none of them can receive email, so the "+
					"organization failure alert settings were reset except for recipient_user_ids, which keeps "+
					"the people emailed now.")
		}
	}
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to reset KeeperHub organization failure alert settings", err, "")
	}
}

// refusesOwners reports whether KeeperHub refused a recipient list because nobody on it who can
// fix alerts can receive email.
func refusesOwners(err error) bool {
	var apiErr *keeperhub.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest &&
		strings.Contains(apiErr.Message, "can receive email")
}

func (r *orgFailureAlertResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID != orgFailureAlertImportID {
		resp.Diagnostics.AddError("Unexpected import id", fmt.Sprintf(
			"The organization's failure alert settings are imported with the id %q, since the API key "+
				"decides the organization. Got %q.", orgFailureAlertImportID, req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// organizationID returns the organization of the API key, or "" after adding an error.
func (r *orgFailureAlertResource) organizationID(ctx context.Context, diags *diag.Diagnostics) string {
	const summary = "Unable to find the organization of the API key"
	user, err := r.data.Client.GetCurrentUser(ctx)
	var apiErr *keeperhub.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest:
		diags.AddError(summary, "KeeperHub found no user behind the API key, so it cannot say which "+
			"organization the key acts in. Create a new API key while signed in to the organization.\n\n"+
			describeAPIError(apiErr, ""))
		return ""
	case err != nil:
		addAPIError(diags, summary, err,
			"KeeperHub has no current user endpoint here. Check that host points at a KeeperHub server.")
		return ""
	case user.OrganizationID == nil || *user.OrganizationID == "":
		diags.AddError(summary, "The KeeperHub server does not report the organization of the API key. "+
			"This resource needs a KeeperHub version that returns organizationId from GET /api/user.")
		return ""
	}
	return *user.OrganizationID
}

// save PUTs plan with version, then stores what KeeperHub saved and reports any value it changed.
// When the configuration leaves the recipients out, it sends the owners, which KeeperHub stores as
// its default, whatever recipients the plan holds.
func (r *orgFailureAlertResource) save(ctx context.Context, orgID string, plan orgFailureAlertModel, ownersByDefault bool,
	version int, current *keeperhub.OrgFailureAlerts, state *tfsdk.State, private privateStateSetter, diags *diag.Diagnostics,
) {
	if diags.HasError() {
		return
	}
	sent := plan
	if ownersByDefault {
		sent.RecipientUserIDs = types.SetNull(types.StringType)
	}
	in, d := sent.input(ctx, version, current)
	diags.Append(d...)
	checkDiscordChannels(ctx, r.data.Client, in.Channels, diags)
	if diags.HasError() {
		return
	}

	saved, err := r.data.Client.UpdateOrgFailureAlerts(ctx, orgID, in)
	var apiErr *keeperhub.APIError
	if ownersByDefault && refusesOwners(err) && errors.As(err, &apiErr) {
		diags.AddAttributeError(path.Root("recipient_user_ids"), "Unable to save KeeperHub organization failure alert settings",
			"With recipient_user_ids left out, the provider sends all the owners, which KeeperHub stores as its "+
				"default, and KeeperHub refuses that list while no owner can receive email. Name the "+
				"recipients instead.\n\n"+describeAPIError(apiErr, ""))
		return
	}
	if err != nil {
		addAPIError(diags, "Unable to save KeeperHub organization failure alert settings", err, orgFailureAlertNotFound)
		return
	}
	tflog.Debug(ctx, "Saved KeeperHub organization failure alert settings",
		map[string]any{"organization_id": orgID, "version": saved.Version})

	got, d := orgFailureAlertModelFrom(ctx, orgID, saved, plan.RecipientUserIDs)
	diags.Append(d...)
	// The owners are always saved as the default; a change of them between plan and apply shows
	// on the next refresh, not as an error now.
	if ownersByDefault && !plan.RecipientUserIDs.IsUnknown() {
		got.RecipientUserIDs = plan.RecipientUserIDs
	}
	diags.Append(setRecipientsDefault(ctx, private, saved)...)
	// A named list other than all the owners is kept as chosen even when KeeperHub reports it as the default.
	named := !ownersByDefault && !slices.Equal(slices.Sorted(slices.Values(in.RecipientUserIDs)), owners(saved))
	diags.Append(private.SetKey(ctx, recipientsNamedKey, []byte(strconv.FormatBool(named)))...)
	if diags.HasError() {
		return
	}
	reportSavedDifferently([]savedSetting{
		{"threshold", plan.Threshold, got.Threshold, ""},
		{"time_limit_minutes", plan.TimeLimitMinutes, got.TimeLimitMinutes, ""},
		{"remind_daily", plan.RemindDaily, got.RemindDaily, ""},
		{"notify_recovery", plan.NotifyRecovery, got.NotifyRecovery, ""},
		{"recipient_user_ids", plan.RecipientUserIDs, got.RecipientUserIDs, recipientsGuidance},
		{"channels", plan.Channels, got.Channels, discordGuidance},
	}, diags)
	diags.Append(state.Set(ctx, &got)...)
}

// input builds the PUT body for m, emailing the owners when it names no recipients or leaves
// them to be computed.
func (m orgFailureAlertModel) input(ctx context.Context, version int, current *keeperhub.OrgFailureAlerts) (keeperhub.OrgFailureAlertsInput, diag.Diagnostics) {
	var diags diag.Diagnostics
	remind, recovery := m.RemindDaily.ValueBool(), m.NotifyRecovery.ValueBool()
	in := keeperhub.OrgFailureAlertsInput{
		Version:          version,
		Threshold:        int(m.Threshold.ValueInt64()),
		TimeLimitMinutes: int64Pointer(m.TimeLimitMinutes),
		RemindDaily:      &remind,
		NotifyRecovery:   &recovery,
		RecipientUserIDs: owners(current),
		Channels:         []keeperhub.FailureAlertChannel{},
	}
	if !m.RecipientUserIDs.IsNull() && !m.RecipientUserIDs.IsUnknown() {
		in.RecipientUserIDs = []string{}
		diags.Append(m.RecipientUserIDs.ElementsAs(ctx, &in.RecipientUserIDs, false)...)
	}
	if !m.Channels.IsNull() {
		var d diag.Diagnostics
		in.Channels, d = failureAlertChannelInputs(ctx, m.Channels, current.Channels)
		diags.Append(d...)
	}
	return in, diags
}

// owners returns the user ids of the organization's owners, whom KeeperHub emails by default.
func owners(current *keeperhub.OrgFailureAlerts) []string {
	ids := []string{}
	for _, member := range current.Members {
		if member.Role == "owner" {
			ids = append(ids, member.UserID)
		}
	}
	slices.Sort(ids)
	return ids
}

// orgFailureAlertModelFrom converts the organization's settings into the resource model, keeping
// prior recipients that mean what KeeperHub saved.
func orgFailureAlertModelFrom(ctx context.Context, orgID string, fa *keeperhub.OrgFailureAlerts, prior types.Set) (orgFailureAlertModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	timeLimit := 0
	if fa.TimeLimitMinutes != nil {
		timeLimit = *fa.TimeLimitMinutes
	}
	m := orgFailureAlertModel{
		ID:               types.StringValue(orgID),
		OrganizationID:   types.StringValue(orgID),
		Threshold:        types.Int64Value(int64(fa.Threshold)),
		TimeLimitMinutes: types.Int64Value(int64(timeLimit)),
		RemindDaily:      types.BoolValue(fa.RemindDaily),
		NotifyRecovery:   types.BoolValue(fa.NotifyRecovery),
		Channels:         types.SetNull(failureAlertChannelType),
		Version:          types.Int64Value(int64(fa.Version)),
	}
	var d diag.Diagnostics
	m.RecipientUserIDs, d = recipientsValue(ctx, fa, prior)
	diags.Append(d...)
	if len(fa.Channels) > 0 {
		var d diag.Diagnostics
		m.Channels, d = failureAlertChannelSet(ctx, fa.Channels)
		diags.Append(d...)
	}
	return m, diags
}

// privateStateSetter is the private state of a create, read or update response.
type privateStateSetter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// setRecipientsDefault records whether KeeperHub emails the owners, for the next plan to read.
func setRecipientsDefault(ctx context.Context, private privateStateSetter, fa *keeperhub.OrgFailureAlerts) diag.Diagnostics {
	return private.SetKey(ctx, recipientsDefaultKey, []byte(strconv.FormatBool(fa.RecipientsAreDefault)))
}

// recipientsValue is whom KeeperHub emails, as state holds it. KeeperHub reports its default as
// the owners who can receive email; prior recipients naming exactly those stay, and otherwise the
// default reads as all the owners, the list KeeperHub stores as that default.
func recipientsValue(ctx context.Context, fa *keeperhub.OrgFailureAlerts, prior types.Set) (types.Set, diag.Diagnostics) {
	effective, diags := types.SetValueFrom(ctx, types.StringType, fa.RecipientUserIDs)
	if !fa.RecipientsAreDefault || prior.Equal(effective) {
		return effective, diags
	}
	all, d := types.SetValueFrom(ctx, types.StringType, owners(fa))
	diags.Append(d...)
	return all, diags
}

// recipientsOmitted reports whether the configuration leaves recipient_user_ids out.
func recipientsOmitted(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics) bool {
	var configured types.Set
	diags.Append(config.GetAttribute(ctx, path.Root("recipient_user_ids"), &configured)...)
	return configured.IsNull()
}
