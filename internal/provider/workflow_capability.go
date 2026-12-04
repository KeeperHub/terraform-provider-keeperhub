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

// capabilityCheck asks the server once per provider configuration and keeps the first answer,
// including a failure, so a slow or broken server costs one request rather than one per resource.
type capabilityCheck struct {
	once      sync.Once
	supported bool
	failure   diag.Diagnostics
}

// requireWorkflowKeys reports whether the server has the workflow key routes, adding an error
// diagnostic when it does not or cannot be asked.
func (pd *providerData) requireWorkflowKeys(ctx context.Context, diags *diag.Diagnostics) bool {
	check := &pd.workflowKeys
	check.once.Do(func() {
		// The answer is shared, so one caller's cancellation must not become everyone's.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pd.ReadTimeout)
		defer cancel()

		var doc struct {
			Paths map[string]json.RawMessage `json:"paths"`
		}
		_, err := pd.Client.DoJSON(ctx, http.MethodGet, "/api/openapi", nil, &doc)
		switch {
		case err != nil && !keeperhub.IsNotFound(err):
			addAPIError(&check.failure, "Unable to check the KeeperHub server's features", err, "")
			return
		case err == nil:
			_, check.supported = doc.Paths[workflowKeysRoute]
		}
		if !check.supported {
			check.failure.AddError("Workflow keys are not supported",
				"This KeeperHub server does not support workflow keys yet, which keeperhub_workflow needs. "+
					"Upgrade the server, or point host at one that supports them.")
		}
	})
	diags.Append(check.failure...)
	return check.supported
}
