package provider

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/compare"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/keeperhub/keeperhub-go"
)

const (
	testWorkflowKey  = "acme/low-balance"
	testWorkflowAddr = "keeperhub_workflow.test"
)

// testDefinition is an editor export: a schedule trigger, a balance check and a condition.
// THRESHOLD, OPERATOR and ACTION are replaced by definitionWith.
const testDefinition = `{
  "name": "Exported name, ignored",
  "nodes": [
    {
      "id": "trigger-1",
      "type": "trigger",
      "position": {"x": 100, "y": 100},
      "data": {
        "type": "trigger",
        "label": "Every hour",
        "config": {"triggerType": "Schedule", "scheduleCron": "0 * * * *", "scheduleTimezone": "UTC"},
        "status": "idle"
      }
    },
    {
      "id": "balance-1",
      "type": "action",
      "position": {"x": 100, "y": 250},
      "data": {
        "type": "action",
        "label": "Check balance",
        "config": {"actionType": "ACTION", "network": "1", "address": "0x000000000000000000000000000000000000dEaD"},
        "status": "idle"
      }
    },
    {
      "id": "condition-1",
      "type": "action",
      "position": {"x": 100, "y": 400},
      "data": {
        "type": "action",
        "label": "Balance is low",
        "config": {
          "actionType": "Condition",
          "condition": "{{@balance-1:Check balance.balance}} < THRESHOLD",
          "conditionConfig": {"group": {"id": "g1", "logic": "AND", "rules": [
            {"id": "r1", "leftOperand": "{{@balance-1:Check balance.balance}}", "operator": "OPERATOR", "rightOperand": "THRESHOLD"}
          ]}}
        },
        "status": "idle"
      }
    }
  ],
  "edges": [
    {"id": "e1", "source": "trigger-1", "target": "balance-1"},
    {"id": "e2", "source": "balance-1", "target": "condition-1"}
  ]
}`

// testDefinitionMoved is testDefinition with keys reordered, nodes moved, run status
// changed and editor-only keys added: the same workflow.
const testDefinitionMoved = `{
  "edges": [
    {"target": "balance-1", "source": "trigger-1", "id": "e1", "animated": true},
    {"source": "balance-1", "id": "e2", "target": "condition-1"}
  ],
  "nodes": [
    {
      "data": {
        "config": {"scheduleTimezone": "UTC", "scheduleCron": "0 * * * *", "triggerType": "Schedule"},
        "label": "Every hour",
        "status": "success",
        "type": "trigger"
      },
      "position": {"y": 900, "x": -40},
      "selected": true,
      "type": "trigger",
      "id": "trigger-1"
    },
    {
      "type": "action",
      "id": "balance-1",
      "measured": {"width": 200, "height": 80},
      "data": {
        "label": "Check balance",
        "type": "action",
        "status": "running",
        "config": {"address": "0x000000000000000000000000000000000000dEaD", "network": "1", "actionType": "web3/check-balance"}
      }
    },
    {
      "id": "condition-1",
      "type": "action",
      "position": {"x": 3, "y": 4},
      "data": {
        "config": {
          "conditionConfig": {"group": {"rules": [
            {"rightOperand": "1", "operator": "<", "leftOperand": "{{@balance-1:Check balance.balance}}", "id": "r1"}
          ], "logic": "AND", "id": "g1"}},
          "condition": "{{@balance-1:Check balance.balance}} < 1",
          "actionType": "Condition"
        },
        "type": "action",
        "label": "Balance is low"
      }
    }
  ]
}`

func definitionWith(threshold, operator, action string) string {
	return strings.NewReplacer("THRESHOLD", threshold, "OPERATOR", operator, "ACTION", action).Replace(testDefinition)
}

// baseDefinition is the definition most tests start from.
func baseDefinition() string {
	return definitionWith("1", "<", "web3/check-balance")
}

func workflowConfig(host, body string) string {
	return fmt.Sprintf(`
provider "keeperhub" {
  host    = %q
  api_key = "test-key"
}
%s`, host, body)
}

// workflowHCL is a keeperhub_workflow.test block; extra holds additional arguments.
func workflowHCL(key, name, definition, extra string) string {
	return fmt.Sprintf(`
resource "keeperhub_workflow" "test" {
  key  = %q
  name = %q
  %s
  definition = <<-EOT
%s
EOT
}
`, key, name, extra, definition)
}

// puts returns the PUT requests the fake saw on path.
func (f *fakeServer) puts(path string) []recordedRequest {
	var out []recordedRequest
	for _, r := range f.recorded() {
		if r.Method == http.MethodPut && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// sameAs fails unless the fake's live workflow under key has definition's nodes and edges.
func sameAs(t *testing.T, srv *fakeServer, key, definition string) tfresource.TestCheckFunc {
	t.Helper()
	return func(*terraform.State) error {
		live := srv.workflows.live(key)
		if live == nil {
			return fmt.Errorf("no live workflow holds %q", key)
		}
		want, err := parseDefinition(definition)
		if err != nil {
			return err
		}
		equal, err := keeperhub.EqualDefinitions(keeperhub.WorkflowDefinition{Nodes: live.Nodes, Edges: live.Edges}, want)
		if err != nil || !equal {
			return fmt.Errorf("stored definition differs from the configured one (%v)", err)
		}
		return nil
	}
}

func setDefinition(definition string) func(*fakeWorkflow) {
	return func(wf *fakeWorkflow) {
		def, _ := parseDefinition(definition)
		wf.Nodes, wf.Edges = def.Nodes, def.Edges
	}
}

func TestWorkflowResourceLifecycle(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	putPath := "/api/workflows/by-key/" + testWorkflowKey
	changed := definitionWith("2", "<", "web3/check-balance")

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("id"), knownvalue.StringExact("wf_1")),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("key"), knownvalue.StringExact(testWorkflowKey)),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("description"), knownvalue.Null()),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("workflow_type"), knownvalue.StringExact("read")),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("disabled_reason"), knownvalue.Null()),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("etag"), knownvalue.StringRegexp(regexp.MustCompile(`^"[0-9a-f]{16}-\d+"$`))),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("definition"), knownvalue.StringExact(baseDefinition()+"\n")),
				},
				Check: func(*terraform.State) error {
					puts := srv.puts(putPath)
					if len(puts) != 1 || puts[0].Header.Get("If-None-Match") != "*" || puts[0].Header.Get("If-Match") != "" {
						return fmt.Errorf("want one create with If-None-Match: *, got %d puts", len(puts))
					}
					return nil
				},
			},
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", testDefinitionMoved, "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: func(*terraform.State) error {
					if n := len(srv.puts(putPath)); n != 1 {
						return fmt.Errorf("a reformatted definition sent %d puts, want none after the create", n-1)
					}
					return nil
				},
			},
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", changed, "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectUnknownValue(testWorkflowAddr, tfjsonpath.New("etag")),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("id"), knownvalue.StringExact("wf_1")),
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(
					sameAs(t, srv, testWorkflowKey, changed),
					func(*terraform.State) error {
						puts := srv.puts(putPath)
						last := puts[len(puts)-1]
						if !strings.HasPrefix(last.Header.Get("If-Match"), `"`) || last.Header.Get("If-None-Match") != "" {
							return fmt.Errorf("update sent If-Match %q, want the ETag from state", last.Header.Get("If-Match"))
						}
						return nil
					},
				),
			},
			{
				ResourceName:    testWorkflowAddr,
				ImportState:     true,
				ImportStateKind: tfresource.ImportBlockWithID,
				ImportStateId:   testWorkflowKey,
			},
		},
	})
}

