package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/keeperhub/keeperhub-go"
)

var (
	_ datasource.DataSource                   = (*workflowDataSource)(nil)
	_ datasource.DataSourceWithConfigure      = (*workflowDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*workflowDataSource)(nil)
)

type workflowDataSource struct {
	data *providerData
}

// NewWorkflowDataSource returns the keeperhub_workflow data source.
func NewWorkflowDataSource() datasource.DataSource {
	return &workflowDataSource{}
}

func (d *workflowDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workflow"
}

func (d *workflowDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	computed := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Computed: true}
	}
	resp.Schema = schema.Schema{
		Description: "Reads a KeeperHub workflow by its key or its ID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: descWorkflowID + " Set exactly one of key and id.",
				Optional:    true,
				Computed:    true,
			},
			"key": schema.StringAttribute{
				Description: descWorkflowKey + " Set exactly one of key and id.",
				Optional:    true,
				Computed:    true,
				Validators:  []validator.String{workflowKeyValidator{}},
			},
			"name":        computed(descWorkflowName),
			"description": computed(descWorkflowDescription),
			"enabled": schema.BoolAttribute{
				Description: descWorkflowEnabled,
				Computed:    true,
			},
			"project_id": computed(descWorkflowProjectID),
			"tag_id":     computed(descWorkflowTagID),
			"definition": schema.StringAttribute{
				Description: descWorkflowDefinition,
				Computed:    true,
				CustomType:  definitionType{},
			},
			"etag":            computed(descWorkflowETag),
			"content_hash":    computed(descWorkflowContentHash),
			"workflow_type":   computed(descWorkflowType),
			"created_at":      computed(descWorkflowCreatedAt),
			"updated_at":      computed(descWorkflowUpdatedAt),
			"disabled_reason": computed(descWorkflowDisabledReason),
			"is_listed": schema.BoolAttribute{
				Description: descWorkflowIsListed,
				Computed:    true,
			},
			"listed_slug": computed(descWorkflowListedSlug),
			"price_usdc_per_call": schema.StringAttribute{
				Description: descWorkflowPrice,
				Computed:    true,
				CustomType:  decimalType{},
			},
			"input_schema": schema.StringAttribute{
				Description: descWorkflowInputSchema,
				Computed:    true,
				CustomType:  jsontypes.NormalizedType{},
			},
		},
	}
}

func (d *workflowDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *workflowDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var config workflowModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.Key.IsUnknown() || config.ID.IsUnknown() {
		return
	}
	if config.Key.IsNull() == config.ID.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("key"), "Invalid workflow lookup",
			"Set exactly one of key and id.")
	}
}

func (d *workflowDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var config workflowModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || !d.data.requireWorkflowKeys(ctx, &resp.Diagnostics) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, d.data.ReadTimeout)
	defer cancel()

	var (
		w        *keeperhub.Workflow
		err      error
		notFound string
	)
	if !config.Key.IsNull() {
		w, err = d.data.Client.GetWorkflowByKey(ctx, config.Key.ValueString())
		notFound = fmt.Sprintf("No live KeeperHub workflow holds the key %q.", config.Key.ValueString())
	} else {
		w, err = d.data.Client.GetWorkflow(ctx, config.ID.ValueString())
		notFound = fmt.Sprintf("No live KeeperHub workflow has the ID %q.", config.ID.ValueString())
	}
	if err == nil && w.Meta.DeletedAt != nil {
		resp.Diagnostics.AddError("Unable to read the KeeperHub workflow", notFound+" It was deleted.")
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read the KeeperHub workflow", err, notFound)
		return
	}

	var state workflowModel
	state.setFromServer(w, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
