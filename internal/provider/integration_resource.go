package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/keeperhub/keeperhub-go"
)

const integrationNotFound = "The integration no longer exists on KeeperHub. Refresh and plan again to create it."

var (
	_ resource.Resource                   = (*integrationResource)(nil)
	_ resource.ResourceWithConfigure      = (*integrationResource)(nil)
	_ resource.ResourceWithImportState    = (*integrationResource)(nil)
	_ resource.ResourceWithValidateConfig = (*integrationResource)(nil)
)

type integrationResource struct {
	data *providerData
}

type integrationResourceModel struct {
	ID               types.String `tfsdk:"id"`
	Type             types.String `tfsdk:"type"`
	Name             types.String `tfsdk:"name"`
	Config           types.Map    `tfsdk:"config"`
	SecretConfig     types.Map    `tfsdk:"secret_config_wo"`
	SecretVersion    types.Int64  `tfsdk:"secret_config_wo_version"`
	StoredSecretKeys types.Set    `tfsdk:"stored_secret_keys"`
	CreatedAt        types.String `tfsdk:"created_at"`
	UpdatedAt        types.String `tfsdk:"updated_at"`
}

// NewIntegrationResource returns the keeperhub_integration resource.
func NewIntegrationResource() resource.Resource {
	return &integrationResource{}
}

func (r *integrationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration"
}