func TestWorkflowResourceDrift(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					srv.workflows.mutate(t, setDefinition(definitionWith("5", "<", "web3/check-balance")))
				},
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
				Check: sameAs(t, srv, testWorkflowKey, baseDefinition()),
			},
		},
	})
}

// liveEnabled fails unless the live workflow under testWorkflowKey has the given enabled.
func liveEnabled(srv *fakeServer, want bool) tfresource.TestCheckFunc {
	return func(*terraform.State) error {
		live := srv.workflows.live(testWorkflowKey)
		if live == nil || live.Enabled != want {
			return fmt.Errorf("live workflow = %+v, want enabled %t", live, want)
		}
		return nil
	}
}

func setEnabled(enabled bool) func(*fakeWorkflow) {
	return func(wf *fakeWorkflow) { wf.Enabled = enabled }
}

func expectEnabled(want bool) []statecheck.StateCheck {
	return []statecheck.StateCheck{statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("enabled"), knownvalue.Bool(want))}
}

// With enabled unset the app owns it: a new workflow starts disabled, a toggle in the UI is
// no drift, and other changes send the value the workflow has.
func TestWorkflowResourceEnabledUnset(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	changed := definitionWith("2", "<", "web3/check-balance")

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("enabled"), knownvalue.Bool(false))},
				},
				ConfigStateChecks: expectEnabled(false),
				Check:             liveEnabled(srv, false),
			},
			{
				PreConfig: func() { srv.workflows.mutate(t, setEnabled(true)) },
				Config:    workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: expectEnabled(true),
				Check:             liveEnabled(srv, true),
			},
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance renamed", baseDefinition(), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("enabled"), knownvalue.Bool(true)),
					},
				},
				ConfigStateChecks: expectEnabled(true),
				Check:             liveEnabled(srv, true),
			},
			{
				PreConfig: func() { srv.workflows.mutate(t, setEnabled(false)) },
				Config:    workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance renamed", changed, "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("enabled"), knownvalue.Bool(false)),
					},
				},
				ConfigStateChecks: expectEnabled(false),
				Check:             tfresource.ComposeAggregateTestCheckFunc(liveEnabled(srv, false), sameAs(t, srv, testWorkflowKey, changed)),
			},
		},
	})
}

// With enabled set Terraform manages it, and a toggle in the UI is drift it puts back.
func TestWorkflowResourceEnabledSet(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	withEnabled := func(extra string) string {
		return workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), extra))
	}
	update := tfresource.ConfigPlanChecks{
		PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
	}

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: withEnabled("enabled = true"), ConfigStateChecks: expectEnabled(true), Check: liveEnabled(srv, true)},
			{
				PreConfig:         func() { srv.workflows.mutate(t, setEnabled(false)) },
				Config:            withEnabled("enabled = true"),
				ConfigPlanChecks:  update,
				ConfigStateChecks: expectEnabled(true),
				Check:             liveEnabled(srv, true),
			},
			{Config: withEnabled("enabled = false"), ConfigPlanChecks: update, ConfigStateChecks: expectEnabled(false), Check: liveEnabled(srv, false)},
			{
				PreConfig:         func() { srv.workflows.mutate(t, setEnabled(true)) },
				Config:            withEnabled("enabled = false"),
				ConfigPlanChecks:  update,
				ConfigStateChecks: expectEnabled(false),
				Check:             liveEnabled(srv, false),
			},
			{
				// Removing enabled hands it back to the app without a write.
				Config: withEnabled(""),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: expectEnabled(false),
			},
		},
	})
}

// A 503 WRITE_CONTENTION is retried, and once the retries run out the apply fails with the
// server's explanation.
func TestWorkflowResourceWriteContention(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	putPath := "/api/workflows/by-key/" + testWorkflowKey

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				PreConfig: func() { srv.workflows.contendPuts(2) },
				Config:    workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				Check: func(*terraform.State) error {
					if n := len(srv.puts(putPath)); n != 3 {
						return fmt.Errorf("got %d puts, want two contended ones and the create", n)
					}
					if srv.workflows.live(testWorkflowKey) == nil {
						return errors.New("the create did not store the workflow")
					}
					return nil
				},
			},
			{
				PreConfig: func() { srv.workflows.contendPuts(100) },
				Config:    workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance v2", baseDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)Unable to update the KeeperHub workflow.*KeeperHub is busy\. Try again shortly\..*` +
					`HTTP 503: WRITE_CONTENTION: Another write to this workflow is in progress\.\s+Try\s+again\s+shortly\..*Request ID: req_503`),
			},
			{
				PreConfig: func() {
					srv.workflows.contendPuts(0)
					if n := len(srv.puts(putPath)); n != 7 {
						t.Errorf("got %d puts, want the update tried once and retried three times", n)
					}
					if live := srv.workflows.live(testWorkflowKey); live == nil || live.Name != "Low balance" {
						t.Errorf("live workflow = %+v, want it unchanged", live)
					}
				},
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance v2", baseDefinition(), "")),
				Check: func(*terraform.State) error {
					if live := srv.workflows.live(testWorkflowKey); live == nil || live.Name != "Low balance v2" {
						return fmt.Errorf("live workflow = %+v, want the update applied", live)
					}
					return nil
				},
			},
		},
	})
}

// A 400 in the standard envelope keeps its code, detail and request id in the diagnostic.
func TestWorkflowWriteErrorReadsTheEnvelope(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	h := newHarness(t, srv)
	_, err := h.r.data.Client.PutWorkflowByKey(context.Background(), testWorkflowKey, keeperhub.WorkflowInput{
		Nodes: []byte("[]"), Edges: []byte("[]"),
	})

	var diags diag.Diagnostics
	addWorkflowWriteError(&diags, "Unable to create the KeeperHub workflow", err)
	want := "KeeperHub returned an error.\n\nHTTP 400: invalid_input: name is required.\nError code: invalid_input\nRequest ID: req_400"
	if errs := diags.Errors(); len(errs) != 1 || errs[0].Detail() != want {
		t.Fatalf("errors = %v, want one with detail %q", errs, want)
	}
}

func TestWorkflowResourceConflict(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	edited := "edited in the UI"

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
			{
				PreConfig: func() {
					srv.workflows.onNextWrite(t, func(wf *fakeWorkflow) {
						wf.Name, wf.Description = "Low balance v2", &edited
					})
				},
				Config:      workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance v2", baseDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)Unable to update the KeeperHub workflow.*changed outside Terraform\s+since the last refresh.*terraform plan again`),
			},
		},
	})

	if live := srv.workflows.live(testWorkflowKey); live != nil {
		t.Fatalf("workflow still live after destroy: %+v", live)
	}
}

