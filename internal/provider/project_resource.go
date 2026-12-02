package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/keeperhub/keeperhub-go"
)

var (
	_ resource.Resource                = (*projectResource)(nil)
	_ resource.ResourceWithConfigure   = (*projectResource)(nil)
	_ resource.ResourceWithImportState = (*projectResource)(nil)
)

type projectResource struct {
	data *providerData
}

type projectResourceModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Description    types.String `tfsdk:"description"`
	Color          types.String `tfsdk:"color"`
	OrganizationID types.String `tfsdk:"organization_id"`
	CreatedAt      types.String `tfsdk:"created_at"`
	UpdatedAt      types.String `tfsdk:"updated_at"`
}

func (m *projectResourceModel) fill(p keeperhub.Project) {
	m.ID = types.StringValue(p.ID)
	m.Name = types.StringValue(p.Name)
	m.Description = types.StringPointerValue(p.Description)
	m.Color = types.StringPointerValue(p.Color)
	m.OrganizationID = types.StringValue(p.OrganizationID)
	m.CreatedAt = types.StringValue(p.CreatedAt)
	m.UpdatedAt = types.StringValue(p.UpdatedAt)
}

// NewProjectResource returns the keeperhub_project resource.
func NewProjectResource() resource.Resource {
	return &projectResource{}
}

func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a KeeperHub project, which groups workflows within the organization. " +
			"Destroying a project does not delete its workflows; they stay in the organization " +
			"without a project. KeeperHub keeps no version of a project, so an apply overwrites " +
			"a change made in the app after the plan.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "KeeperHub identifier of the project.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Description: "Name of the project. Names do not have to be unique, and must not start " +
					"or end with whitespace.",
				Required:   true,
				Validators: []validator.String{trimmedText()},
			},
			"description": schema.StringAttribute{
				Description: "Description of the project. Leave it out for no description.",
				Optional:    true,
				Validators:  []validator.String{trimmedText()},
			},
			"color": schema.StringAttribute{
				Description: "Colour of the project in the KeeperHub app, as #RRGGBB. When left out, " +
					"KeeperHub picks one from its palette, and later leaving it out keeps the current colour.",
				Optional:      true,
				Computed:      true,
				Validators:    []validator.String{hexColor()},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"organization_id": schema.StringAttribute{
				Description:   "Organization the project belongs to: the organization of the API key.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{
				Description:   "When the project was created, as an RFC 3339 timestamp.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Description: "When the project was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan projectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	created, err := r.data.Client.CreateProject(ctx, keeperhub.ProjectInput{
		Name:        plan.Name.ValueStringPointer(),
		Description: knownString(plan.Description),
		Color:       knownString(plan.Color),
	})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to create KeeperHub project", err,
			"KeeperHub has no projects endpoint here. Check that host points at a KeeperHub server.")
		return
	}
	tflog.Debug(ctx, "Created KeeperHub project", map[string]any{"project_id": created.ID})

	plan.fill(*created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state projectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	project, err := r.data.Client.GetProject(ctx, state.ID.ValueString())
	if keeperhub.IsNotFound(err) {
		tflog.Info(ctx, "KeeperHub project no longer exists, removing it from state",
			map[string]any{"project_id": state.ID.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub project", err, "")
		return
	}

	state.fill(project.Project)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan projectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	// An empty description clears it on the server.
	description := plan.Description.ValueString()
	updated, err := r.data.Client.UpdateProject(ctx, plan.ID.ValueString(), keeperhub.ProjectInput{
		Name:        plan.Name.ValueStringPointer(),
		Description: &description,
		Color:       knownString(plan.Color),
	})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to update KeeperHub project", err,
			"The project no longer exists on KeeperHub. Refresh and plan again to create it.")
		return
	}

	plan.fill(*updated)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state projectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	err := r.data.Client.DeleteProject(ctx, state.ID.ValueString())
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete KeeperHub project", err, "")
	}
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
