package provider

import (
	"fmt"
	"regexp"
	"testing"

	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

func TestWorkflowDataSource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	id := srv.workflows.seed(t, testWorkflowKey, "Low balance", baseDefinition())

	attrs := func(addr string) []statecheck.StateCheck {
		return []statecheck.StateCheck{
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("id"), knownvalue.StringExact(id)),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("key"), knownvalue.StringExact(testWorkflowKey)),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("name"), knownvalue.StringExact("Low balance")),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("enabled"), knownvalue.Bool(false)),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("project_id"), knownvalue.Null()),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("workflow_type"), knownvalue.StringExact("manual")),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("etag"), knownvalue.StringRegexp(regexp.MustCompile(`^".+"$`))),
			statecheck.ExpectKnownValue(addr, tfjsonpath.New("definition"), knownvalue.StringRegexp(regexp.MustCompile(`"condition-1"`))),
		}
	}

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, fmt.Sprintf(`
data "keeperhub_workflow" "by_key" {
  key = %q
}

data "keeperhub_workflow" "by_id" {
  id = %q
}
`, testWorkflowKey, id)),
				ConfigStateChecks: append(attrs("data.keeperhub_workflow.by_key"), attrs("data.keeperhub_workflow.by_id")...),
			},
		},
	})
}

func TestWorkflowDataSourceErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want string
	}{
		"both": {
			body: `data "keeperhub_workflow" "test" {
  key = "acme/low-balance"
  id  = "wf_1"
}`,
			want: `Set exactly one of key and id`,
		},
		"neither": {
			body: `data "keeperhub_workflow" "test" {}`,
			want: `Set exactly one of key and id`,
		},
		"missing key": {
			body: `data "keeperhub_workflow" "test" {
  key = "acme/missing"
}`,
			want: `No live KeeperHub workflow holds the key\s+"acme/missing"`,
		},
		"missing id": {
			body: `data "keeperhub_workflow" "test" {
  id = "wf_404"
}`,
			want: `No live KeeperHub workflow has the ID "wf_404"`,
		},
		"deleted id": {
			body: `data "keeperhub_workflow" "test" {
  id = "wf_1"
}`,
			want: `No live KeeperHub workflow has the ID "wf_1".*deleted`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.workflows.seed(t, "acme/deleted", "Deleted", baseDefinition())
			srv.workflows.deleteOutside(t, "acme/deleted", false)

			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []tfresource.TestStep{
					{
						Config:      workflowConfig(srv.URL, tc.body),
						ExpectError: regexp.MustCompile(`(?s)` + tc.want),
					},
				},
			})
		})
	}
}

func TestWorkflowDataSourceOlderServer(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.workflows.setWithoutKeys()

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []tfresource.TestStep{
			{
				Config: workflowConfig(srv.URL, `data "keeperhub_workflow" "test" {
  key = "acme/low-balance"
}`),
				ExpectError: regexp.MustCompile(`(?s)This KeeperHub server does not support workflow keys yet`),
			},
		},
	})
}