func TestWorkflowResourceConflictAlreadyApplied(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
			{
				PreConfig: func() {
					srv.workflows.onNextWrite(t, func(wf *fakeWorkflow) { wf.Name = "Low balance v2" })
				},
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance v2", baseDefinition(), "")),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("name"), knownvalue.StringExact("Low balance v2")),
				},
			},
		},
	})
}

func TestWorkflowResourceCreateExistingKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Made in the UI", baseDefinition())

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config:      workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)Workflow key already in use.*terraform import\s+keeperhub_workflow.<name> acme/low-balance.*import \{`),
			},
		},
	})

	if live := srv.workflows.live(testWorkflowKey); live == nil || live.Name != "Made in the UI" {
		t.Fatalf("the existing workflow was changed: %+v", live)
	}
}

func TestWorkflowResourceKeyRename(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	renamed := "acme/low-balance-v2"

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
			{
				Config: workflowConfig(srv.URL, workflowHCL(renamed, "Low balance", baseDefinition(), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("id"), knownvalue.StringExact("wf_1")),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("key"), knownvalue.StringExact(renamed)),
				},
				Check: func(*terraform.State) error {
					if srv.workflows.live(testWorkflowKey) != nil || srv.workflows.live(renamed) == nil {
						return fmt.Errorf("the workflow was not renamed in place")
					}
					var order []string
					for _, r := range srv.recorded() {
						if r.Method != http.MethodPatch && r.Method != http.MethodPut {
							continue
						}
						if len(order) > 0 && !strings.HasPrefix(r.Header.Get("If-Match"), `"`) {
							return fmt.Errorf("%s %s sent If-Match %q, want an ETag", r.Method, r.Path, r.Header.Get("If-Match"))
						}
						order = append(order, r.Method+" "+r.Path)
					}
					want := []string{
						"PUT /api/workflows/by-key/" + testWorkflowKey,
						"PATCH /api/workflows/wf_1",
						"PUT /api/workflows/by-key/" + renamed,
					}
					if !slices.Equal(order, want) {
						return fmt.Errorf("writes = %v, want %v", order, want)
					}
					return nil
				},
			},
		},
	})
}

func TestWorkflowResourceKeyChangedOutside(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					other := "acme/renamed-in-ui"
					srv.workflows.mutate(t, func(wf *fakeWorkflow) { wf.Key = &other })
				},
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
				Check: func(*terraform.State) error {
					if live := srv.workflows.live(testWorkflowKey); live == nil || live.ID != "wf_1" {
						return fmt.Errorf("the key was not restored on the same workflow: %+v", live)
					}
					return nil
				},
			},
		},
	})
}

func TestWorkflowResourceDeletedOutside(t *testing.T) {
	t.Parallel()
	for name, purge := range map[string]bool{"soft deleted": false, "row removed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []tfresource.TestStep{
					{Config: config},
					{
						PreConfig: func() { srv.workflows.deleteOutside(t, testWorkflowKey, purge) },
						Config:    config,
						ConfigPlanChecks: tfresource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionCreate)},
						},
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("id"), knownvalue.StringExact("wf_2")),
						},
					},
				},
			})
		})
	}
}

func TestWorkflowResourceDefinitionIssues(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", definitionWith("1", "==", "web3/check-balance"), "")),
				ExpectError: regexp.MustCompile(`(?s)KeeperHub would not save this workflow definition.*` +
					`nodes\[2\]\.data\.config\.conditionConfig\.group\.rules\[0\]\.operator.*NON_CANONICAL_VALUE.*Expected\s+value:\s+"==="`),
			},
		},
	})

	if n := len(srv.puts("/api/workflows/by-key/" + testWorkflowKey)); n != 0 {
		t.Fatalf("a definition with issues was sent %d times, want never", n)
	}
}

func TestWorkflowResourceInvalidArguments(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	base := baseDefinition()
	cases := map[string]struct {
		key, name, definition, extra string
		want                         string
	}{
		"key":            {key: "Acme/Bad Key", definition: base, want: `Invalid workflow key`},
		"key segment":    {key: "acme//alerts", definition: base, want: `Invalid workflow key`},
		"not JSON":       {definition: "{nodes", want: `Invalid workflow definition`},
		"no edges array": {definition: `{"nodes": []}`, want: `Invalid workflow definition.*"edges"`},
		"number too large": {
			definition: strings.Replace(base, `"network": "1"`, `"network": "1", "gasLimit": 1e400`, 1),
			want:       `Invalid workflow definition.*cannot store.*1e400 is out of range`,
		},
		"empty name":       {name: "-", definition: base, want: `Empty value.*name`},
		"empty project_id": {definition: base, extra: `project_id = ""`, want: `Empty value.*project_id`},
		"empty tag_id":     {definition: base, extra: `tag_id = ""`, want: `Empty value.*tag_id`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			key, wfName := tc.key, tc.name
			if key == "" {
				key = testWorkflowKey
			}
			switch wfName {
			case "":
				wfName = "Low balance"
			case "-":
				wfName = ""
			}
			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []tfresource.TestStep{
					{
						Config:      workflowConfig(srv.URL, workflowHCL(key, wfName, tc.definition, tc.extra)),
						ExpectError: regexp.MustCompile(`(?s)` + tc.want),
					},
				},
			})
		})
	}
	t.Cleanup(func() {
		if n := len(srv.recorded()); n != 0 {
			t.Errorf("invalid arguments reached the server %d times", n)
		}
	})
}

// Removing a description from the config clears it on the server.
func TestWorkflowResourceDescriptionRemoved(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), `description = "x"`))},
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
				Check: func(*terraform.State) error {
					if live := srv.workflows.live(testWorkflowKey); live == nil || live.Description != nil {
						return fmt.Errorf("stored description = %v, want null", live.Description)
					}
					return nil
				},
			},
		},
	})
}

// The editor saving an empty description is no change for a config without one.
func TestWorkflowResourceEmptyDescriptionFromEditor(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					srv.workflows.mutate(t, func(wf *fakeWorkflow) { empty := ""; wf.Description = &empty })
				},
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// A real description added in the editor is drift for a config without one.
func TestWorkflowResourceDescriptionAddedInEditor(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					srv.workflows.mutate(t, func(wf *fakeWorkflow) { added := "added in the editor"; wf.Description = &added })
				},
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
				Check: func(*terraform.State) error {
					if live := srv.workflows.live(testWorkflowKey); live == nil || live.Description != nil {
						return fmt.Errorf("stored description = %v, want null", live.Description)
					}
					return nil
				},
			},
		},
	})
}

// A description set to "" elsewhere still shows as a change when the config sets one.
func TestWorkflowResourceDescriptionClearedInEditor(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), `description = "x"`))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					srv.workflows.mutate(t, func(wf *fakeWorkflow) { empty := ""; wf.Description = &empty })
				},
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
			},
		},
	})
}

