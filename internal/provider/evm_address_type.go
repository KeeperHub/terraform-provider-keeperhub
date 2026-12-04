package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

var (
	_ basetypes.StringTypable                    = evmAddressType{}
	_ basetypes.StringValuableWithSemanticEquals = evmAddress{}

	evmAddressPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
)

// evmAddressType is a string holding an EVM address, where addresses that differ only in letter
// case are equal, since KeeperHub stores them in lower case.
type evmAddressType struct {
	basetypes.StringType
}

func (t evmAddressType) Equal(o attr.Type) bool {
	other, ok := o.(evmAddressType)
	return ok && t.StringType.Equal(other.StringType)
}

func (t evmAddressType) String() string {
	return "evmAddressType"
}

func (t evmAddressType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return evmAddress{StringValue: in}, nil
}

func (t evmAddressType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	value, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	str, ok := value.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T", value)
	}
	return evmAddress{StringValue: str}, nil
}

func (t evmAddressType) ValueType(context.Context) attr.Value {
	return evmAddress{}
}

// evmAddress is a value of evmAddressType.
type evmAddress struct {
	basetypes.StringValue
}

func (v evmAddress) Equal(o attr.Value) bool {
	other, ok := o.(evmAddress)
	return ok && v.StringValue.Equal(other.StringValue)
}

func (v evmAddress) Type(context.Context) attr.Type {
	return evmAddressType{}
}

// StringSemanticEquals keeps the configured letter case when KeeperHub returns the address in lower case.
func (v evmAddress) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	other, ok := newValuable.(evmAddress)
	if !ok {
		diags.AddError("Semantic equality check error",
			fmt.Sprintf("Expected an EVM address value, got %T. This is a bug in the provider.", newValuable))
		return false, diags
	}
	return strings.EqualFold(v.ValueString(), other.ValueString()), diags
}

// evmAddressValue returns s as an EVM address value.
func evmAddressValue(s string) evmAddress {
	return evmAddress{StringValue: basetypes.NewStringValue(s)}
}

// evmAddressFormat accepts 0x followed by 40 hexadecimal digits.
func evmAddressFormat() validator.String {
	return stringvalidator.RegexMatches(evmAddressPattern, "must be an EVM address: 0x followed by 40 hexadecimal digits")
}
