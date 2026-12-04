package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const projectAddr = "keeperhub_project.test"

func projectConfig(host, attrs string) string {
	return withProvider(host, fmt.Sprintf(`
resource "keeperhub_project" "test" {
%s
}
`, attrs))
}

// hasProjectNamed reports whether the fake holds a project with the given name.
func (f *fakeServer) hasProjectNamed(name string) bool {
	found := false
	f.mutate(func(a *fakeAPI) {
		for _, p := range a.projects {
			found = found || p.Name == name
		}
	})
	return found
}

func TestProjectResource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	sameID := statecheck.CompareValue(compare.ValuesSame())
	diffID := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		CheckDestroy: func(*terraform.State) error {
			var n int
			srv.mutate(func(a *fakeAPI) { n = len(a.projects) })
			if n != 0 {
				return fmt.Errorf("%d projects left after destroy", n)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: projectConfig(srv.URL, `name = "Ops"
description = "Operations workflows"`),
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue(projectAddr, tfjsonpath.New("id")),
					diffID.AddStateValue(projectAddr, tfjsonpath.New("id")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("name"), knownvalue.StringExact("Ops")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("description"), knownvalue.StringExact("Operations workflows")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("color"), knownvalue.StringExact("#4A90D9")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("organization_id"), knownvalue.StringExact("org_1")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("created_at"), knownvalue.NotNull()),
				},
			},
			{
				ResourceName:      projectAddr,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// Rename, recolour and drop the description, all in place.
				Config: projectConfig(srv.URL, `name = "Operations"
color = "#E06C75"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue(projectAddr, tfjsonpath.New("id")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("name"), knownvalue.StringExact("Operations")),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("description"), knownvalue.Null()),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("color"), knownvalue.StringExact("#E06C75")),
				},
			},
			{
				// Leaving color out keeps the current one.
				Config: projectConfig(srv.URL, `name = "Operations"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				// Drift: the app renames the project and adds a description; the plan puts it back.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						for _, p := range a.projects {
							p.Name = "Renamed in the app"
							desc := "added in the app"
							p.Description = &desc
						}
					})
				},
				Config: projectConfig(srv.URL, `name = "Operations"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(projectAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(projectAddr, tfjsonpath.New("name"), knownvalue.StringExact("Operations")),
						plancheck.ExpectKnownValue(projectAddr, tfjsonpath.New("description"), knownvalue.Null()),
					},
				},
				Check: func(*terraform.State) error {
					if !srv.hasProjectNamed("Operations") {
						return fmt.Errorf("apply did not restore the project name")
					}
					return nil
				},
			},
			{
				// Deleted in the app: the plan creates it again.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) { clear(a.projects) })
				},
				Config: projectConfig(srv.URL, `name = "Operations"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectAddr, plancheck.ResourceActionCreate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					diffID.AddStateValue(projectAddr, tfjsonpath.New("id")),
				},
			},
		},
	})
}

func TestProjectResourceValidation(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		attrs string
		want  string
	}{
		"padded name":       {`name = " Ops"`, `must not be empty or start or end with whitespace`},
		"empty description": {`name = "Ops"` + "\n" + `description = ""`, `must not be empty or start or end with whitespace`},
		"bad color":         {`name = "Ops"` + "\n" + `color = "red"`, `must be a hex colour`},
		"non-hex color":     {`name = "Ops"` + "\n" + `color = "#GGGGGG"`, `must be a hex colour`},
		"short color":       {`name = "Ops"` + "\n" + `color = "#ABC"`, `must be a hex colour`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: projectConfig(srv.URL, tc.attrs), ExpectError: regexp.MustCompile(tc.want)},
				},
			})
			if n := len(srv.recorded()); n != 0 {
				t.Fatalf("an invalid configuration sent %d requests", n)
			}
		})
	}
}

func TestProjectAndTagUpdateRefused(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		// patch sees the PATCH and returns true when it answered it.
		patch func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool
		want  string
	}{
		// Deleted after the refresh: the fake answers its own 404.
		"deleted": {
			patch: func(api *fakeAPI, _ http.ResponseWriter, _ *http.Request) bool {
				clear(api.projects)
				clear(api.tags)
				return false
			},
			want: `(?s)no longer exists on KeeperHub\.\s+Refresh\s+and\s+plan\s+again\s+to\s+create\s+it\..*HTTP 404`,
		},
		"refused": {
			patch: func(_ *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
				respond(http.StatusBadRequest, `{"error":"Name cannot be empty"}`)(w, r)
				return true
			},
			want: `(?s)KeeperHub returned an error\..*HTTP 400: Name cannot be empty`,
		},
	}
	for _, kind := range []string{"project", "tag"} {
		for name, tc := range cases {
			t.Run(kind+" "+name, func(t *testing.T) {
				t.Parallel()
				srv := newFakeServer(t)
				config := func(name string) string {
					return withProvider(srv.URL, fmt.Sprintf("resource \"keeperhub_%s\" \"test\" {\n  name = %q\n}\n", kind, name))
				}
				resource.UnitTest(t, resource.TestCase{
					ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
					Steps: []resource.TestStep{
						{Config: config("Ops")},
						{
							PreConfig: func() {
								srv.mutate(func(a *fakeAPI) {
									a.intercept = func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
										if r.Method != http.MethodPatch {
											return false
										}
										api.intercept = nil
										return tc.patch(api, w, r)
									}
								})
							},
							Config:      config("Ops renamed"),
							ExpectError: regexp.MustCompile(`(?s)Unable to update KeeperHub ` + kind + `.*` + tc.want),
						},
					},
				})
			})
		}
	}
}

func TestProjectAndTagDeleteNotFound(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"project", "tag"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: withProvider(srv.URL, "resource \"keeperhub_"+kind+"\" \"test\" {\n  name = \"Ops\"\n}\n")},
					{
						// Deleted in the app between the refresh and the destroy.
						PreConfig: func() {
							srv.mutate(func(a *fakeAPI) {
								a.intercept = func(api *fakeAPI, _ http.ResponseWriter, r *http.Request) bool {
									if r.Method == http.MethodDelete {
										clear(api.projects)
										clear(api.tags)
										api.intercept = nil
									}
									return false
								}
							})
						},
						Config: withProvider(srv.URL, ""),
					},
				},
			})
			deletes := 0
			for _, r := range srv.recorded() {
				if r.Method == http.MethodDelete {
					deletes++
				}
			}
			if deletes != 1 {
				t.Fatalf("got %d DELETE requests, want 1", deletes)
			}
		})
	}
}

// TestAccProjectResource runs against a live server named by KEEPERHUB_HOST and KEEPERHUB_API_KEY.
func TestAccProjectResource(t *testing.T) {
	name := accName()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "keeperhub_project" "test" {
  name        = %q
  description = "Created by the provider acceptance tests"
}
`, name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("color"), knownvalue.NotNull()),
				},
			},
			{ResourceName: projectAddr, ImportState: true, ImportStateVerify: true},
			{
				Config: fmt.Sprintf(`
resource "keeperhub_project" "test" {
  name  = "%s-renamed"
  color = "#7B61FF"
}
`, name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("description"), knownvalue.Null()),
					statecheck.ExpectKnownValue(projectAddr, tfjsonpath.New("color"), knownvalue.StringExact("#7B61FF")),
				},
			},
		},
	})
}