// The server stores an empty description as is, so it round-trips without a diff.
func TestWorkflowResourceEmptyDescription(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), `description = ""`)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("description"), knownvalue.StringExact("")),
				},
			},
		},
	})
}

func TestWorkflowResourceImportCommand(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", testDefinitionMoved, ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config:             config,
				ResourceName:       testWorkflowAddr,
				ImportState:        true,
				ImportStateId:      testWorkflowKey,
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("imported %d resources, want 1", len(states))
					}
					attrs := states[0].Attributes
					want := map[string]string{"id": "wf_1", "key": testWorkflowKey, "name": "Low balance", "purge_history_on_destroy": "false"}
					for k, v := range want {
						if attrs[k] != v {
							return fmt.Errorf("%s = %q, want %q", k, attrs[k], v)
						}
					}
					if v, ok := attrs["description"]; ok {
						return fmt.Errorf("description = %q, want the editor's empty description read as unset", v)
					}
					return nil
				},
			},
			{
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}

func TestWorkflowResourceImportBlock(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, fmt.Sprintf(`
import {
  to = keeperhub_workflow.test
  id = %q
}
`, testWorkflowKey)+workflowHCL(testWorkflowKey, "Low balance", testDefinitionMoved, "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionNoop)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("id"), knownvalue.StringExact("wf_1")),
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("description"), knownvalue.Null()),
				},
			},
		},
	})

	if n := len(srv.puts("/api/workflows/by-key/" + testWorkflowKey)); n != 0 {
		t.Fatalf("import wrote the workflow %d times, want never", n)
	}
}

// Importing a running workflow with enabled unset leaves it running.
func TestWorkflowResourceImportEnabledUnset(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	srv.workflows.mutate(t, setEnabled(true))
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, fmt.Sprintf(`
import {
  to = keeperhub_workflow.test
  id = %q
}
`, testWorkflowKey)+workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionNoop)},
				},
				ConfigStateChecks: expectEnabled(true),
			},
			{
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: liveEnabled(srv, true),
			},
		},
	})

	if n := len(srv.puts("/api/workflows/by-key/" + testWorkflowKey)); n != 0 {
		t.Fatalf("import wrote the workflow %d times, want never", n)
	}
}

func TestKeepWhenUnsetBool(t *testing.T) {
	t.Parallel()
	unknown, null := types.BoolUnknown(), types.BoolNull()
	cases := map[string]struct {
		config, state, plan, want types.Bool
	}{
		"unset on create":       {config: null, state: null, plan: unknown, want: types.BoolValue(false)},
		"unset keeps state":     {config: null, state: types.BoolValue(true), plan: unknown, want: types.BoolValue(true)},
		"set wins over state":   {config: types.BoolValue(false), state: types.BoolValue(true), plan: types.BoolValue(false), want: types.BoolValue(false)},
		"unknown stays unknown": {config: unknown, state: types.BoolValue(true), plan: unknown, want: unknown},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := planmodifier.BoolRequest{ConfigValue: tc.config, StateValue: tc.state, PlanValue: tc.plan}
			resp := planmodifier.BoolResponse{PlanValue: tc.plan}
			keepWhenUnset{}.PlanModifyBool(context.Background(), req, &resp)
			if !resp.PlanValue.Equal(tc.want) {
				t.Fatalf("plan = %s, want %s", resp.PlanValue, tc.want)
			}
		})
	}
}

func TestWorkflowResourceImportMissingKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config:        workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ResourceName:  testWorkflowAddr,
				ImportState:   true,
				ImportStateId: testWorkflowKey,
				ExpectError: regexp.MustCompile(`(?s)Unable to import the KeeperHub workflow.*No live KeeperHub workflow holds the\s+key "acme/low-balance".*` +
					`HTTP 404: not_found: No live workflow holds this key\..*Error code: not_found.*Request ID: req_404`),
			},
		},
	})
}

func TestWorkflowResourceDestroy(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		extra string
		want  string
	}{
		"keeps history":  {want: ""},
		"purges history": {extra: "purge_history_on_destroy = true", want: "true"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)

			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []tfresource.TestStep{
					{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), tc.extra))},
				},
				CheckDestroy: func(*terraform.State) error {
					want := []fakeDelete{{Key: testWorkflowKey, PurgeHistory: tc.want}}
					if got := srv.workflows.deleteCalls(); !slices.Equal(got, want) {
						return fmt.Errorf("deletes = %+v, want %+v", got, want)
					}
					return nil
				},
			})
		})
	}
}

func TestWorkflowResourcePurgeSettingOnlyChangesState(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "purge_history_on_destroy = true")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("etag"), knownvalue.NotNull()),
					},
				},
				Check: func(*terraform.State) error {
					if n := len(srv.puts("/api/workflows/by-key/" + testWorkflowKey)); n != 1 {
						return fmt.Errorf("got %d puts, want only the create", n)
					}
					return nil
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if got := srv.workflows.deleteCalls(); len(got) != 1 || got[0].PurgeHistory != "true" {
				return fmt.Errorf("deletes = %+v, want one purge", got)
			}
			return nil
		},
	})
}

