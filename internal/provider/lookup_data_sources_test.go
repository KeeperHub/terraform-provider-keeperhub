package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/keeperhub/keeperhub-go"
)

// seedLookups adds two projects and two tags named "Shared" and one of each named "Solo".
func seedLookups(f *fakeServer) {
	f.mutate(func(a *fakeAPI) {
		desc, color := "only one", "#98C379"
		for _, p := range []keeperhub.ProjectDetail{
			{Project: keeperhub.Project{ID: "proj_a", Name: "Shared"}},
			{Project: keeperhub.Project{ID: "proj_b", Name: "Shared"}},
			{Project: keeperhub.Project{ID: "proj_solo", Name: "Solo", Description: &desc, Color: &color,
				OrganizationID: "org_1", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-02T00:00:00Z"}, WorkflowCount: 3},
		} {
			a.projects[p.ID] = &p
		}
		for _, tag := range []keeperhub.TagDetail{
			{Tag: keeperhub.Tag{ID: "tag_a", Name: "Shared"}},
			{Tag: keeperhub.Tag{ID: "tag_b", Name: "Shared"}},
			{Tag: keeperhub.Tag{ID: "tag_solo", Name: "Solo", Color: color,
				OrganizationID: "org_1", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-02T00:00:00Z"}, WorkflowCount: 2},
		} {
			a.tags[tag.ID] = &tag
		}
	})
}

func TestProjectAndTagDataSources(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"project", "tag"} {
		addr := "data.keeperhub_" + kind + ".test"
		soloID := map[string]string{"project": "proj_solo", "tag": "tag_solo"}[kind]
		cases := map[string]struct {
			args   string
			checks []statecheck.StateCheck
			want   string
		}{
			"by name": {
				args: `name = "Solo"`,
				checks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("id"), knownvalue.StringExact(soloID)),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("color"), knownvalue.StringExact("#98C379")),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("organization_id"), knownvalue.StringExact("org_1")),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("created_at"), knownvalue.StringExact("2026-01-01T00:00:00Z")),
				},
			},
			"by id": {
				args: `id = "` + soloID + `"`,
				checks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("name"), knownvalue.StringExact("Solo")),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("workflow_count"), knownvalue.NotNull()),
				},
			},
			"ambiguous name": {
				args: `name = "Shared"`,
				want: `(?s)Unable to find one KeeperHub ` + kind + `.*2 ` + kind + `s are named "Shared".*Look it up by id`,
			},
			"unknown name": {
				args: `name = "solo"`,
				want: `(?s)Unable to find one KeeperHub ` + kind + `.*No ` + kind + ` is named "solo"`,
			},
			"unknown id": {
				args: `id = "missing"`,
				want: `(?s)Unable to read KeeperHub ` + kind + `.*No ` + kind + ` with id missing exists.*HTTP 404`,
			},
			"id and name": {
				args: `id = "x"` + "\n" + `name = "y"`,
				want: `(?s)Invalid Attribute Combination`,
			},
			"neither": {
				args: ``,
				want: `(?s)Missing Attribute Configuration`,
			},
		}
		for name, tc := range cases {
			t.Run(kind+" "+name, func(t *testing.T) {
				t.Parallel()
				srv := newFakeServer(t)
				seedLookups(srv)
				step := resource.TestStep{
					Config:            withProvider(srv.URL, "data \"keeperhub_"+kind+"\" \"test\" {\n"+tc.args+"\n}\n"),
					ConfigStateChecks: tc.checks,
				}
				if tc.want != "" {
					step.ExpectError = regexp.MustCompile(tc.want)
				}
				resource.UnitTest(t, resource.TestCase{
					ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
					Steps:                    []resource.TestStep{step},
				})
			})
		}
	}
}

func TestProjectDataSourceDescription(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	seedLookups(srv)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config: withProvider(srv.URL, `
data "keeperhub_project" "solo" {
  name = "Solo"
}

data "keeperhub_project" "shared" {
  id = "proj_a"
}
`),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("data.keeperhub_project.solo", tfjsonpath.New("description"), knownvalue.StringExact("only one")),
				statecheck.ExpectKnownValue("data.keeperhub_project.solo", tfjsonpath.New("workflow_count"), knownvalue.Int64Exact(3)),
				statecheck.ExpectKnownValue("data.keeperhub_project.shared", tfjsonpath.New("description"), knownvalue.Null()),
				statecheck.ExpectKnownValue("data.keeperhub_project.shared", tfjsonpath.New("color"), knownvalue.Null()),
			},
		}},
	})
}

func TestIntegrationDataSource(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args   string
		checks []statecheck.StateCheck
		want   string
	}{
		"slack": {
			args: `type = "slack"` + "\n" + `name = "Team Slack"`,
			checks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("id"), knownvalue.StringExact("int_slack")),
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("is_managed"), knownvalue.Bool(false)),
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("address"), knownvalue.Null()),
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("updated_at"), knownvalue.StringExact("2026-01-02T00:00:00Z")),
			},
		},
		"same name, other type": {
			args: `type = "web3"` + "\n" + `name = "Alerts"`,
			checks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("id"), knownvalue.StringExact("int_wallet")),
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("is_managed"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue("data.keeperhub_integration.test", tfjsonpath.New("address"),
					knownvalue.StringExact("0x00000000000000000000000000000000000000A1")),
			},
		},
		"ambiguous": {
			args: `type = "slack"` + "\n" + `name = "Shared"`,
			want: `(?s)Unable to find one KeeperHub integration.*2 slack integrations are named\s+"Shared" \(ids int_shared_1, int_shared_2\)`,
		},
		"missing": {
			args: `type = "telegram"` + "\n" + `name = "Team Slack"`,
			want: `(?s)Unable to find one KeeperHub integration.*No telegram integration is named\s+"Team Slack"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			step := resource.TestStep{
				Config:            withProvider(srv.URL, "data \"keeperhub_integration\" \"test\" {\n"+tc.args+"\n}\n"),
				ConfigStateChecks: tc.checks,
			}
			if tc.want != "" {
				step.ExpectError = regexp.MustCompile(tc.want)
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

func TestActionSchemaDataSource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	addr := "data.keeperhub_action_schema.test"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				Config: withProvider(srv.URL, `
data "keeperhub_action_schema" "test" {
  action_type = "web3.read-contract"
}
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("label"), knownvalue.StringExact("Read Contract")),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("integration"), knownvalue.StringExact("web3")),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("requires_credentials"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("required_fields"), knownvalue.MapExact(map[string]knownvalue.Check{
						"contractAddress": knownvalue.StringExact("string - Contract address"),
					})),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("optional_fields"), knownvalue.MapExact(map[string]knownvalue.Check{})),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("output_fields"), knownvalue.MapSizeExact(1)),
				},
			},
			{
				Config: withProvider(srv.URL, `
data "keeperhub_action_schema" "test" {
  action_type = "web3.nope"
}
`),
				ExpectError: regexp.MustCompile(`(?s)Unable to read KeeperHub action schema.*no action type named\s+web3.nope.*HTTP 404`),
			},
		},
	})
}
