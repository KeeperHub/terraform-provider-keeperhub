package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/keeperhub/keeperhub-go"
)

// workflowKeysRoute is the OpenAPI path a server lists when it supports workflow keys.
const workflowKeysRoute = "/api/workflows/by-key/{key}"

// capabilityCheck caches whether the server supports a feature once it is known.
type capabilityCheck struct {
	mu        sync.Mutex
	known     bool
	supported bool
}

// requireWorkflowKeys reports whether the server has the workflow key routes, adding an error
// diagnostic when it does not or cannot be asked. The answer is fetched once per configuration.
func (pd *providerData) requireWorkflowKeys(ctx context.Context, diags *diag.Diagnostics) bool {
	check := &pd.workflowKeys
	check.mu.Lock()
	defer check.mu.Unlock()

	if !check.known {
		ctx, cancel := context.WithTimeout(ctx, pd.ReadTimeout)
		defer cancel()

		var doc struct {
			Paths map[string]json.RawMessage `json:"paths"`
		}
		_, err := pd.Client.DoJSON(ctx, http.MethodGet, "/api/openapi", nil, &doc)
		switch {
		case keeperhub.IsNotFound(err):
			check.known, check.supported = true, false
		case err != nil:
			addAPIError(diags, "Unable to check the KeeperHub server's features", err,
				"KeeperHub has no API description here. Check that host points at a KeeperHub server.")
			return false
		default:
			_, ok := doc.Paths[workflowKeysRoute]
			check.known, check.supported = true, ok
		}
	}

	if !check.supported {
		diags.AddError("Workflow keys are not supported",
			"This KeeperHub server does not support workflow keys yet, which keeperhub_workflow needs. "+
				"Upgrade the server, or point host at one that supports them.")
	}
	return check.supported
}