func TestWorkflowResourceOlderServer(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.setWithoutKeys()

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config:      workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)This KeeperHub server does not support workflow keys yet`),
			},
		},
	})
}

func TestRequireWorkflowKeysAsksOnce(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	pd := configured(t, keyAndHost(srv.URL), emptyEnv)

	for range 3 {
		var diags diag.Diagnostics
		if !pd.requireWorkflowKeys(context.Background(), &diags) || diags.HasError() {
			t.Fatalf("workflow keys reported unsupported: %v", diags)
		}
	}
	if n := srv.countPath("/api/openapi"); n != 1 {
		t.Fatalf("fetched the API description %d times, want once", n)
	}
}

func TestRequireWorkflowKeysWithoutAPIDescription(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.setWithoutOpenAPI()
	pd := configured(t, keyAndHost(srv.URL), emptyEnv)

	var diags diag.Diagnostics
	if pd.requireWorkflowKeys(context.Background(), &diags) {
		t.Fatal("workflow keys reported supported by a server without an API description")
	}
	if !strings.Contains(errorDetails(diags), "does not support workflow keys yet") {
		t.Fatalf("errors = %q", errorDetails(diags))
	}
}

// harness calls the resource's methods directly against srv.
type harness struct {
	t      *testing.T
	r      *workflowResource
	schema resource.SchemaResponse
}

func newHarness(t *testing.T, srv *fakeServer) *harness {
	t.Helper()
	h := &harness{t: t, r: &workflowResource{data: configured(t, keyAndHost(srv.URL), emptyEnv)}}
	h.r.Schema(context.Background(), resource.SchemaRequest{}, &h.schema)
	return h
}

func (h *harness) raw(model *workflowResourceModel) tftypes.Value {
	h.t.Helper()
	ctx := context.Background()
	state := tfsdk.State{Schema: h.schema.Schema, Raw: tftypes.NewValue(h.schema.Schema.Type().TerraformType(ctx), nil)}
	if model != nil {
		if diags := state.Set(ctx, model); diags.HasError() {
			h.t.Fatalf("building a value: %v", diags)
		}
	}
	return state.Raw
}

// modifyPlan plans model over prior, which is nil for a create.
func (h *harness) modifyPlan(model workflowResourceModel, prior *workflowResourceModel) resource.ModifyPlanResponse {
	h.t.Helper()
	plan := tfsdk.Plan{Schema: h.schema.Schema, Raw: h.raw(&model)}
	req := resource.ModifyPlanRequest{
		Plan:   plan,
		Config: tfsdk.Config{Schema: h.schema.Schema, Raw: plan.Raw},
		State:  tfsdk.State{Schema: h.schema.Schema, Raw: h.raw(prior)},
	}
	resp := resource.ModifyPlanResponse{Plan: plan}
	h.r.ModifyPlan(context.Background(), req, &resp)
	return resp
}

// update applies model over prior and returns the diagnostics and the state the framework would keep.
func (h *harness) update(model, prior workflowResourceModel) (diag.Diagnostics, workflowResourceModel) {
	h.t.Helper()
	ctx := context.Background()
	state := tfsdk.State{Schema: h.schema.Schema, Raw: h.raw(&prior)}
	req := resource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: h.schema.Schema, Raw: h.raw(&model)},
		Config: tfsdk.Config{Schema: h.schema.Schema, Raw: h.raw(&model)},
		State:  state,
	}
	resp := resource.UpdateResponse{State: tfsdk.State{Schema: h.schema.Schema, Raw: state.Raw.Copy()}}
	h.r.Update(ctx, req, &resp)
	var after workflowResourceModel
	if diags := resp.State.Get(ctx, &after); diags.HasError() {
		h.t.Fatalf("reading the new state: %v", diags)
	}
	return resp.Diagnostics, after
}

// stored is the state Terraform holds for the live workflow under key.
func (h *harness) stored(key string) workflowResourceModel {
	h.t.Helper()
	w, err := h.r.data.Client.GetWorkflowByKey(context.Background(), key)
	if err != nil {
		h.t.Fatalf("GetWorkflowByKey: %v", err)
	}
	var m workflowResourceModel
	var diags diag.Diagnostics
	m.setFromServer(w, &diags)
	if diags.HasError() {
		h.t.Fatalf("setFromServer: %v", diags)
	}
	m.PurgeHistoryOnDestroy = types.BoolValue(false)
	return m
}

func plannedWorkflow(definition string) workflowResourceModel {
	var m workflowResourceModel
	m.Key = types.StringValue(testWorkflowKey)
	m.Name = types.StringValue("Low balance")
	m.Enabled = types.BoolValue(false)
	m.Definition = newDefinitionValue(definition)
	m.PurgeHistoryOnDestroy = types.BoolValue(false)
	m.ID = types.StringUnknown()
	return m
}

func TestWorkflowModifyPlanWarnings(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resp := newHarness(t, srv).modifyPlan(plannedWorkflow(definitionWith("1", "<", fakeDeprecatedValue)), nil)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected errors: %s", errorDetails(resp.Diagnostics))
	}
	warnings := resp.Diagnostics.Warnings()
	if len(warnings) != 1 || !attachedTo(warnings[0], path.Root("definition")) {
		t.Fatalf("warnings = %v, want one on definition", warnings)
	}
	want := "At nodes[1].data.config.actionType: this action is deprecated (DEPRECATED_ACTION). Use current-action instead."
	if got := warnings[0].Detail(); got != want {
		t.Fatalf("warning = %q, want %q", got, want)
	}
	if n := srv.countPath("/api/workflows/canonicalize"); n != 1 {
		t.Fatalf("canonicalize called %d times, want once", n)
	}
}

// A stored definition the server's checks now refuse only warns while nothing is written,
// and fails the plan once a change would send it.
func TestWorkflowModifyPlanIssuesBlockOnlyWrites(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	h := newHarness(t, srv)
	prior := h.stored(testWorkflowKey)
	// The stored definition predates a check the server now applies.
	prior.Definition = newDefinitionValue(definitionWith("1", "==", "web3/check-balance"))

	unchanged := prior
	resp := h.modifyPlan(unchanged, &prior)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a plan without a write failed: %s", errorDetails(resp.Diagnostics))
	}
	warnings := resp.Diagnostics.Warnings()
	if len(warnings) != 1 || !attachedTo(warnings[0], path.Root("definition")) ||
		!strings.Contains(warnings[0].Detail(), "no longer passes the server's checks; the next change to it will fail: At nodes[2]") {
		t.Fatalf("warnings = %v, want the issue as a warning on definition", warnings)
	}

	for name, change := range map[string]func(*workflowResourceModel){
		"name":    func(m *workflowResourceModel) { m.Name = types.StringValue("Renamed") },
		"enabled": func(m *workflowResourceModel) { m.Enabled = types.BoolValue(true) },
		"key":     func(m *workflowResourceModel) { m.Key = types.StringValue("acme/other") },
	} {
		planned := prior
		change(&planned)
		resp := h.modifyPlan(planned, &prior)
		if errs := resp.Diagnostics.Errors(); len(errs) != 1 || !strings.Contains(errs[0].Detail(), "NON_CANONICAL_VALUE") {
			t.Errorf("%s change: errors = %v, want the issue as an error", name, errs)
		}
	}
}

func TestWorkflowModifyPlanSkipsUnknownDefinition(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	model := plannedWorkflow("")
	model.Definition = definitionValue{StringValue: types.StringUnknown()}

	resp := newHarness(t, srv).modifyPlan(model, nil)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected errors: %s", errorDetails(resp.Diagnostics))
	}
	if n := len(srv.recorded()); n != 0 {
		t.Fatalf("an unknown definition made %d requests, want none", n)
	}
}

// When the rename lands and the PUT after it fails, state keeps the new key and ETag, so the
// next apply sends only the PUT.
func TestWorkflowUpdateRenameThenFailedPut(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	h := newHarness(t, srv)
	prior := h.stored(testWorkflowKey)
	renamed := "acme/low-balance-v2"

	planned := prior
	planned.Key = types.StringValue(renamed)
	planned.Definition = newDefinitionValue(definitionWith("2", "==", "web3/check-balance"))
	diags, after := h.update(planned, prior)
	if !strings.Contains(errorDetails(diags), "NON_CANONICAL_VALUE") {
		t.Fatalf("errors = %q, want the PUT's refusal", errorDetails(diags))
	}
	if got := after.Key.ValueString(); got != renamed {
		t.Fatalf("state key = %q, want %q", got, renamed)
	}
	if want := h.stored(renamed).ETag; !after.ETag.Equal(want) {
		t.Fatalf("state etag = %s, want the renamed workflow's %s", after.ETag, want)
	}

	planned.Definition = newDefinitionValue(definitionWith("2", "<", "web3/check-balance"))
	if diags, _ := h.update(planned, after); diags.HasError() {
		t.Fatalf("the retry failed: %s", errorDetails(diags))
	}
	var patches int
	for _, r := range srv.recorded() {
		if r.Method == http.MethodPatch {
			patches++
		}
	}
	if patches != 1 {
		t.Fatalf("sent %d renames, want one", patches)
	}
	if live := srv.workflows.live(renamed); live == nil || live.ID != prior.ID.ValueString() {
		t.Fatalf("live workflow = %+v, want the original one under the new key", live)
	}
}

func (h *harness) delete(prior workflowResourceModel) diag.Diagnostics {
	h.t.Helper()
	state := tfsdk.State{Schema: h.schema.Schema, Raw: h.raw(&prior)}
	resp := resource.DeleteResponse{State: state}
	h.r.Delete(context.Background(), resource.DeleteRequest{State: state}, &resp)
	return resp.Diagnostics
}

// incompleteDefinition leaves out a label and the condition's group and rule ids, which the
// server fills in when it saves.
func incompleteDefinition() string {
	return strings.NewReplacer(`"label": "Every hour",`, "", `"id": "g1", `, "", `{"id": "r1", `, "{").Replace(baseDefinition())
}

func TestWorkflowResourceDefinitionTheServerCompletes(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", incompleteDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)KeeperHub would not save this workflow definition.*completes this definition.*` +
					`nodes\[0\]\.data\.label \(added\).*conditionConfig\.group\.id \(added\).*rules\[0\]\.id\s+\(added\).*` +
					`Canonical form:.*"condition-1-g0-r0"`),
			},
		},
	})

	if n := len(srv.puts("/api/workflows/by-key/" + testWorkflowKey)); n != 0 {
		t.Fatalf("an incomplete definition was sent %d times, want never", n)
	}
}

