package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var (
	_ datasource.DataSource              = (*chainsDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*chainsDataSource)(nil)
)

type chainsDataSource struct {
	data *providerData
}

type chainsDataSourceModel struct {
	Chains []chainModel `tfsdk:"chains"`
}

type chainModel struct {
	ID        types.String `tfsdk:"id"`
	ChainID   types.Int64  `tfsdk:"chain_id"`
	Name      types.String `tfsdk:"name"`
	Symbol    types.String `tfsdk:"symbol"`
	ChainType types.String `tfsdk:"chain_type"`
	IsTestnet types.Bool   `tfsdk:"is_testnet"`
	IsEnabled types.Bool   `tfsdk:"is_enabled"`
}

// NewChainsDataSource returns the keeperhub_chains data source.
func NewChainsDataSource() datasource.DataSource {
	return &chainsDataSource{}
}

func (d *chainsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_chains"
}

func (d *chainsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists the blockchain networks enabled on the KeeperHub server.",
		Attributes: map[string]schema.Attribute{
			"chains": schema.ListNestedAttribute{
				Description: "Enabled chains, in the order the server returns them.",
				Computed:    true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Description: "KeeperHub identifier of the chain record.",
							Computed:    true,
						},
						"chain_id": schema.Int64Attribute{
							Description: "Numeric chain ID of the network, for example 1 for Ethereum mainnet.",
							Computed:    true,
						},
						"name": schema.StringAttribute{
							Description: "Display name of the network.",
							Computed:    true,
						},
						"symbol": schema.StringAttribute{
							Description: "Symbol of the network's native currency, for example ETH.",
							Computed:    true,
						},
						"chain_type": schema.StringAttribute{
							Description: "Family of the network, for example evm or solana.",
							Computed:    true,
						},
						"is_testnet": schema.BoolAttribute{
							Description: "Whether the network is a testnet.",
							Computed:    true,
						},
						"is_enabled": schema.BoolAttribute{
							Description: "Whether the network is enabled for workflows on this server.",
							Computed:    true,
						},
					},
				},
			},
		},
	}
}

func (d *chainsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *chainsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}

	ctx, cancel := context.WithTimeout(ctx, d.data.ReadTimeout)
	defer cancel()

	chains, err := d.data.Client.ListChains(ctx)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to list KeeperHub chains", err,
			"KeeperHub has no chains endpoint here. Check that host points at a KeeperHub server.")
		return
	}
	tflog.Debug(ctx, "Listed KeeperHub chains", map[string]any{"count": len(chains)})

	state := chainsDataSourceModel{Chains: make([]chainModel, 0, len(chains))}
	for _, c := range chains {
		state.Chains = append(state.Chains, chainModel{
			ID:        types.StringValue(c.ID),
			ChainID:   types.Int64Value(c.ChainID),
			Name:      types.StringValue(c.Name),
			Symbol:    types.StringValue(c.Symbol),
			ChainType: types.StringValue(c.ChainType),
			IsTestnet: types.BoolValue(c.IsTestnet),
			IsEnabled: types.BoolValue(c.IsEnabled),
		})
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
