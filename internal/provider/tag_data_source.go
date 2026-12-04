package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/keeperhub/keeperhub-go"
)

var (
	_ datasource.DataSource                     = (*tagDataSource)(nil)
	_ datasource.DataSourceWithConfigure        = (*tagDataSource)(nil)
	_ datasource.DataSourceWithConfigValidators = (*tagDataSource)(nil)
)

type tagDataSource struct {
	data *providerData
}

type tagDataSourceModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Color          types.String `tfsdk:"color"`
	OrganizationID types.String `tfsdk:"organization_id"`
	WorkflowCount  types.Int64  `tfsdk:"workflow_count"`
	CreatedAt      types.String `tfsdk:"created_at"`
	UpdatedAt      types.String `tfsdk:"updated_at"`
}

// NewTagDataSource returns the keeperhub_tag data source.
func NewTagDataSource() datasource.DataSource {
	return &tagDataSource{}
}

func (d *tagDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tag"
}

func (d *tagDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up one KeeperHub tag of the organization, by id or by exact name. " +
			"Looking up by a name that no tag or several tags have is an error.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "KeeperHub identifier of the tag. Set exactly one of id and name.",
				Optional:    true,
				Computed:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"name": schema.StringAttribute{
				Description: "Exact name of the tag, including letter case. Set exactly one of id and name.",
				Optional:    true,
				Computed:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"color": schema.StringAttribute{
				Description: "Colour of the tag in the KeeperHub app, as #RRGGBB.",
				Computed:    true,
			},
			"organization_id": schema.StringAttribute{
				Description: "Organization the tag belongs to.",
				Computed:    true,
			},
			"workflow_count": schema.Int64Attribute{
				Description: "Number of workflows with the tag.",
				Computed:    true,
			},
			"created_at": schema.StringAttribute{
				Description: "When the tag was created, as an RFC 3339 timestamp.",
				Computed:    true,
			},
			"updated_at": schema.StringAttribute{
				Description: "When the tag was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (d *tagDataSource) ConfigValidators(_ context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *tagDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *tagDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var config tagDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, d.data.ReadTimeout)
	defer cancel()

	var tag *keeperhub.TagDetail
	if !config.ID.IsNull() {
		got, err := d.data.Client.GetTag(ctx, config.ID.ValueString())
		if err != nil {
			addAPIError(&resp.Diagnostics, "Unable to read KeeperHub tag", err,
				"No tag with id "+config.ID.ValueString()+" exists in the organization.")
			return
		}
		tag = got
	} else {
		tags, err := d.data.Client.ListTags(ctx)
		if err != nil {
			addAPIError(&resp.Diagnostics, "Unable to list KeeperHub tags", err,
				"KeeperHub has no tags endpoint here. Check that host points at a KeeperHub server.")
			return
		}
		found, problem := findByName(tags, config.Name.ValueString(), "tag",
			func(t keeperhub.TagDetail) string { return t.Name },
			func(t keeperhub.TagDetail) string { return t.ID })
		if problem != "" {
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Unable to find one KeeperHub tag", problem)
			return
		}
		tag = &found
	}

	state := tagDataSourceModel{
		ID:             types.StringValue(tag.ID),
		Name:           types.StringValue(tag.Name),
		Color:          types.StringValue(tag.Color),
		OrganizationID: types.StringValue(tag.OrganizationID),
		WorkflowCount:  types.Int64Value(int64(tag.WorkflowCount)),
		CreatedAt:      types.StringValue(tag.CreatedAt),
		UpdatedAt:      types.StringValue(tag.UpdatedAt),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