func TestWorkflowModifyPlanCompletionWarnsWithoutWrite(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	h := newHarness(t, srv)
	prior := h.stored(testWorkflowKey)
	prior.Definition = newDefinitionValue(incompleteDefinition())

	resp := h.modifyPlan(prior, &prior)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a plan without a write failed: %s", errorDetails(resp.Diagnostics))
	}
	if w := resp.Diagnostics.Warnings(); len(w) != 1 || !strings.Contains(w[0].Detail(), "nodes[0].data.label (added)") {
		t.Fatalf("warnings = %v, want the completion as a warning", w)
	}
}

func TestWorkflowResourceTypeFollowsActions(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("workflow_type"), knownvalue.StringExact("read")),
				},
			},
			{
				Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", definitionWith("1", "<", "web3/write-contract"), "")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectUnknownValue(testWorkflowAddr, tfjsonpath.New("workflow_type"))},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("workflow_type"), knownvalue.StringExact("write")),
				},
			},
		},
	})
}

func TestWorkflowDeleteChecksTheKeyStillBelongsToState(t *testing.T) {
	t.Parallel()
	other := "acme/other"
	cases := map[string]struct {
		outside       func(*testing.T, *fakeWorkflows)
		wantError     string
		wantDelete    bool
		otherHoldsKey bool
	}{
		"key moved to another workflow": {
			outside: func(t *testing.T, f *fakeWorkflows) {
				f.mutate(t, func(wf *fakeWorkflow) { wf.Key = &other })
				f.seed(t, testWorkflowKey, "Someone else's", baseDefinition())
			},
			wantError:     `now has the key "acme/other"`,
			otherHoldsKey: true,
		},
		"key cleared, nobody holds it": {
			outside: func(t *testing.T, f *fakeWorkflows) {
				f.mutate(t, func(wf *fakeWorkflow) { wf.Key = nil })
			},
			wantError: "now has no key",
		},
		"deleted, key reused": {
			outside: func(t *testing.T, f *fakeWorkflows) {
				f.deleteOutside(t, testWorkflowKey, false)
				f.seed(t, testWorkflowKey, "Someone else's", baseDefinition())
			},
			otherHoldsKey: true,
		},
		"row gone": {
			outside: func(t *testing.T, f *fakeWorkflows) { f.deleteOutside(t, testWorkflowKey, true) },
		},
		"deleted while the request was in flight": {
			outside: func(t *testing.T, f *fakeWorkflows) {
				f.onNextWrite(t, func(wf *fakeWorkflow) {
					now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
					wf.DeletedAt = &now
				})
			},
		},
		"still ours": {
			outside:    func(*testing.T, *fakeWorkflows) {},
			wantDelete: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
			h := newHarness(t, srv)
			prior := h.stored(testWorkflowKey)
			tc.outside(t, &srv.workflows)

			diags := h.delete(prior)
			if tc.wantError != "" {
				if !strings.Contains(errorDetails(diags), tc.wantError) {
					t.Fatalf("errors = %q, want %q", errorDetails(diags), tc.wantError)
				}
			} else if diags.HasError() {
				t.Fatalf("unexpected errors: %s", errorDetails(diags))
			}
			if live := srv.workflows.live(testWorkflowKey); tc.otherHoldsKey && (live == nil || live.ID == prior.ID.ValueString()) {
				t.Fatalf("the workflow that took the key is gone: %+v", live)
			}
			calls := srv.workflows.deleteCalls()
			if tc.wantDelete != (len(calls) == 1) {
				t.Fatalf("deletes = %+v, want a delete only when the key is still ours", calls)
			}
		})
	}
}

func TestWorkflowDeleteWithoutKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())
	h := newHarness(t, srv)
	prior := h.stored(testWorkflowKey)
	prior.Key = types.StringNull()

	if got := errorDetails(h.delete(prior)); !strings.Contains(got, "has no key on KeeperHub") {
		t.Fatalf("errors = %q, want the no-key explanation", got)
	}
	if calls := srv.workflows.deleteCalls(); len(calls) != 0 {
		t.Fatalf("deletes = %+v, want none", calls)
	}
}

func TestRequireWorkflowKeysCachesFailures(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.failOpenAPI(http.StatusForbidden)
	pd := configured(t, keyAndHost(srv.URL), emptyEnv)

	for range 3 {
		var diags diag.Diagnostics
		if pd.requireWorkflowKeys(context.Background(), &diags) {
			t.Fatal("workflow keys reported supported after a failed check")
		}
		if !strings.Contains(errorDetails(diags), "Unable to check the KeeperHub server's features") {
			t.Fatalf("errors = %q", errorDetails(diags))
		}
	}
	if n := srv.countPath("/api/openapi"); n != 1 {
		t.Fatalf("fetched the API description %d times, want once", n)
	}
}

func TestWorkflowResourceConflictWithDeletedWorkflow(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
			{
				PreConfig: func() {
					srv.workflows.onNextWrite(t, func(wf *fakeWorkflow) {
						now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
						wf.Name, wf.DeletedAt = "Low balance v2", &now
					})
				},
				Config:      workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance v2", baseDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)changed outside Terraform\s+since the last refresh`),
			},
		},
	})
}

