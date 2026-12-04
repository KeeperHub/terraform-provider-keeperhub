package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const tagAddr = "keeperhub_tag.test"

func tagConfig(host, attrs string) string {
	return withProvider(host, fmt.Sprintf(`
resource "keeperhub_tag" "test" {
%s
}
`, attrs))
}

func TestTagResource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	sameID := statecheck.CompareValue(compare.ValuesSame())
	diffID := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		CheckDestroy: func(*terraform.State) error {
			var n int
			srv.mutate(func(a *fakeAPI) { n = len(a.tags) })
			if n != 0 {
				return fmt.Errorf("%d tags left after destroy", n)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: tagConfig(srv.URL, `name = "production"`),
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue(tagAddr, tfjsonpath.New("id")),
					diffID.AddStateValue(tagAddr, tfjsonpath.New("id")),
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("name"), knownvalue.StringExact("production")),
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("color"), knownvalue.StringExact("#4A90D9")),
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("organization_id"), knownvalue.StringExact("org_1")),
				},
			},
			{
				ResourceName:      tagAddr,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: tagConfig(srv.URL, `name = "prod"
color = "#7B61FF"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(tagAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue(tagAddr, tfjsonpath.New("id")),
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("name"), knownvalue.StringExact("prod")),
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("color"), knownvalue.StringExact("#7B61FF")),
				},
			},
			{
				// Drift: the app recolours the tag; the plan puts the configured colour back.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						for _, tag := range a.tags {
							tag.Color = "#000000"
						}
					})
				},
				Config: tagConfig(srv.URL, `name = "prod"
color = "#7B61FF"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(tagAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(tagAddr, tfjsonpath.New("color"), knownvalue.StringExact("#7B61FF")),
					},
				},
			},
			{
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) { clear(a.tags) })
				},
				Config: tagConfig(srv.URL, `name = "prod"
color = "#7B61FF"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(tagAddr, plancheck.ResourceActionCreate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					diffID.AddStateValue(tagAddr, tfjsonpath.New("id")),
				},
			},
		},
	})
}

// TestAccTagResource runs against a live server named by KEEPERHUB_HOST and KEEPERHUB_API_KEY.
func TestAccTagResource(t *testing.T) {
	name := accName()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "keeperhub_tag" "test" {
  name = %q
}
`, name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("color"), knownvalue.NotNull()),
				},
			},
			{ResourceName: tagAddr, ImportState: true, ImportStateVerify: true},
			{
				Config: fmt.Sprintf(`
resource "keeperhub_tag" "test" {
  name  = "%s-renamed"
  color = "#E06C75"
}
`, name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(tagAddr, tfjsonpath.New("color"), knownvalue.StringExact("#E06C75")),
				},
			},
		},
	})
}
