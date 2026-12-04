package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/keeperhub/keeperhub-go"
)

// providerData is what Configure hands to every resource and data source.
type providerData struct {
	Client *keeperhub.Client
	// ReadTimeout bounds one read of a data source or resource.
	ReadTimeout time.Duration
	// WriteTimeout bounds one create, update or delete.
	WriteTimeout time.Duration

	workflowKeys capabilityCheck
}

// providerDataFrom extracts the providerData given to a resource or data source Configure.
// It returns nil without a diagnostic when the provider is not configured yet.
func providerDataFrom(data any, diags *diag.Diagnostics) *providerData {
	if data == nil {
		return nil
	}
	pd, ok := data.(*providerData)
	if !ok {
		diags.AddError(
			"Unexpected provider data",
			fmt.Sprintf("Expected *providerData, got %T. This is a bug in the provider.", data),
		)
		return nil
	}
	return pd
}

// addNotConfiguredError reports a read or write attempted before the provider could be configured.
func addNotConfiguredError(diags *diag.Diagnostics) {
	diags.AddError(
		"KeeperHub provider is not configured",
		"The provider configuration depends on values that are not known yet, so this cannot run "+
			"during this plan. Apply the resources it depends on first.",
	)
}

// removeDeleted drops a resource from state on a read that found its object deleted outside
// Terraform, and warns, so the next plan's create is not a surprise. removed is the subject and
// verb of what left state, such as "it was".
func removeDeleted(ctx context.Context, resp *resource.ReadResponse, kind, id, removed string) {
	resp.Diagnostics.AddWarning(
		"KeeperHub "+kind+" no longer exists",
		fmt.Sprintf("The %s %s no longer exists, so %s removed from state.", kind, id, removed),
	)
	resp.State.RemoveResource(ctx)
}

// addAPIError appends a diagnostic for err, the result of the operation named by summary,
// such as "Unable to list KeeperHub chains". notFound explains a 404 in the caller's terms.
func addAPIError(diags *diag.Diagnostics, summary string, err error, notFound string) {
	var apiErr *keeperhub.APIError
	var decodeErr *keeperhub.DecodeError

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		diags.AddError(summary, "The request to KeeperHub timed out: "+err.Error())
	case errors.Is(err, context.Canceled):
		diags.AddError(summary, "The request to KeeperHub was cancelled: "+err.Error())
	case errors.As(err, &apiErr):
		diags.AddError(summary, describeAPIError(apiErr, notFound))
	case errors.As(err, &decodeErr):
		diags.AddError(summary, fmt.Sprintf(
			"KeeperHub answered HTTP %d with a body the provider could not read (%v). "+
				"Check that host points at a KeeperHub server.", decodeErr.StatusCode, decodeErr.Err))
	default:
		diags.AddError(summary, "Could not reach KeeperHub: "+err.Error())
	}
}

// describeAPIError explains a non-2xx response, keeping its status, code and request id.
func describeAPIError(e *keeperhub.APIError, notFound string) string {
	var lead string
	switch e.StatusCode {
	case http.StatusUnauthorized:
		lead = "KeeperHub rejected the API key. Check api_key or " + envAPIKey + "."
	case http.StatusForbidden:
		lead = "The API key is not allowed to do this, or an access proxy in front of the host refused " +
			"the request (check headers or the Cloudflare Access settings)."
	case http.StatusNotFound:
		lead = notFound
	case http.StatusServiceUnavailable:
		lead = "KeeperHub is busy. Try again shortly."
	case http.StatusConflict, http.StatusPreconditionFailed:
		lead = "The object changed on KeeperHub, outside Terraform, after Terraform last read it, so " +
			"KeeperHub refused this change. Refresh and plan again."
	default:
		lead = "KeeperHub returned an error."
	}

	detail := fmt.Sprintf("%s\n\nHTTP %d: %s", lead, e.StatusCode, e.Message)
	if e.Code != "" {
		detail += "\nError code: " + e.Code
	}
	if e.Hint != "" {
		detail += "\nHint: " + e.Hint
	}
	if e.RequestID != "" {
		detail += "\nRequest ID: " + e.RequestID
	}
	return detail
}
