package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/keeperhub/keeperhub-go"
)

// integrationsNotFound explains a 404 from the integrations list.
const integrationsNotFound = "KeeperHub has no integrations endpoint here. Check that host points at a KeeperHub server."

var (
	_ datasource.DataSource              = (*integrationDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*integrationDataSource)(nil)
)

type integrationDataSource struct {
	data *providerData
}

type integrationDataSourceModel struct {
	Type      types.String `tfsdk:"type"`
	Name      types.String `tfsdk:"name"`
	ID        types.String `tfsdk:"id"`
	IsManaged types.Bool   `tfsdk:"is_managed"`
	Address   types.String `tfsdk:"address"`
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
}

// NewIntegrationDataSource returns the keeperhub_integration data source.
func NewIntegrationDataSource() datasource.DataSource {
	return &integrationDataSource{}
}

func (d *integrationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration"
}

func (d *integrationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up one KeeperHub integration (a stored connection to an external service, " +
			"such as a Slack workspace or a wallet) by type and exact name, so workflows can refer to it " +
			"by id. Its credentials are never read. Finding no integration, or several with the same " +
			"type and name, is an error.",
		Attributes: map[string]schema.Attribute{
			"type": schema.StringAttribute{
				Description: "Integration type, such as slack, discord, telegram, pagerduty or web3.",
				Required:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"name": schema.StringAttribute{
				Description: "Exact name of the integration, including letter case.",
				Required:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"id": schema.StringAttribute{
				Description: "KeeperHub identifier of the integration.",
				Computed:    true,
			},
			"is_managed": schema.BoolAttribute{
				Description: "Whether the integration was created by connecting the service through its " +
					"sign-in (OAuth) flow in the KeeperHub app. False for integrations entered by hand " +
					"and for the organization's wallet.",
				Computed: true,
			},
			"address": schema.StringAttribute{
				Description: "Wallet address of a web3 integration, EIP-55 checksummed. Null for other types.",
				Computed:    true,
			},
			"created_at": schema.StringAttribute{
				Description: "When the integration was created, as an RFC 3339 timestamp.",
				Computed:    true,
			},
			"updated_at": schema.StringAttribute{
				Description: "When the integration was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (d *integrationDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *integrationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var config integrationDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, d.data.ReadTimeout)
	defer cancel()

	integrations, err := d.data.Client.ListIntegrations(ctx, config.Type.ValueString())
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to list KeeperHub integrations", err, integrationsNotFound)
		return
	}
	found, problem := findByName(integrations, config.Name.ValueString(), config.Type.ValueString()+" integration",
		func(i keeperhub.Integration) string { return i.Name },
		func(i keeperhub.Integration) string { return i.ID })
	if problem != "" {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Unable to find one KeeperHub integration", problem)
		return
	}

	config.ID = types.StringValue(found.ID)
	config.IsManaged = types.BoolValue(found.IsManaged)
	config.Address = types.StringPointerValue(found.Address)
	config.CreatedAt = types.StringValue(found.CreatedAt)
	config.UpdatedAt = types.StringValue(found.UpdatedAt)
	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}