func TestWorkflowMatches(t *testing.T) {
	t.Parallel()
	def := mustDefinition(t, baseDefinition())
	key := testWorkflowKey
	description := "d"
	in := keeperhub.WorkflowInput{Name: "n", Description: &description, Nodes: def.Nodes, Edges: def.Edges}
	matching := func() *keeperhub.Workflow {
		k := key
		d := description
		return &keeperhub.Workflow{Key: &k, Name: "n", Description: &d, Nodes: def.Nodes, Edges: def.Edges}
	}
	other := mustDefinition(t, definitionWith("9", "<", "web3/check-balance"))
	deleted := "2026-06-01T00:00:00Z"
	cases := map[string]struct {
		change func(*keeperhub.Workflow)
		want   bool
	}{
		"same":        {change: func(*keeperhub.Workflow) {}, want: true},
		"other key":   {change: func(w *keeperhub.Workflow) { k := "acme/x"; w.Key = &k }},
		"no key":      {change: func(w *keeperhub.Workflow) { w.Key = nil }},
		"definition":  {change: func(w *keeperhub.Workflow) { w.Nodes = other.Nodes }},
		"description": {change: func(w *keeperhub.Workflow) { w.Description = nil }},
		"deleted":     {change: func(w *keeperhub.Workflow) { w.Meta.DeletedAt = &deleted }},
	}
	for name, tc := range cases {
		w := matching()
		tc.change(w)
		if got := workflowMatches(w, key, in); got != tc.want {
			t.Errorf("%s: workflowMatches = %v, want %v", name, got, tc.want)
		}
	}
}

func TestSameDesiredState(t *testing.T) {
	t.Parallel()
	base := plannedWorkflow(baseDefinition())
	cases := map[string]func(*workflowResourceModel){
		"key":         func(m *workflowResourceModel) { m.Key = types.StringValue("acme/x") },
		"name":        func(m *workflowResourceModel) { m.Name = types.StringValue("x") },
		"description": func(m *workflowResourceModel) { m.Description = types.StringValue("x") },
		"enabled":     func(m *workflowResourceModel) { m.Enabled = types.BoolValue(true) },
		"project_id":  func(m *workflowResourceModel) { m.ProjectID = types.StringValue("prj_1") },
		"tag_id":      func(m *workflowResourceModel) { m.TagID = types.StringValue("tag_1") },
		"definition": func(m *workflowResourceModel) {
			m.Definition = newDefinitionValue(definitionWith("9", "<", "web3/check-balance"))
		},
		"is_listed":           func(m *workflowResourceModel) { m.IsListed = types.BoolValue(true) },
		"listed_slug":         func(m *workflowResourceModel) { m.ListedSlug = types.StringValue("x") },
		"price_usdc_per_call": func(m *workflowResourceModel) { m.PriceUSDCPerCall = newDecimalPointerValue(new("1")) },
		"input_schema":        func(m *workflowResourceModel) { m.InputSchema = jsontypes.NewNormalizedValue(`{}`) },
	}
	moved := base
	moved.Definition = newDefinitionValue(testDefinitionMoved)
	moved.PurgeHistoryOnDestroy = types.BoolValue(true)
	if !moved.sameDesiredState(&base.workflowModel) {
		t.Fatal("a moved definition and a Terraform-only setting count as a server change")
	}
	for name, change := range cases {
		changed := base
		change(&changed)
		if changed.sameDesiredState(&base.workflowModel) {
			t.Errorf("a %s change was not noticed", name)
		}
	}
}

func mustDefinition(t *testing.T, text string) keeperhub.WorkflowDefinition {
	t.Helper()
	def, err := parseDefinition(text)
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func TestWorkflowModifyPlanRefusalWithoutIssues(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resp := newHarness(t, srv).modifyPlan(plannedWorkflow(definitionWith("1", "<", fakeRefusedValue)), nil)
	if got := errorDetails(resp.Diagnostics); !strings.Contains(got, "invalid without naming an issue") {
		t.Fatalf("errors = %q, want the refusal", got)
	}
}

func TestWorkflowModifyPlanSendsEnabledAndKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	model := plannedWorkflow(baseDefinition())
	model.Enabled = types.BoolValue(true)

	if resp := newHarness(t, srv).modifyPlan(model, nil); resp.Diagnostics.HasError() {
		t.Fatalf("unexpected errors: %s", errorDetails(resp.Diagnostics))
	}
	bodies := srv.workflows.canonicalizeRequests()
	if len(bodies) != 1 || string(bodies[0]["enabled"]) != "true" || string(bodies[0]["key"]) != `"`+testWorkflowKey+`"` {
		t.Fatalf("canonicalize bodies = %v, want enabled true and the key", bodies)
	}
}

func TestWorkflowModifyPlanWithReadOnlyKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.failCanonicalize(http.StatusForbidden)

	resp := newHarness(t, srv).modifyPlan(plannedWorkflow(baseDefinition()), nil)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a read-only key failed the plan: %s", errorDetails(resp.Diagnostics))
	}
	w := resp.Diagnostics.Warnings()
	if len(w) != 1 || !strings.HasPrefix(w[0].Detail(), "The definition check got HTTP 403: the API key may only read, or an access proxy in front of the host") {
		t.Fatalf("warnings = %v, want one", w)
	}
}

// The definition check's errors come in the standard envelope and keep its code and request id.
func TestWorkflowModifyPlanCheckErrors(t *testing.T) {
	t.Parallel()
	huge := strings.Replace(baseDefinition(), `"label": "Every hour"`,
		`"label": "Every hour", "note": "`+strings.Repeat("x", fakeMaxDefinitionBytes)+`"`, 1)
	cases := map[string]struct {
		definition string
		status     int
		want       []string
	}{
		"malformed body": {
			definition: `{"nodes": [1], "edges": []}`,
			want: []string{"KeeperHub returned an error.", "HTTP 400: invalid_input: `nodes` and `edges` must be arrays of objects.",
				"Error code: invalid_input", "Request ID: req_400"},
		},
		"body too large": {
			definition: huge,
			want: []string{"HTTP 413: payload_too_large: Definition too large:", "bytes > 1048576 bytes",
				"Error code: payload_too_large", "Request ID: req_413"},
		},
		"server error": {
			definition: baseDefinition(),
			status:     http.StatusInternalServerError,
			want: []string{"KeeperHub returned an error.", "HTTP 500: internal_error: Failed to canonicalize workflow",
				"Error code: internal_error", "Request ID: req_500"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.workflows.failCanonicalize(tc.status)

			resp := newHarness(t, srv).modifyPlan(plannedWorkflow(tc.definition), nil)
			errs := resp.Diagnostics.Errors()
			if len(errs) != 1 || errs[0].Summary() != "Unable to check the workflow definition" {
				t.Fatalf("errors = %v, want one definition check error", errs)
			}
			for _, want := range tc.want {
				if !strings.Contains(errs[0].Detail(), want) {
					t.Errorf("detail = %q, want it to contain %q", errs[0].Detail(), want)
				}
			}
		})
	}
}

// A 401 is an invalid or revoked key, not a read-only one, so the plan fails.
func TestWorkflowModifyPlanWithRejectedKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.failCanonicalize(http.StatusUnauthorized)

	resp := newHarness(t, srv).modifyPlan(plannedWorkflow(baseDefinition()), nil)
	if got := errorDetails(resp.Diagnostics); !strings.Contains(got, "rejected the API key") {
		t.Fatalf("errors = %q, want the rejected key error", got)
	}
	if w := resp.Diagnostics.Warnings(); len(w) != 0 {
		t.Fatalf("warnings = %v, want none", w)
	}
}

