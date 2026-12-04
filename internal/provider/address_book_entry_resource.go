package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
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

const addressBookNotFound = "The address book entry no longer exists on KeeperHub. Refresh and plan again to create it."

var (
	_ resource.Resource                = (*addressBookEntryResource)(nil)
	_ resource.ResourceWithConfigure   = (*addressBookEntryResource)(nil)
	_ resource.ResourceWithImportState = (*addressBookEntryResource)(nil)
)

type addressBookEntryResource struct {
	data *providerData
}

type addressBookEntryModel struct {
	ID        types.String `tfsdk:"id"`
	Label     types.String `tfsdk:"label"`
	Address   evmAddress   `tfsdk:"address"`
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
}

func (m *addressBookEntryModel) fill(e keeperhub.AddressBookEntry) {
	m.ID = types.StringValue(e.ID)
	m.Label = types.StringValue(e.Label)
	m.Address = evmAddressValue(e.Address)
	m.CreatedAt = types.StringValue(e.CreatedAt)
	m.UpdatedAt = types.StringValue(e.UpdatedAt)
}

// NewAddressBookEntryResource returns the keeperhub_address_book_entry resource.
func NewAddressBookEntryResource() resource.Resource {
	return &addressBookEntryResource{}
}

func (r *addressBookEntryResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_address_book_entry"
}

func (r *addressBookEntryResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an entry of the organization's address book: an EVM address with a label, " +
			"shown in place of the address across the KeeperHub app. Each address may appear once in " +
			"the address book. KeeperHub keeps no version of an entry, so an apply overwrites a change " +
			"made in the app after the plan.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "KeeperHub identifier of the entry.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"label": schema.StringAttribute{
				Description: "Name shown for the address. Labels do not have to be unique, and must not " +
					"start or end with whitespace.",
				Required:   true,
				Validators: []validator.String{trimmedText()},
			},
			"address": schema.StringAttribute{
				Description: "EVM address, as 0x followed by 40 hexadecimal digits. An address in mixed " +
					"case must carry a valid EIP-55 checksum, which KeeperHub checks. KeeperHub stores it " +
					"in lower case and the state keeps the configured letter case, so the stored form " +
					"never shows as a change. Changing only the letter case in the configuration, or " +
					"importing an entry whose configuration uses mixed case, shows an update that saves " +
					"nothing new.",
				CustomType: evmAddressType{},
				Required:   true,
				Validators: []validator.String{evmAddressFormat()},
			},
			"created_at": schema.StringAttribute{
				Description:   "When the entry was created, as an RFC 3339 timestamp.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Description: "When the entry was last changed, as an RFC 3339 timestamp.",
				Computed:    true,
			},
		},
	}
}

func (r *addressBookEntryResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *addressBookEntryResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan addressBookEntryModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	created, err := r.data.Client.CreateAddressBookEntry(ctx, keeperhub.AddressBookInput{
		Label:   plan.Label.ValueStringPointer(),
		Address: plan.Address.ValueStringPointer(),
	})
	if err != nil {
		r.addWriteError(ctx, &resp.Diagnostics, "Unable to create KeeperHub address book entry", err,
			plan.Address.ValueString(), "KeeperHub has no address book endpoint here. Check that host points at a KeeperHub server.")
		return
	}
	tflog.Debug(ctx, "Created KeeperHub address book entry", map[string]any{"address_book_entry_id": created.ID})

	plan.fill(*created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *addressBookEntryResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state addressBookEntryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.ReadTimeout)
	defer cancel()

	entry, err := r.data.Client.GetAddressBookEntry(ctx, state.ID.ValueString())
	if keeperhub.IsNotFound(err) {
		removeDeleted(ctx, resp, "address book entry", state.ID.ValueString(), "it was")
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read KeeperHub address book entry", err, "")
		return
	}

	state.fill(*entry)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *addressBookEntryResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var plan, state addressBookEntryModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	in := keeperhub.AddressBookInput{Label: plan.Label.ValueStringPointer()}
	// A change of letter case alone would store the same address again.
	if !strings.EqualFold(plan.Address.ValueString(), state.Address.ValueString()) {
		in.Address = plan.Address.ValueStringPointer()
	}
	updated, err := r.data.Client.UpdateAddressBookEntry(ctx, plan.ID.ValueString(), in)
	if err != nil {
		r.addWriteError(ctx, &resp.Diagnostics, "Unable to update KeeperHub address book entry", err,
			plan.Address.ValueString(), addressBookNotFound)
		return
	}

	plan.fill(*updated)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *addressBookEntryResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil {
		addNotConfiguredError(&resp.Diagnostics)
		return
	}
	var state addressBookEntryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, r.data.WriteTimeout)
	defer cancel()

	err := r.data.Client.DeleteAddressBookEntry(ctx, state.ID.ValueString())
	if err != nil && !keeperhub.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete KeeperHub address book entry", err, "")
	}
}

func (r *addressBookEntryResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// addWriteError reports a failed create or update. A 409 means another entry holds the address;
// the error names it when the address book can be read.
func (r *addressBookEntryResource) addWriteError(ctx context.Context, diags *diag.Diagnostics, summary string, err error,
	address, notFound string,
) {
	if !keeperhub.IsConflict(err) {
		addAPIError(diags, summary, err, notFound)
		return
	}
	holder := "Another entry"
	if entries, listErr := r.data.Client.ListAddressBookEntries(ctx); listErr == nil {
		for _, e := range entries {
			if strings.EqualFold(e.Address, address) {
				holder = fmt.Sprintf("Entry %s (%q)", e.ID, e.Label)
				break
			}
		}
	}
	diags.AddAttributeError(path.Root("address"), "Address already in the address book", fmt.Sprintf(
		"%s already holds %s, and each address may appear once in the address book. Change this "+
			"address, remove the other entry, or import it into Terraform instead.", holder, address))
}