func (r *integrationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a KeeperHub integration: a stored connection to an external service, such " +
			"as a Slack workspace or a PagerDuty account, that workflows and failure alerts send through. " +
			"The organization's wallet (type web3) is managed by KeeperHub and cannot be managed here.\n\n" +
			"Credentials go in secret_config_wo, a write-only attribute that needs Terraform 1.11 or " +
			"later. They are sent to KeeperHub and never stored in the Terraform state or plan, and " +
			"KeeperHub never returns them. Because Terraform cannot see a change to a write-only value, " +
			"the credentials are sent when the integration is created and whenever " +
			"secret_config_wo_version changes; raise the version to rotate them. stored_secret_keys " +
			"shows which credentials KeeperHub holds. KeeperHub keeps no version of an integration, so " +
			"an apply overwrites a change made in the app after the plan.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "KeeperHub identifier of the integration.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"type": schema.StringAttribute{
				Description: "Integration type, such as slack, discord, telegram, pagerduty or sendgrid. " +
					"Changing it replaces the integration. web3 is refused, since KeeperHub manages the " +
					"organization's wallet itself.",
				Required:      true,
				Validators:    []validator.String{trimmedText()},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Description: "Name of the integration, shown in the KeeperHub app. Names do not have to be " +
					"unique, and must not start or end with whitespace.",
				Required:   true,
				Validators: []validator.String{trimmedText()},
			},
			"config": schema.MapAttribute{
				Description: "Settings of the integration that are not secret, such as a subdomain or a " +
					"sender address, keyed by the names KeeperHub uses for the type. Every value is a " +
					"string: the exact values \"true\" and \"false\" are sent as booleans, which is how " +
					"KeeperHub stores a checkbox, and come back as those strings. A key removed from " +
					"the map is removed on KeeperHub, and a key added in the app is removed on the " +
					"next apply. A credential placed here is refused after the save, since KeeperHub " +
					"would not return it; put it in secret_config_wo.",
				ElementType: types.StringType,
				Optional:    true,
				Validators:  []validator.Map{mapvalidator.KeysAre(stringvalidator.LengthAtLeast(1))},
			},
			"secret_config_wo": schema.MapAttribute{
				Description: "Credentials of the integration, such as an API key or a bot token, keyed by " +
					"the names KeeperHub uses for the type. Write-only: never stored in the state or the " +
					"plan, and sent only on create and when secret_config_wo_version changes. When it " +
					"is sent, it is the whole set: a stored credential left out of it is removed, so " +
					"an empty map removes them all. Removing both attributes leaves the stored " +
					"credentials as they are. Values must not be empty, and a key may not also be in " +
					"config. Set it together with secret_config_wo_version.",
				ElementType: types.StringType,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Validators: []validator.Map{
					mapvalidator.KeysAre(stringvalidator.LengthAtLeast(1)),
					mapvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
					mapvalidator.AlsoRequires(path.MatchRoot("secret_config_wo_version")),
				},
			},
			"secret_config_wo_version": schema.Int64Attribute{
				Description: "Any number, changed to send secret_config_wo again, for example to rotate a " +
					"credential. Changing secret_config_wo alone changes nothing on KeeperHub. Whenever " +
					"the version changes, secret_config_wo is sent as the complete set of credentials, so " +
					"it must list every credential to keep: one left out is removed. After an import, the " +
					"first apply that sets a version sends the full set the same way. Set it together " +
					"with secret_config_wo.",
				Optional:   true,
				Validators: []validator.Int64{int64validator.AlsoRequires(path.MatchRoot("secret_config_wo"))},
			},
			"stored_secret_keys": schema.SetAttribute{
				Description: "Names of the credentials KeeperHub holds for the integration. Their values " +
					"are never returned.",
				ElementType:   types.StringType,
				Computed:      true,
				PlanModifiers: []planmodifier.Set{storedSecretKeysModifier{}},
			},
			"created_at": schema.StringAttribute{
				Description:   "When the integration was created, as an RFC 3339 timestamp.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Description: "When the integration was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (r *integrationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config integrationResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.Type.ValueString() == keeperhub.IntegrationTypeWeb3 {
		resp.Diagnostics.AddAttributeError(path.Root("type"), "Wallet integration managed by KeeperHub",
			"KeeperHub creates and keeps the organization's wallet integration (type web3) itself, so "+
				"Terraform cannot manage it. Read it with the keeperhub_integration data source instead.")
	}
	if config.Config.IsUnknown() || config.SecretConfig.IsUnknown() {
		return
	}
	for _, key := range slices.Sorted(maps.Keys(config.SecretConfig.Elements())) {
		if _, ok := config.Config.Elements()[key]; ok {
			resp.Diagnostics.AddAttributeError(path.Root("config").AtMapKey(key), "Integration key set twice",
				fmt.Sprintf("Key %q is in both config and secret_config_wo. Put a credential in "+
					"secret_config_wo only, and any other setting in config only.", key))
		}
	}
}

func (r *integrationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *integrationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan integrationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	secrets, diags := writeOnlySecrets(ctx, req.Config)
	resp.Diagnostics.Append(diags...)
	config, diags := integrationConfigInput(ctx, plan.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	created, err := r.data.Client.CreateIntegration(ctx, keeperhub.IntegrationInput{
		Name:         plan.Name.ValueString(),
		Type:         plan.Type.ValueString(),
		Config:       config,
		SecretConfig: secrets,
	})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to create KeeperHub integration", err, integrationsNotFound)
		return
	}
	tflog.Debug(ctx, "Created KeeperHub integration", map[string]any{"integration_id": created.ID})

	// Create returns no config, so the saved integration is read back.
	saved, err := r.data.Client.GetIntegration(ctx, created.ID)
	if err != nil {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), created.ID)...)
		addAPIError(&resp.Diagnostics, "Unable to read the new KeeperHub integration", err, integrationNotFound)
		return
	}
	r.store(ctx, plan, secrets, saved, &resp.State, &resp.Diagnostics)
}

func (r *integrationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state integrationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	integration, err := r.data.Client.GetIntegration(ctx, state.ID.ValueString())
	if keeperhub.IsNotFound(err) {
		removeDeleted(ctx, resp, "integration", state.ID.ValueString(), "it was")
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub integration", err, "")
		return
	}
	if integration.Type == keeperhub.IntegrationTypeWeb3 {
		resp.Diagnostics.AddError("Wallet integration managed by KeeperHub", fmt.Sprintf(
			"Integration %s is the organization's wallet, which KeeperHub creates and keeps itself, so "+
				"Terraform cannot manage it. Remove it from the state and read it with the "+
				"keeperhub_integration data source instead.", integration.ID))
		return
	}

	got, diags := state.withSaved(ctx, integration)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &got)...)
}

