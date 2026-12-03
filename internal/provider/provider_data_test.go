package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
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
			want: []string{"KeeperHub is busy and the retries ran out. Try again shortly.",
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
