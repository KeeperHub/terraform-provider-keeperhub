package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/keeperhub/keeperhub-go"
)

// Attribute descriptions shared by the workflow resource and data source.
const (
	descWorkflowID  = "KeeperHub identifier of the workflow."
	descWorkflowKey = "Stable name of the workflow, unique among the organization's workflows, such as " +
		"`payments/settle-invoices`. Use 1 to 128 of a-z, 0-9, `.`, `_`, `/` and `-`, starting with a " +
		"letter or digit; no segment between slashes may be empty, `.` or `..`."
	descWorkflowName           = "Display name of the workflow."
	descWorkflowDescription    = "Description of the workflow."
	descWorkflowEnabled        = "Whether the workflow runs on its trigger."
	descWorkflowProjectID      = "ID of the project the workflow belongs to."
	descWorkflowTagID          = "ID of the tag on the workflow."
	descWorkflowDefinition     = "The workflow graph as JSON: an object with `nodes` and `edges` arrays."
	descWorkflowETag           = "Version of the workflow on the server."
	descWorkflowContentHash    = "Server-side hash of the workflow definition."
	descWorkflowType           = "Whether the workflow writes on chain, `read` or `write`, as the server derives it from its actions."
	descWorkflowCreatedAt      = "When the workflow was created, in RFC 3339 format."
	descWorkflowUpdatedAt      = "When the workflow was last changed, in RFC 3339 format."
	descWorkflowDisabledReason = "Why the server turned the workflow off, such as `failure_alert`, or null."
	descWorkflowIsListed       = "Whether the workflow is listed: published at `listed_slug` for agents to call."
	descWorkflowListedSlug     = "Slug a listed workflow is called by, such as `low-balance-alert`. It cannot " +
		"change while the workflow is listed. KeeperHub never frees a slug once a workflow was listed " +
		"under it, even after the workflow is deleted, so a listed workflow that is destroyed and " +
		"created again needs a new slug."
	descWorkflowPrice = "Price of one call to the listed workflow in USDC, as a decimal string such as " +
		"`\"0.05\"`, or null. `\"0\"` is free."
	descWorkflowInputSchema = "JSON schema object of the input a call to the listed workflow takes, or null."
)

// workflowModel holds the attributes the workflow resource and data source share.
type workflowModel struct {
	ID             types.String    `tfsdk:"id"`
	Key            types.String    `tfsdk:"key"`
	Name           types.String    `tfsdk:"name"`
	Description    types.String    `tfsdk:"description"`
	Enabled        types.Bool      `tfsdk:"enabled"`
	ProjectID      types.String    `tfsdk:"project_id"`
	TagID          types.String    `tfsdk:"tag_id"`
	Definition     definitionValue `tfsdk:"definition"`
	ETag           types.String    `tfsdk:"etag"`
	ContentHash    types.String    `tfsdk:"content_hash"`
	WorkflowType   types.String    `tfsdk:"workflow_type"`
	CreatedAt      types.String    `tfsdk:"created_at"`
	UpdatedAt      types.String    `tfsdk:"updated_at"`
	DisabledReason types.String    `tfsdk:"disabled_reason"`

	IsListed         types.Bool           `tfsdk:"is_listed"`
	ListedSlug       types.String         `tfsdk:"listed_slug"`
	PriceUSDCPerCall decimalValue         `tfsdk:"price_usdc_per_call"`
	InputSchema      jsontypes.Normalized `tfsdk:"input_schema"`
}

// setFromServer copies every attribute from a workflow the server returned.
func (m *workflowModel) setFromServer(w *keeperhub.Workflow, diags *diag.Diagnostics) {
	text, err := definitionText(w.Nodes, w.Edges)
	if err != nil {
		diags.AddError("Unable to read the KeeperHub workflow", err.Error())
		return
	}
	m.ID = types.StringValue(w.Meta.ID)
	m.Key = types.StringPointerValue(w.Key)
	m.Name = types.StringValue(w.Name)
	m.Description = types.StringPointerValue(w.Description)
	m.Enabled = types.BoolValue(w.Enabled)
	m.ProjectID = types.StringPointerValue(w.ProjectID)
	m.TagID = types.StringPointerValue(w.TagID)
	m.Definition = newDefinitionValue(text)
	m.ETag = types.StringValue(w.Meta.ETag)
	m.ContentHash = types.StringValue(w.Meta.ContentHash)
	m.WorkflowType = types.StringValue(w.Meta.WorkflowType)
	m.CreatedAt = types.StringValue(w.Meta.CreatedAt)
	m.UpdatedAt = types.StringValue(w.Meta.UpdatedAt)
	m.DisabledReason = types.StringPointerValue(w.Meta.DisabledReason)
	m.IsListed = types.BoolValue(w.IsListed)
	m.ListedSlug = types.StringPointerValue(w.ListedSlug)
	m.PriceUSDCPerCall = newDecimalPointerValue(w.PriceUSDCPerCall)
	m.InputSchema = jsonValue(w.InputSchema)
}

// unsetEmptyDescription reads the server's "" description as unset when prior, the value
// Terraform held before, was unset too. The editor saves "" for no description, and Terraform
// would otherwise plan an update whose "" to null change it does not display.
func (m *workflowModel) unsetEmptyDescription(prior types.String) {
	if prior.IsNull() && !m.Description.IsNull() && m.Description.ValueString() == "" {
		m.Description = types.StringNull()
	}
}