func (r *integrationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan, state integrationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	config, diags := integrationConfigInput(ctx, plan.Config)
	resp.Diagnostics.Append(diags...)
	secrets, diags := writeOnlySecrets(ctx, req.Config)
	resp.Diagnostics.Append(diags...)
	if !rewritesSecrets(plan.SecretVersion, state.SecretVersion, secrets != nil) {
		secrets = nil
	}
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	patch := keeperhub.IntegrationPatch{
		Name:              &name,
		Config:            config,
		SecretConfig:      secrets,
		ClearedConfigKeys: removedKeys(state.Config.Elements(), config),
	}
	if secrets != nil {
		var stored []string
		resp.Diagnostics.Append(state.StoredSecretKeys.ElementsAs(ctx, &stored, false)...)
		for _, key := range stored {
			if _, kept := secrets[key]; !kept {
				patch.ClearedConfigKeys = append(patch.ClearedConfigKeys, key)
			}
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	saved, err := r.data.Client.UpdateIntegration(ctx, plan.ID.ValueString(), patch)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to update KeeperHub integration", err, integrationNotFound)
		return
	}
	r.store(ctx, plan, secrets, saved, &resp.State, &resp.Diagnostics)
}

func (r *integrationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state integrationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	err := r.data.Client.DeleteIntegration(ctx, state.ID.ValueString())
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete KeeperHub integration", err, "")
	}
}

func (r *integrationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// store saves what KeeperHub holds after a write, and reports a planned setting it did not keep.
// secrets are the credentials just sent, or nil when none were.
func (r *integrationResource) store(ctx context.Context, plan integrationResourceModel, secrets map[string]string,
	saved *keeperhub.IntegrationDetail, state *tfsdk.State, diags *diag.Diagnostics,
) {
	got, d := plan.withSaved(ctx, saved)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	reportIntegrationChanges(plan.Config, got.Config, saved, secrets, diags)
	diags.Append(state.Set(ctx, &got)...)
}

// withSaved returns m with the values KeeperHub holds for the integration. The version of the
// secrets is Terraform's own, so it is kept.
func (m integrationResourceModel) withSaved(ctx context.Context, saved *keeperhub.IntegrationDetail) (integrationResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	got := m
	got.ID = types.StringValue(saved.ID)
	got.Type = types.StringValue(saved.Type)
	got.Name = types.StringValue(saved.Name)
	got.CreatedAt = types.StringValue(saved.CreatedAt)
	got.UpdatedAt = types.StringValue(saved.UpdatedAt)

	stored := saved.StoredSecretKeys
	if stored == nil {
		stored = []string{}
	}
	var d diag.Diagnostics
	got.StoredSecretKeys, d = types.SetValueFrom(ctx, types.StringType, stored)
	diags.Append(d...)

	values := make(map[string]string, len(saved.Config))
	for key, value := range saved.Config {
		if s, ok := configString(value); ok {
			values[key] = s
		}
	}
	// No settings at all keep the form the configuration used, null or empty.
	if len(values) > 0 || !m.Config.IsNull() {
		got.Config, d = types.MapValueFrom(ctx, types.StringType, values)
		diags.Append(d...)
	} else {
		got.Config = types.MapNull(types.StringType)
	}
	return got, diags
}

// reportIntegrationChanges adds an error for each setting KeeperHub saved differently from the plan.
func reportIntegrationChanges(planned, got types.Map, saved *keeperhub.IntegrationDetail, secrets map[string]string, diags *diag.Diagnostics) {
	const summary = "KeeperHub saved a different integration setting"
	want := planned.Elements()
	have := got.Elements()
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if want[key].Equal(have[key]) {
			continue
		}
		detail := fmt.Sprintf("Terraform planned config key %q, but KeeperHub did not return it.", key)
		switch {
		case slices.Contains(saved.StoredSecretKeys, key):
			detail = fmt.Sprintf("Config key %q is a credential for %s integrations, so KeeperHub stored "+
				"it as a secret and never returns it. Move it from config to secret_config_wo.", key, saved.Type)
		case have[key] != nil:
			detail = fmt.Sprintf("Terraform planned config key %q = %s, but KeeperHub saved %s.", key, want[key], have[key])
		}
		diags.AddAttributeError(path.Root("config").AtMapKey(key), summary, detail)
	}
	for _, key := range slices.Sorted(maps.Keys(have)) {
		if _, ok := want[key]; ok {
			continue
		}
		detail := fmt.Sprintf("KeeperHub kept config key %q, which the configuration does not set.", key)
		if _, sent := secrets[key]; sent {
			detail = fmt.Sprintf("Key %q is not a credential for %s integrations, so KeeperHub stored it "+
				"as a plain setting. Move it from secret_config_wo to config.", key, saved.Type)
		}
		diags.AddAttributeError(path.Root("config").AtMapKey(key), summary, detail)
	}
}

