package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSource              = (*actionSchemaDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*actionSchemaDataSource)(nil)
)

type actionSchemaDataSource struct {
	data *providerData
}

type actionSchemaDataSourceModel struct {
	ActionType          types.String `tfsdk:"action_type"`
	Label               types.String `tfsdk:"label"`
	Description         types.String `tfsdk:"description"`
	Category            types.String `tfsdk:"category"`
	Integration         types.String `tfsdk:"integration"`
	RequiresCredentials types.Bool   `tfsdk:"requires_credentials"`
	RequiredFields      types.Map    `tfsdk:"required_fields"`
	OptionalFields      types.Map    `tfsdk:"optional_fields"`
	OutputFields        types.Map    `tfsdk:"output_fields"`
}

// NewActionSchemaDataSource returns the keeperhub_action_schema data source.
func NewActionSchemaDataSource() datasource.DataSource {
	return &actionSchemaDataSource{}
}

func (d *actionSchemaDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_action_schema"
}

func (d *actionSchemaDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	fieldMap := func(description string) schema.MapAttribute {
		return schema.MapAttribute{
			Description: description + " Each key is a field name and each value reads \"type - description\".",
			ElementType: types.StringType,
			Computed:    true,
		}
	}
	resp.Schema = schema.Schema{
		Description: "Describes one workflow action type: what it does and which fields its step " +
			"takes and returns.",
		Attributes: map[string]schema.Attribute{
			"action_type": schema.StringAttribute{
				Description: "Action type to describe, such as web3.read-contract. Matched exactly.",
				Required:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"label": schema.StringAttribute{
				Description: "Display name of the action.",
				Computed:    true,
			},
			"description": schema.StringAttribute{
				Description: "What the action does.",
				Computed:    true,
			},
			"category": schema.StringAttribute{
				Description: "Category the action is listed under.",
				Computed:    true,
			},
			"integration": schema.StringAttribute{
				Description: "Integration type the action belongs to, such as web3 or discord.",
				Computed:    true,
			},
			"requires_credentials": schema.BoolAttribute{
				Description: "Whether a step of this action needs an integration (connection) to run.",
				Computed:    true,
			},
			"required_fields": fieldMap("Fields a step of this action must set."),
			"optional_fields": fieldMap("Fields a step of this action may set."),
			"output_fields":   fieldMap("Fields the action returns to later steps."),
		},
	}
}

func (d *actionSchemaDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *actionSchemaDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var config actionSchemaDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, d.data.ReadTimeout)
	defer cancel()

	actionType := config.ActionType.ValueString()
	action, err := d.data.Client.GetActionSchema(ctx, actionType)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub action schema", err,
			"KeeperHub has no action type named "+actionType+". Action types are matched exactly, "+
				"such as web3.read-contract.")
		return
	}

	state := actionSchemaDataSourceModel{
		ActionType:          config.ActionType,
		Label:               types.StringValue(action.Label),
		Description:         types.StringValue(action.Description),
		Category:            types.StringValue(action.Category),
		Integration:         types.StringValue(action.Integration),
		RequiresCredentials: types.BoolValue(action.RequiresCredentials),
	}
	for _, f := range []struct {
		target *types.Map
		fields map[string]string
	}{
		{&state.RequiredFields, action.RequiredFields},
		{&state.OptionalFields, action.OptionalFields},
		{&state.OutputFields, action.OutputFields},
	} {
		if f.fields == nil {
			f.fields = map[string]string{}
		}
		value, diags := types.MapValueFrom(ctx, types.StringType, f.fields)
		resp.Diagnostics.Append(diags...)
		*f.target = value
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
