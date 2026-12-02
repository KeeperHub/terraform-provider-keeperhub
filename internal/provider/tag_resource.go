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
	_ resource.Resource                = (*tagResource)(nil)
	_ resource.ResourceWithConfigure   = (*tagResource)(nil)
	_ resource.ResourceWithImportState = (*tagResource)(nil)
)

type tagResource struct {
	data *providerData
}

type tagResourceModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Color          types.String `tfsdk:"color"`
	OrganizationID types.String `tfsdk:"organization_id"`
	CreatedAt      types.String `tfsdk:"created_at"`
	UpdatedAt      types.String `tfsdk:"updated_at"`
}

func (m *tagResourceModel) fill(t keeperhub.Tag) {
	m.ID = types.StringValue(t.ID)
	m.Name = types.StringValue(t.Name)
	m.Color = types.StringValue(t.Color)
	m.OrganizationID = types.StringValue(t.OrganizationID)
	m.CreatedAt = types.StringValue(t.CreatedAt)
	m.UpdatedAt = types.StringValue(t.UpdatedAt)
}

// NewTagResource returns the keeperhub_tag resource.
func NewTagResource() resource.Resource {
	return &tagResource{}
}

func (r *tagResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tag"
}

func (r *tagResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a KeeperHub tag, a label for workflows within the organization. " +
			"Destroying a tag does not delete the workflows it labels; they become untagged. " +
			"KeeperHub keeps no version of a tag, so an apply overwrites a change made in the app " +
			"after the plan.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "KeeperHub identifier of the tag.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Description: "Name of the tag. Names do not have to be unique, and must not start or " +
					"end with whitespace.",
				Required:   true,
				Validators: []validator.String{trimmedText()},
			},
			"color": schema.StringAttribute{
				Description: "Colour of the tag in the KeeperHub app, as #RRGGBB. When left out, " +
					"KeeperHub picks one from its palette, and later leaving it out keeps the current colour.",
				Optional:      true,
				Computed:      true,
				Validators:    []validator.String{hexColor()},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"organization_id": schema.StringAttribute{
				Description:   "Organization the tag belongs to: the organization of the API key.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{
				Description:   "When the tag was created, as an RFC 3339 timestamp.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Description: "When the tag was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (r *tagResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *tagResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan tagResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	created, err := r.data.Client.CreateTag(ctx, keeperhub.TagInput{
		Name:  plan.Name.ValueStringPointer(),
		Color: knownString(plan.Color),
	})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to create KeeperHub tag", err,
			"KeeperHub has no tags endpoint here. Check that host points at a KeeperHub server.")
		return
	}
	tflog.Debug(ctx, "Created KeeperHub tag", map[string]any{"tag_id": created.ID})

	plan.fill(*created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *tagResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state tagResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	tag, err := r.data.Client.GetTag(ctx, state.ID.ValueString())
	if keeperhub.IsNotFound(err) {
		tflog.Info(ctx, "KeeperHub tag no longer exists, removing it from state",
			map[string]any{"tag_id": state.ID.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub tag", err, "")
		return
	}

	state.fill(tag.Tag)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *tagResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan tagResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	updated, err := r.data.Client.UpdateTag(ctx, plan.ID.ValueString(), keeperhub.TagInput{
		Name:  plan.Name.ValueStringPointer(),
		Color: knownString(plan.Color),
	})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to update KeeperHub tag", err,
			"The tag no longer exists on KeeperHub. Refresh and plan again to create it.")
		return
	}

	plan.fill(*updated)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *tagResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state tagResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	err := r.data.Client.DeleteTag(ctx, state.ID.ValueString())
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete KeeperHub tag", err, "")
	}
}

func (r *tagResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
