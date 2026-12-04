package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/keeperhub/keeperhub-go"
)

const failureAlertMaxChannels = 20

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

// failureAlertChannelObject is the schema of one failure alert channel.
func failureAlertChannelObject() schema.NestedAttributeObject {
	return schema.NestedAttributeObject{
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
	}
}

// validateFailureAlertChannels refuses a connection and destination listed twice in the channels of config.
func validateFailureAlertChannels(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics) {
	var channels types.Set
	diags.Append(config.GetAttribute(ctx, path.Root("channels"), &channels)...)
	if diags.HasError() || channels.IsNull() || channels.IsUnknown() {
		return
	}
	var items []failureAlertChannelModel
	diags.Append(channels.ElementsAs(ctx, &items, true)...)
	if diags.HasError() {
		return
	}
	seen := make(map[[2]string]bool, len(items))
	for _, c := range items {
		if c.IntegrationID.IsUnknown() || c.Destination.IsUnknown() {
			continue
		}
		key := [2]string{c.IntegrationID.ValueString(), c.Destination.ValueString()}
		if seen[key] {
			diags.AddAttributeError(path.Root("channels"), "Duplicate failure alert channel",
				fmt.Sprintf("Connection %s is listed more than once for destination %q. Each connection "+
					"and destination may appear once.", key[0], key[1]))
			continue
		}
		seen[key] = true
	}
}

// failureAlertChannelInputs converts the channels set to the API's channels, sending the id of
// each channel already saved so KeeperHub does not check it again.
func failureAlertChannelInputs(ctx context.Context, set types.Set, saved []keeperhub.FailureAlertChannel) ([]keeperhub.FailureAlertChannel, diag.Diagnostics) {
	var channels []failureAlertChannelModel
	diags := set.ElementsAs(ctx, &channels, false)
	out := make([]keeperhub.FailureAlertChannel, 0, len(channels))
	for _, c := range channels {
		ch := keeperhub.FailureAlertChannel{
			IntegrationID: c.IntegrationID.ValueString(),
			Destination:   c.Destination.ValueString(),
			Role:          c.Role.ValueString(),
		}
		for _, s := range saved {
			if s.IntegrationID == ch.IntegrationID && s.Destination == ch.Destination {
				ch.ID = s.ID
				break
			}
		}
		out = append(out, ch)
	}
	return out, diags
}

// failureAlertChannelSet converts the API's channels to the channels set.
func failureAlertChannelSet(ctx context.Context, channels []keeperhub.FailureAlertChannel) (types.Set, diag.Diagnostics) {
	models := make([]failureAlertChannelModel, 0, len(channels))
	for _, c := range channels {
		destination := types.StringNull()
		if c.Destination != "" {
			destination = types.StringValue(c.Destination)
		}
		models = append(models, failureAlertChannelModel{
			IntegrationID: types.StringValue(c.IntegrationID),
			Destination:   destination,
			Role:          types.StringValue(c.Role),
		})
	}
	return types.SetValueFrom(ctx, failureAlertChannelType, models)
}

// checkDiscordChannels refuses, before anything is saved, a destination on a Discord channel:
// KeeperHub would drop it, so two such channels on one connection would also be duplicates.
func checkDiscordChannels(ctx context.Context, client *keeperhub.Client, channels []keeperhub.FailureAlertChannel, diags *diag.Diagnostics) {
	withDestination := slices.ContainsFunc(channels, func(c keeperhub.FailureAlertChannel) bool {
		return c.Destination != ""
	})
	if !withDestination {
		return
	}
	discord, err := client.ListIntegrations(ctx, "discord")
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

// savedSetting pairs the planned and saved values of one failure alert setting.
type savedSetting struct {
	name     string
	planned  attr.Value
	saved    attr.Value
	guidance string
}

// recipientsGuidance explains why KeeperHub may save other recipients than the plan's.
const recipientsGuidance = " Every id must belong to a member of the organization: KeeperHub leaves out " +
	"other ids, and adds the owners when no owner or admin on the list can receive email."

// discordGuidance explains why KeeperHub may save other channels than the plan's.
const discordGuidance = " A Discord channel takes no destination, so leave destination out for Discord connections."

// reportSavedDifferently adds an error for each setting KeeperHub saved differently from the plan.
func reportSavedDifferently(settings []savedSetting, diags *diag.Diagnostics) {
	for _, s := range settings {
		if s.planned.IsUnknown() || s.planned.Equal(s.saved) {
			continue
		}
		diags.AddAttributeError(path.Root(s.name), "KeeperHub saved a different failure alert setting", fmt.Sprintf(
			"Terraform planned %s = %s, but KeeperHub saved %s.%s Change the configuration to match "+
				"what KeeperHub saves.", s.name, s.planned, s.saved, s.guidance))
	}
}