// storedSecretKeysModifier keeps the stored secret keys from state unless the secrets are sent again.
type storedSecretKeysModifier struct{}

func (storedSecretKeysModifier) Description(context.Context) string {
	return "Keeps the stored secret keys unless secret_config_wo is sent again."
}

func (m storedSecretKeysModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (storedSecretKeysModifier) PlanModifySet(ctx context.Context, req planmodifier.SetRequest, resp *planmodifier.SetResponse) {
	if req.StateValue.IsNull() || !req.PlanValue.IsUnknown() {
		return
	}
	var planned, prior types.Int64
	var secrets types.Map
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("secret_config_wo_version"), &planned)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("secret_config_wo_version"), &prior)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secret_config_wo"), &secrets)...)
	if resp.Diagnostics.HasError() || rewritesSecrets(planned, prior, !secrets.IsNull()) {
		return
	}
	resp.PlanValue = req.StateValue
}

// rewritesSecrets reports whether an update sends the write-only secrets: when they are set and
// their version changed.
func rewritesSecrets(planned, prior types.Int64, secretsSet bool) bool {
	return secretsSet && !planned.Equal(prior)
}

// writeOnlySecrets returns the write-only secrets in config, or nil when there are none. Write-only
// values are only in the configuration, never in the plan.
func writeOnlySecrets(ctx context.Context, config tfsdk.Config) (map[string]string, diag.Diagnostics) {
	var secrets types.Map
	diags := config.GetAttribute(ctx, path.Root("secret_config_wo"), &secrets)
	if diags.HasError() || secrets.IsNull() {
		return nil, diags
	}
	out := map[string]string{}
	diags.Append(secrets.ElementsAs(ctx, &out, false)...)
	return out, diags
}

// integrationConfigInput converts the planned config to the values KeeperHub stores, with "true"
// and "false" as booleans. It returns nil for a null config.
func integrationConfigInput(ctx context.Context, config types.Map) (map[string]any, diag.Diagnostics) {
	if config.IsNull() {
		return nil, nil
	}
	values := map[string]string{}
	diags := config.ElementsAs(ctx, &values, false)
	out := make(map[string]any, len(values))
	for key, value := range values {
		switch value {
		case "true":
			out[key] = true
		case "false":
			out[key] = false
		default:
			out[key] = value
		}
	}
	return out, diags
}

// configString converts a stored config value to its Terraform string, or reports false for a null.
func configString(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v), true
		}
		return string(raw), true
	}
}

// removedKeys returns the keys of before that after does not have, sorted.
func removedKeys(before map[string]attr.Value, after map[string]any) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[key]; !ok {
			out = append(out, key)
		}
	}
	return out
}