func TestRequireWorkflowKeysIgnoresACancelledCaller(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	pd := configured(t, keyAndHost(srv.URL), emptyEnv)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	var first diag.Diagnostics
	pd.requireWorkflowKeys(cancelled, &first)

	var second diag.Diagnostics
	if !pd.requireWorkflowKeys(context.Background(), &second) || second.HasError() {
		t.Fatalf("the check after a cancelled caller failed: %s", errorDetails(second))
	}
}

func TestWorkflowResourceEmptyDefinition(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Empty", `{"nodes": [], "edges": []}`, ""))},
		},
	})
}

func TestWorkflowModifyPlanEmptyDefinition(t *testing.T) {
	t.Parallel()
	empty := `{"nodes": [], "edges": []}`
	cases := map[string]struct {
		definition string
		edit       func(map[string]any)
	}{
		"empty nodes": {definition: empty},
		"empty nodes without the warning": {
			definition: empty,
			edit:       func(body map[string]any) { body["warnings"] = []any{} },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.workflows.setEditCanonicalize(tc.edit)

			resp := newHarness(t, srv).modifyPlan(plannedWorkflow(tc.definition), nil)
			if resp.Diagnostics.HasError() {
				t.Fatalf("unexpected errors: %s", errorDetails(resp.Diagnostics))
			}
			if w := resp.Diagnostics.Warnings(); len(w) != 0 {
				t.Fatalf("warnings = %v, want none", w)
			}
		})
	}
}

// The default-nodes warning only describes an empty definition; it never hides a completion.
func TestWorkflowModifyPlanCompletionWithDefaultNodesWarning(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.setEditCanonicalize(func(body map[string]any) {
		body["warnings"] = []keeperhub.DefinitionWarning{{Path: "nodes", Code: "DEFAULT_NODES", Message: "defaults"}}
	})

	resp := newHarness(t, srv).modifyPlan(plannedWorkflow(incompleteDefinition()), nil)
	if got := errorDetails(resp.Diagnostics); !strings.Contains(got, "nodes[0].data.label (added)") {
		t.Fatalf("errors = %q, want the completion", got)
	}
}

func TestRequireWorkflowKeysTimesOut(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.setHangOpenAPI(t)
	pd := configured(t, keyAndHost(srv.URL), emptyEnv)
	pd.ReadTimeout = 300 * time.Millisecond

	done := make(chan diag.Diagnostics, 1)
	go func() {
		var diags diag.Diagnostics
		pd.requireWorkflowKeys(context.Background(), &diags)
		done <- diags
	}()
	select {
	case diags := <-done:
		if !strings.Contains(errorDetails(diags), "timed out") {
			t.Fatalf("errors = %q, want a timeout", errorDetails(diags))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the check did not give up within its read timeout")
	}
}

func TestWorkflowResourceDestroyFailsWhenTheKeyCannotBeChecked(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	config := workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { srv.workflows.failGetByKey(http.StatusInternalServerError) },
				Config:      config,
				Destroy:     true,
				ExpectError: regexp.MustCompile(`(?s)Unable to delete the KeeperHub workflow.*HTTP 500: internal_error: The workflow could not\s+be read\..*Request ID: req_500`),
			},
			{
				PreConfig: func() { srv.workflows.failGetByKey(0) },
				Config:    config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})

	if calls := srv.workflows.deleteCalls(); len(calls) != 1 {
		t.Fatalf("deletes = %+v, want only the final destroy", calls)
	}
}

func TestWorkflowResourceReadOnlyKeyStillApplies(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.failCanonicalize(http.StatusForbidden)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
		},
	})
}

func TestWorkflowResourceRenameToTakenKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	taken := "acme/taken"
	srv.workflows.seed(t, taken, "Someone else's", baseDefinition())

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{Config: workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), ""))},
			{
				Config:      workflowConfig(srv.URL, workflowHCL(taken, "Low balance", baseDefinition(), "")),
				ExpectError: regexp.MustCompile(`(?s)Another KeeperHub workflow already holds this key`),
			},
		},
	})
}

func TestWorkflowResourceImportInvalidKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config:        workflowConfig(srv.URL, workflowHCL(testWorkflowKey, "Low balance", baseDefinition(), "")),
				ResourceName:  testWorkflowAddr,
				ImportState:   true,
				ImportStateId: "Not A Key",
				ExpectError:   regexp.MustCompile(`(?s)Invalid import ID.*Import a workflow by its key`),
			},
		},
	})
	if n := len(srv.recorded()); n != 0 {
		t.Fatalf("an invalid import ID reached the server %d times", n)
	}
}

// TestAccWorkflowResource runs the lifecycle against a live server named by KEEPERHUB_HOST and
// KEEPERHUB_API_KEY. It creates workflows under the tfacc- key prefix and destroys them.
func TestAccWorkflowResource(t *testing.T) {
	key := accWorkflowKey()
	renamed := key + "-renamed"
	config := func(k, name, definition string) string {
		return "provider \"keeperhub\" {}\n" + workflowHCL(k, name, definition, "") + `
data "keeperhub_workflow" "by_key" {
  key = keeperhub_workflow.test.key
}

data "keeperhub_workflow" "by_id" {
  id = keeperhub_workflow.test.id
}
`
	}

	tfresource.Test(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []tfresource.TestStep{
			{
				Config: config(key, "tfacc workflow", baseDefinition()),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(testWorkflowAddr, tfjsonpath.New("key"), knownvalue.StringExact(key)),
					statecheck.CompareValuePairs(testWorkflowAddr, tfjsonpath.New("id"), "data.keeperhub_workflow.by_key", tfjsonpath.New("id"), compare.ValuesSame()),
					statecheck.CompareValuePairs(testWorkflowAddr, tfjsonpath.New("etag"), "data.keeperhub_workflow.by_id", tfjsonpath.New("etag"), compare.ValuesSame()),
				},
			},
			{
				Config: config(key, "tfacc workflow", testDefinitionMoved),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				Config: config(key, "tfacc workflow", definitionWith("2", "<", "web3/check-balance")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
			},
			{
				Config: config(renamed, "tfacc workflow", definitionWith("2", "<", "web3/check-balance")),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(testWorkflowAddr, plancheck.ResourceActionUpdate)},
				},
			},
			{
				ResourceName:            testWorkflowAddr,
				ImportState:             true,
				ImportStateId:           renamed,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"definition"},
			},
			{
				ResourceName:    testWorkflowAddr,
				ImportState:     true,
				ImportStateKind: tfresource.ImportBlockWithID,
				ImportStateId:   renamed,
			},
		},
	})
}

// accWorkflowKey is a fresh key under the prefix acceptance tests own.
func accWorkflowKey() string {
	return fmt.Sprintf("tfacc-%016x", rand.Uint64())
}
