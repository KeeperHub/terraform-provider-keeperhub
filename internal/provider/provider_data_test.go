package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/keeperhub/keeperhub-go"
)

func TestProviderDataFrom(t *testing.T) {
	t.Parallel()

	var diags diag.Diagnostics
	if pd := providerDataFrom(nil, &diags); pd != nil || diags.HasError() {
		t.Fatalf("nil provider data: got %v and %v, want nil and no diagnostics", pd, diags)
	}

	want := &providerData{}
	if pd := providerDataFrom(want, &diags); pd != want || diags.HasError() {
		t.Fatalf("got %v and %v, want the same providerData", pd, diags)
	}

	if pd := providerDataFrom("not provider data", &diags); pd != nil || !diags.HasError() {
		t.Fatalf("wrong type: got %v and %v, want nil and an error", pd, diags)
	}
	if got := diags.Errors()[0].Detail(); !strings.Contains(got, "string") {
		t.Fatalf("detail = %q, want it to name the type", got)
	}
}

func TestAddAPIError(t *testing.T) {
	t.Parallel()

	apiErr := func(status int, code, message, hint, requestID string) error {
		return fmt.Errorf("wrapped: %w", &keeperhub.APIError{
			StatusCode: status, Code: code, Message: message, Hint: hint, RequestID: requestID,
		})
	}

	cases := map[string]struct {
		err  error
		want []string
	}{
		"server error with code, hint and request id": {
			err: apiErr(500, "internal_error", "internal_error: boom", "retry later", "req_500"),
			want: []string{"KeeperHub returned an error.", "HTTP 500: internal_error: boom",
				"Error code: internal_error", "Hint: retry later", "Request ID: req_500"},
		},
		"unauthorized": {
			err:  apiErr(401, "unauthorized", "unauthorized", "", "req_401"),
			want: []string{"rejected the API key", "HTTP 401", "Request ID: req_401"},
		},
		"forbidden": {
			err:  apiErr(403, "forbidden", "forbidden", "", ""),
			want: []string{"API key is not allowed", "access proxy in front of the host", "Cloudflare Access", "HTTP 403"},
		},
		"not found": {
			err:  apiErr(404, "not_found", "not_found", "", "req_404"),
			want: []string{"Caller says it is gone.", "HTTP 404", "Request ID: req_404"},
		},
		"conflict": {
			err:  apiErr(409, "version_conflict", "version_conflict", "", ""),
			want: []string{"changed on KeeperHub", "HTTP 409", "Error code: version_conflict"},
		},
		"precondition failed": {
			err:  apiErr(412, "", "Precondition Failed", "", ""),
			want: []string{"changed on KeeperHub", "HTTP 412: Precondition Failed"},
		},
		"service unavailable": {
			err: apiErr(503, "", "WRITE_CONTENTION: another write is in progress", "", "req_503"),
			want: []string{"KeeperHub is busy. Try again shortly.",
				"HTTP 503: WRITE_CONTENTION: another write is in progress", "Request ID: req_503"},
		},
		"decode error": {
			err:  &keeperhub.DecodeError{StatusCode: 200, Err: errors.New("invalid character '<'")},
			want: []string{"HTTP 200 with a body the provider could not read", "invalid character", "points at a KeeperHub server"},
		},
		"deadline": {
			err:  fmt.Errorf("sending request: %w", context.DeadlineExceeded),
			want: []string{"timed out", "deadline exceeded"},
		},
		"cancelled": {
			err:  fmt.Errorf("sending request: %w", context.Canceled),
			want: []string{"was cancelled"},
		},
		"transport": {
			err:  errors.New("dial tcp 192.0.2.1:443: connect: connection refused"),
			want: []string{"Could not reach KeeperHub", "connection refused"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var diags diag.Diagnostics
			addAPIError(&diags, "Unable to do the thing", tc.err, "Caller says it is gone.")
			if len(diags.Errors()) != 1 || diags.Errors()[0].Summary() != "Unable to do the thing" {
				t.Fatalf("diagnostics = %v, want one error with the given summary", diags)
			}
			detail := diags.Errors()[0].Detail()
			for _, want := range tc.want {
				if !strings.Contains(detail, want) {
					t.Errorf("detail = %q, want it to contain %q", detail, want)
				}
			}
		})
	}
}

func TestReadWarnsWhenObjectDeleted(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		resource func() fwresource.Resource
		idAttr   string
		id       string
		// summary and detail are empty when the object still exists.
		summary, detail string
	}{
		"project deleted": {NewProjectResource, "id", "proj_gone",
			"KeeperHub project no longer exists",
			"The project proj_gone no longer exists, so it was removed from state."},
		"tag deleted": {NewTagResource, "id", "tag_gone",
			"KeeperHub tag no longer exists",
			"The tag tag_gone no longer exists, so it was removed from state."},
		"workflow deleted": {NewWorkflowFailureAlertResource, "workflow_id", "wf_gone",
			"KeeperHub workflow no longer exists",
			"The workflow wf_gone no longer exists, so its failure alert settings were removed from state."},
		"workflow exists": {resource: NewWorkflowFailureAlertResource, idAttr: "workflow_id", id: "wf_scheduled"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			srv := newFakeServer(t)
			client, err := keeperhub.NewClient(keeperhub.ClientOptions{Host: srv.URL, Token: "kh_test"})
			if err != nil {
				t.Fatal(err)
			}

			r := tc.resource()
			withConfigure, ok := r.(fwresource.ResourceWithConfigure)
			if !ok {
				t.Fatalf("%T does not take provider data", r)
			}
			var configured fwresource.ConfigureResponse
			withConfigure.Configure(ctx, fwresource.ConfigureRequest{
				ProviderData: &providerData{Client: client, ReadTimeout: defaultReadTimeout},
			}, &configured)
			var schema fwresource.SchemaResponse
			r.Schema(ctx, fwresource.SchemaRequest{}, &schema)

			state := tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(ctx), nil)}
			if diags := state.SetAttribute(ctx, path.Root(tc.idAttr), tc.id); diags.HasError() {
				t.Fatalf("building state: %v", diags)
			}
			resp := fwresource.ReadResponse{State: state}
			r.Read(ctx, fwresource.ReadRequest{State: state}, &resp)

			if resp.Diagnostics.HasError() {
				t.Fatalf("read failed: %v", resp.Diagnostics)
			}
			warnings := resp.Diagnostics.Warnings()
			if tc.summary == "" {
				if len(warnings) != 0 || resp.State.Raw.IsNull() {
					t.Fatalf("warnings = %v, state removed = %v; want no warning and the state kept",
						warnings, resp.State.Raw.IsNull())
				}
				return
			}
			if !resp.State.Raw.IsNull() {
				t.Fatal("the deleted object is still in state")
			}
			if len(warnings) != 1 || warnings[0].Summary() != tc.summary || warnings[0].Detail() != tc.detail {
				t.Fatalf("warnings = %v, want one warning %q: %q", warnings, tc.summary, tc.detail)
			}
		})
	}
}
