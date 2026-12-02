package provider

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	// The server trims names and descriptions, so untrimmed text would never match the saved value.
	trimmedTextPattern = regexp.MustCompile(`^\S(?s:.*\S)?$`)
	hexColorPattern    = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

// trimmedText accepts a non-empty string with no leading or trailing whitespace.
func trimmedText() validator.String {
	return stringvalidator.RegexMatches(trimmedTextPattern, "must not be empty or start or end with whitespace")
}

// hexColor accepts a #RRGGBB colour.
func hexColor() validator.String {
	return stringvalidator.RegexMatches(hexColorPattern, `must be a hex colour such as "#4A90D9"`)
}

// findByName returns the one item named exactly name. When none or several match, problem is a
// sentence explaining why, with kind (such as "project") naming the object.
func findByName[T any](items []T, name, kind string, nameOf, idOf func(T) string) (found T, problem string) {
	var matches []T
	for _, item := range items {
		if nameOf(item) == name {
			matches = append(matches, item)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], ""
	case 0:
		return found, fmt.Sprintf("No %s is named %q. Names are matched exactly, including letter case.", kind, name)
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, idOf(m))
		}
		return found, fmt.Sprintf("%d %ss are named %q (ids %s). Look it up by id instead.",
			len(matches), kind, name, strings.Join(ids, ", "))
	}
}

// knownString returns a pointer to v's value, or nil when v is null or unknown.
func knownString(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	return v.ValueStringPointer()
}
