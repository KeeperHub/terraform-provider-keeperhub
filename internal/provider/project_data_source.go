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
	_ datasource.DataSource                     = (*projectDataSource)(nil)
	_ datasource.DataSourceWithConfigure        = (*projectDataSource)(nil)
	_ datasource.DataSourceWithConfigValidators = (*projectDataSource)(nil)
)

type projectDataSource struct {
	data *providerData
}

type projectDataSourceModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Description    types.String `tfsdk:"description"`
	Color          types.String `tfsdk:"color"`
	OrganizationID types.String `tfsdk:"organization_id"`
	WorkflowCount  types.Int64  `tfsdk:"workflow_count"`
	CreatedAt      types.String `tfsdk:"created_at"`
	UpdatedAt      types.String `tfsdk:"updated_at"`
}

// NewProjectDataSource returns the keeperhub_project data source.
func NewProjectDataSource() datasource.DataSource {
	return &projectDataSource{}
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up one KeeperHub project of the organization, by id or by exact name. " +
			"Looking up by a name that no project or several projects have is an error.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "KeeperHub identifier of the project. Set exactly one of id and name.",
				Optional:    true,
				Computed:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"name": schema.StringAttribute{
				Description: "Exact name of the project, including letter case. Set exactly one of id and name.",
				Optional:    true,
				Computed:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"description": schema.StringAttribute{
				Description: "Description of the project, or null when it has none.",
				Computed:    true,
			},
			"color": schema.StringAttribute{
				Description: "Colour of the project in the KeeperHub app, as #RRGGBB.",
				Computed:    true,
			},
			"organization_id": schema.StringAttribute{
				Description: "Organization the project belongs to.",
				Computed:    true,
			},
			"workflow_count": schema.Int64Attribute{
				Description: "Number of workflows in the project.",
				Computed:    true,
			},
			"created_at": schema.StringAttribute{
				Description: "When the project was created, as an RFC 3339 timestamp.",
				Computed:    true,
			},
			"updated_at": schema.StringAttribute{
				Description: "When the project was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (d *projectDataSource) ConfigValidators(_ context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *projectDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var config projectDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, d.data.ReadTimeout)
	defer cancel()

	var project *keeperhub.ProjectDetail
	if !config.ID.IsNull() {
		got, err := d.data.Client.GetProject(ctx, config.ID.ValueString())
		if err != nil {
			addAPIError(&resp.Diagnostics, "Unable to read KeeperHub project", err,
				"No project with id "+config.ID.ValueString()+" exists in the organization.")
			return
		}
		project = got
	} else {
		projects, err := d.data.Client.ListProjects(ctx)
		if err != nil {
			addAPIError(&resp.Diagnostics, "Unable to list KeeperHub projects", err,
				"KeeperHub has no projects endpoint here. Check that host points at a KeeperHub server.")
			return
		}
		found, problem := findByName(projects, config.Name.ValueString(), "project",
			func(p keeperhub.ProjectDetail) string { return p.Name },
			func(p keeperhub.ProjectDetail) string { return p.ID })
		if problem != "" {
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Unable to find one KeeperHub project", problem)
			return
		}
		project = &found
	}

	state := projectDataSourceModel{
		ID:             types.StringValue(project.ID),
		Name:           types.StringValue(project.Name),
		Description:    types.StringPointerValue(project.Description),
		Color:          types.StringPointerValue(project.Color),
		OrganizationID: types.StringValue(project.OrganizationID),
		WorkflowCount:  types.Int64Value(int64(project.WorkflowCount)),
		CreatedAt:      types.StringValue(project.CreatedAt),
		UpdatedAt:      types.StringValue(project.UpdatedAt),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