// input is the full desired state a PUT by key sends.
func (m *workflowModel) input() (keeperhub.WorkflowInput, error) {
	def, err := parseDefinition(m.Definition.ValueString())
	if err != nil {
		return keeperhub.WorkflowInput{}, err
	}
	return keeperhub.WorkflowInput{
		Name:        m.Name.ValueString(),
		Description: m.Description.ValueStringPointer(),
		Enabled:     m.Enabled.ValueBool(),
		ProjectID:   m.ProjectID.ValueStringPointer(),
		TagID:       m.TagID.ValueStringPointer(),
		Nodes:       def.Nodes,
		Edges:       def.Edges,
	}, nil
}

// sameDesiredState reports whether m and other ask the server for the same workflow.
func (m *workflowModel) sameDesiredState(other *workflowModel) bool {
	return m.samePutState(other) && m.sameListing(other)
}

// samePutState reports whether m and other agree on everything a PUT by key sends, and the key.
func (m *workflowModel) samePutState(other *workflowModel) bool {
	return m.Key.Equal(other.Key) &&
		m.Name.Equal(other.Name) &&
		m.Description.Equal(other.Description) &&
		m.Enabled.Equal(other.Enabled) &&
		m.ProjectID.Equal(other.ProjectID) &&
		m.TagID.Equal(other.TagID) &&
		sameDefinition(m.Definition, other.Definition)
}

// copyServerFields takes the server-owned attributes from other.
func (m *workflowModel) copyServerFields(other *workflowModel) {
	m.ID = other.ID
	m.ETag = other.ETag
	m.ContentHash = other.ContentHash
	m.WorkflowType = other.WorkflowType
	m.CreatedAt = other.CreatedAt
	m.UpdatedAt = other.UpdatedAt
	m.DisabledReason = other.DisabledReason
}

// workflowMatches reports whether the server's workflow already is what in and key ask for.
func workflowMatches(w *keeperhub.Workflow, key string, in keeperhub.WorkflowInput) bool {
	if w.Meta.DeletedAt != nil || w.Key == nil || *w.Key != key || w.Name != in.Name || w.Enabled != in.Enabled ||
		!equalStringPtr(w.Description, in.Description) || !equalStringPtr(w.ProjectID, in.ProjectID) ||
		!equalStringPtr(w.TagID, in.TagID) {
		return false
	}
	equal, err := keeperhub.EqualDefinitions(
		keeperhub.WorkflowDefinition{Nodes: w.Nodes, Edges: w.Edges},
		keeperhub.WorkflowDefinition{Nodes: in.Nodes, Edges: in.Edges},
	)
	return err == nil && equal
}

func equalStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// addWorkflowConflictError reports a 412: the workflow changed after Terraform read it.
func addWorkflowConflictError(diags *diag.Diagnostics, summary string) {
	diags.AddError(summary,
		"The workflow was changed outside Terraform since the last refresh, so Terraform did not "+
			"overwrite it. Run terraform plan again to see the change, then apply.")
}

// addWorkflowWriteError explains a failed create or update, pointing at the attribute at fault.
func addWorkflowWriteError(diags *diag.Diagnostics, summary string, err error) {
	switch {
	case keeperhub.IsNonCanonicalDefinition(err):
		var issues []keeperhub.DefinitionIssue
		if apiErr := (*keeperhub.APIError)(nil); errors.As(err, &apiErr) {
			issues = apiErr.DefinitionIssues()
		}
		if len(issues) == 0 {
			addAPIError(diags, summary, err, "")
			return
		}
		for _, issue := range issues {
			diags.AddAttributeError(path.Root("definition"), summary, describeDefinitionIssue(issue))
		}
	case keeperhub.IsKeyConflict(err):
		diags.AddAttributeError(path.Root("key"), summary,
			"Another KeeperHub workflow already holds this key. Choose another key, or import that "+
				"workflow instead.")
	default:
		addAPIError(diags, summary, err, "The workflow does not exist on KeeperHub.")
	}
}

// describeDefinitionIssue explains one change the server would make to a definition.
func describeDefinitionIssue(issue keeperhub.DefinitionIssue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "At %s: %s (%s).", orRoot(issue.Path), issue.Message, issue.Code)
	if len(issue.Expected) > 0 {
		fmt.Fprintf(&b, " Expected value: %s.", issue.Expected)
	}
	return b.String()
}

// describeDefinitionWarning explains advice about a definition, such as a deprecated action.
func describeDefinitionWarning(warning keeperhub.DefinitionWarning) string {
	var b strings.Builder
	fmt.Fprintf(&b, "At %s: %s (%s).", orRoot(warning.Path), warning.Message, warning.Code)
	if warning.ReplacedBy != nil {
		fmt.Fprintf(&b, " Use %s instead.", *warning.ReplacedBy)
	}
	if warning.Sunset != nil {
		fmt.Fprintf(&b, " It stops working on %s.", *warning.Sunset)
	}
	return b.String()
}

func orRoot(p string) string {
	if p == "" {
		return "the definition"
	}
	return p
}

// workflowKeyValidator checks a key with the SDK's ValidateWorkflowKey.
type workflowKeyValidator struct{}

var _ validator.String = workflowKeyValidator{}

func (workflowKeyValidator) Description(_ context.Context) string {
	return "value must be a valid workflow key"
}

func (v workflowKeyValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (workflowKeyValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if err := keeperhub.ValidateWorkflowKey(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid workflow key",
			strings.TrimPrefix(err.Error(), "keeperhub: "))
	}
}

// nonEmptyString refuses "", which the server either rejects or cannot store; leave the attribute unset instead.
type nonEmptyString struct{}

var _ validator.String = nonEmptyString{}

func (nonEmptyString) Description(_ context.Context) string {
	return "value must not be empty"
}

func (v nonEmptyString) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (nonEmptyString) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Empty value",
			"Set a non-empty value, or leave an optional attribute unset.")
	}
}
