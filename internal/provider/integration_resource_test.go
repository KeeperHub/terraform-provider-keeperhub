package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const integrationAddr = "keeperhub_integration.test"

func integrationConfig(host, kind, attrs string) string {
	return withProvider(host, fmt.Sprintf(`
resource "keeperhub_integration" "test" {
  type = %q
  name = "Acme on-call"
%s
}
`, kind, attrs))
}

// pagerDutyConfig is a pagerduty integration with the given credential sent at version.
func pagerDutyConfig(host, config, token string, version int) string {
	return integrationConfig(host, "pagerduty", fmt.Sprintf(`
  config = {%s}
  secret_config_wo         = { apiToken = %q }
  secret_config_wo_version = %d
`, config, token, version))
}

// storedIntegration returns a copy of the config the fake holds for the only pagerduty integration.
func (f *fakeServer) storedIntegration(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	f.mutate(func(a *fakeAPI) {
		for _, i := range a.integrations {
			if i.Type == "pagerduty" {
				out = map[string]any{}
				for k, v := range a.integrationConfigs[i.ID] {
					out[k] = v
				}
			}
		}
	})
	return out
}

// lastIntegrationWrite returns the body of the latest integration create or update.
func (f *fakeServer) lastIntegrationWrite() map[string]any {
	var out map[string]any
	f.mutate(func(a *fakeAPI) {
		if n := len(a.integrationWrites); n > 0 {
			out = a.integrationWrites[n-1]
		}
	})
	return out
}

func (f *fakeServer) integrationWriteCount() int {
	var n int
	f.mutate(func(a *fakeAPI) { n = len(a.integrationWrites) })
	return n
}

// secretAbsent fails when secret appears anywhere in the plan or the state Terraform holds.
type secretAbsent string

func (s secretAbsent) find(what string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if bytes.Contains(raw, []byte(s)) {
		return fmt.Errorf("the credential appears in the %s", what)
	}
	return nil
}

// CheckPlan leaves out the plan's copy of the configuration, which repeats the test's literals.
func (s secretAbsent) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	plan := *req.Plan
	plan.Config = nil
	resp.Error = s.find("plan", plan)
}

func (s secretAbsent) CheckState(_ context.Context, req statecheck.CheckStateRequest, resp *statecheck.CheckStateResponse) {
	resp.Error = s.find("state", req.State)
}

// wantStored checks the fake's stored config of the pagerduty integration.
func wantStored(t *testing.T, srv *fakeServer, want map[string]any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := srv.storedIntegration(t); !reflect.DeepEqual(got, want) {
			return fmt.Errorf("KeeperHub holds %v, want %v", got, want)
		}
		return nil
	}
}

// wantWrite checks a field of the latest integration write; a nil want means it was left out.
func wantWrite(srv *fakeServer, field string, want any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := srv.lastIntegrationWrite()[field]
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("the last write sent %s = %v, want %v", field, got, want)
		}
		return nil
	}
}

func TestIntegrationResource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		CheckDestroy: func(*terraform.State) error {
			if got := srv.storedIntegration(t); got != nil {
				return fmt.Errorf("destroy left the integration behind: %v", got)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: pagerDutyConfig(srv.URL, `subdomain = "acme", euRegion = "true"`, "pd-secret-one", 1),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{secretAbsent("pd-secret-one")},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					secretAbsent("pd-secret-one"),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("id"), knownvalue.StringRegexp(regexp.MustCompile(`^int_`))),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("config"), knownvalue.MapExact(map[string]knownvalue.Check{
						"subdomain": knownvalue.StringExact("acme"),
						"euRegion":  knownvalue.StringExact("true"),
					})),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("secret_config_wo"), knownvalue.Null()),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("secret_config_wo_version"), knownvalue.Int64Exact(1)),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("apiToken"),
					})),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("created_at"), knownvalue.NotNull()),
				},
				// "true" is stored as the boolean a checkbox saves.
				Check: wantStored(t, srv, map[string]any{"subdomain": "acme", "euRegion": true, "apiToken": "pd-secret-one"}),
			},
			{
				ResourceName:            integrationAddr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"secret_config_wo_version"},
			},
			{
				// A new credential without a new version is not sent.
				Config: pagerDutyConfig(srv.URL, `subdomain = "acme", euRegion = "true"`, "pd-secret-two", 1),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: wantStored(t, srv, map[string]any{"subdomain": "acme", "euRegion": true, "apiToken": "pd-secret-one"}),
			},
			{
				// A new version sends it.
				Config: pagerDutyConfig(srv.URL, `subdomain = "acme", euRegion = "true"`, "pd-secret-two", 2),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectUnknownValue(integrationAddr, tfjsonpath.New("stored_secret_keys")),
						secretAbsent("pd-secret-two"),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{secretAbsent("pd-secret-two")},
				Check: resource.ComposeAggregateTestCheckFunc(
					wantStored(t, srv, map[string]any{"subdomain": "acme", "euRegion": true, "apiToken": "pd-secret-two"}),
					wantWrite(srv, "clearedConfigKeys", nil),
				),
			},
			{
				// Removing a plain key clears it, and the credential is not sent again.
				Config: pagerDutyConfig(srv.URL, `subdomain = "acme"`, "pd-secret-two", 2),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact([]knownvalue.Check{
							knownvalue.StringExact("apiToken"),
						})),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					wantStored(t, srv, map[string]any{"subdomain": "acme", "apiToken": "pd-secret-two"}),
					wantWrite(srv, "clearedConfigKeys", []any{"euRegion"}),
					wantWrite(srv, "config", map[string]any{"subdomain": "acme"}),
				),
			},
			{
				// Drift: the app renames the integration and adds a setting; the plan puts both back.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						for i := range a.integrations {
							if a.integrations[i].Type == "pagerduty" {
								a.integrations[i].Name = "Renamed in the app"
								a.integrationConfigs[a.integrations[i].ID]["fromEmail"] = "ops@example.com"
							}
						}
					})
				},
				Config: pagerDutyConfig(srv.URL, `subdomain = "acme"`, "pd-secret-two", 2),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("name"), knownvalue.StringExact("Acme on-call")),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					wantStored(t, srv, map[string]any{"subdomain": "acme", "apiToken": "pd-secret-two"}),
					wantWrite(srv, "clearedConfigKeys", []any{"fromEmail"}),
					wantWrite(srv, "name", "Acme on-call"),
				),
			},
			{
				// An empty set of credentials at a new version removes the stored ones.
				Config: integrationConfig(srv.URL, "pagerduty", `
  config                   = { subdomain = "acme" }
  secret_config_wo         = {}
  secret_config_wo_version = 3
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact(nil)),
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					wantStored(t, srv, map[string]any{"subdomain": "acme"}),
					wantWrite(srv, "clearedConfigKeys", []any{"apiToken"}),
				),
			},
			{
				// Deleted in the app: the plan creates it again.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						a.integrations = a.integrations[:len(a.integrations)-1]
					})
				},
				Config: pagerDutyConfig(srv.URL, `subdomain = "acme"`, "pd-secret-three", 3),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionCreate)},
				},
				Check: wantStored(t, srv, map[string]any{"subdomain": "acme", "apiToken": "pd-secret-three"}),
			},
		},
	})
}

func TestIntegrationResourceWithoutSecrets(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				Config: integrationConfig(srv.URL, "pagerduty", ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("config"), knownvalue.Null()),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact(nil)),
				},
				Check: wantWrite(srv, "config", map[string]any{}),
			},
			{
				// Rename only: config and credentials are left alone.
				Config: withProvider(srv.URL, `
resource "keeperhub_integration" "test" {
  type = "pagerduty"
  name = "Renamed"
}
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					wantWrite(srv, "config", nil),
					wantWrite(srv, "clearedConfigKeys", nil),
					wantWrite(srv, "name", "Renamed"),
				),
			},
		},
	})
}

func TestIntegrationResourceDroppingSecretsKeepsThem(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: pagerDutyConfig(srv.URL, `subdomain = "acme"`, "pd-secret-one", 1)},
			{
				// Terraform stops managing the credential; KeeperHub keeps it.
				Config: integrationConfig(srv.URL, "pagerduty", `config = { subdomain = "acme" }`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact([]knownvalue.Check{
							knownvalue.StringExact("apiToken"),
						})),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					wantStored(t, srv, map[string]any{"subdomain": "acme", "apiToken": "pd-secret-one"}),
					wantWrite(srv, "clearedConfigKeys", nil),
				),
			},
		},
	})
}

func TestIntegrationResourceTypeChangeReplaces(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: pagerDutyConfig(srv.URL, `subdomain = "acme"`, "pd-secret-one", 1)},
			{
				Config: integrationConfig(srv.URL, "telegram", `
  secret_config_wo         = { botToken = "tg-secret" }
  secret_config_wo_version = 1
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionDestroyBeforeCreate),
						plancheck.ExpectUnknownValue(integrationAddr, tfjsonpath.New("stored_secret_keys")),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					secretAbsent("tg-secret"),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("botToken"),
					})),
				},
				Check: func(*terraform.State) error {
					if got := srv.storedIntegration(t); got != nil {
						return fmt.Errorf("the pagerduty integration was not destroyed: %v", got)
					}
					return nil
				},
			},
		},
	})
}

func TestIntegrationResourceValidation(t *testing.T) {
	t.Parallel()
	const pd = "type = \"pagerduty\"\nname = \"Ops\"\n"
	cases := map[string]struct {
		body string
		want string
	}{
		"wallet":           {"type = \"web3\"\nname = \"Ops\"", `(?s)Wallet integration managed by KeeperHub.*keeperhub_integration\s+data\s+source`},
		"padded name":      {"type = \"slack\"\nname = \"Ops \"", `must not be empty or start or end with whitespace`},
		"key in both":      {pd + "config = { apiToken = \"a\" }\nsecret_config_wo = { apiToken = \"b\" }\nsecret_config_wo_version = 1", `(?s)Integration key set twice.*"apiToken"`},
		"empty secret":     {pd + "secret_config_wo = { apiToken = \"\" }\nsecret_config_wo_version = 1", `(?s)secret_config_wo.*at least 1`},
		"version alone":    {pd + "secret_config_wo_version = 1", `(?s)secret_config_wo.*must be specified`},
		"secrets alone":    {pd + "secret_config_wo = { apiToken = \"a\" }", `(?s)secret_config_wo_version.*must be specified`},
		"empty config key": {pd + "config = { \"\" = \"a\" }", `(?s)config.*at least 1`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{{
					Config:      withProvider(srv.URL, "resource \"keeperhub_integration\" \"test\" {\n"+tc.body+"\n}\n"),
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
			if n := len(srv.recorded()); n != 0 {
				t.Fatalf("an invalid configuration sent %d requests", n)
			}
		})
	}
}

func TestIntegrationResourceSavedDifferently(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		attrs string
		want  string
	}{
		"credential in config": {
			`config = { subdomain = "acme", apiToken = "pd-secret-plain" }`,
			`(?s)KeeperHub saved a different integration setting.*"apiToken" is a credential for\s+pagerduty.*Move it from config to\s+secret_config_wo`,
		},
		"setting in secrets": {
			"secret_config_wo = { subdomain = \"acme\" }\nsecret_config_wo_version = 1",
			`(?s)KeeperHub saved a different integration setting.*"subdomain" is not a credential.*Move it from\s+secret_config_wo to config`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: integrationConfig(srv.URL, "pagerduty", tc.attrs), ExpectError: regexp.MustCompile(tc.want)},
				},
			})
		})
	}
}

func TestIntegrationResourceImportWallet(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config:        integrationConfig(srv.URL, "slack", ""),
			ResourceName:  integrationAddr,
			ImportState:   true,
			ImportStateId: "int_wallet",
			ExpectError:   regexp.MustCompile(`(?s)Wallet integration managed by KeeperHub.*int_wallet is the organization's\s+wallet`),
		}},
	})
}

func TestIntegrationResourceUpdateAndDeleteNotFound(t *testing.T) {
	t.Parallel()
	// Deleted in the app after the refresh, before the write.
	deleteOn := func(method string) func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
		return func(api *fakeAPI, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method == method {
				api.integrations = api.integrations[:len(api.integrations)-1]
				api.intercept = nil
			}
			return false
		}
	}

	t.Run("update", func(t *testing.T) {
		t.Parallel()
		srv := newFakeServer(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{
				{Config: integrationConfig(srv.URL, "pagerduty", "")},
				{
					PreConfig:   func() { srv.mutate(func(a *fakeAPI) { a.intercept = deleteOn(http.MethodPut) }) },
					Config:      integrationConfig(srv.URL, "pagerduty", `config = { subdomain = "acme" }`),
					ExpectError: regexp.MustCompile(`(?s)Unable to update KeeperHub integration.*no longer exists on KeeperHub\.\s+Refresh\s+and\s+plan\s+again.*HTTP 404`),
				},
			},
		})
	})

	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		srv := newFakeServer(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{
				{Config: integrationConfig(srv.URL, "pagerduty", "")},
				{
					PreConfig: func() { srv.mutate(func(a *fakeAPI) { a.intercept = deleteOn(http.MethodDelete) }) },
					Config:    withProvider(srv.URL, ""),
				},
			},
		})
		if n := srv.integrationWriteCount(); n != 1 {
			t.Fatalf("got %d integration writes, want only the create", n)
		}
	})
}

// TestAccIntegrationResource creates a PagerDuty integration with a made-up token on a live
// server named by KEEPERHUB_HOST and KEEPERHUB_API_KEY, rotates the token and destroys it.
func TestAccIntegrationResource(t *testing.T) {
	name := accName()
	config := func(token string, version int) string {
		return fmt.Sprintf(`
resource "keeperhub_integration" "test" {
  type = "pagerduty"
  name = %q
  config = {
    subdomain = "acme"
    euRegion  = "false"
  }
  secret_config_wo         = { apiToken = %q }
  secret_config_wo_version = %d
}
`, name, token, version)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: config("tfacc-token-one", 1),
				ConfigStateChecks: []statecheck.StateCheck{
					secretAbsent("tfacc-token-one"),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("config"), knownvalue.MapExact(map[string]knownvalue.Check{
						"subdomain": knownvalue.StringExact("acme"),
						"euRegion":  knownvalue.StringExact("false"),
					})),
					statecheck.ExpectKnownValue(integrationAddr, tfjsonpath.New("stored_secret_keys"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("apiToken"),
					})),
				},
			},
			{
				ResourceName:            integrationAddr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"secret_config_wo_version"},
			},
			{
				Config:            config("tfacc-token-two", 2),
				ConfigStateChecks: []statecheck.StateCheck{secretAbsent("tfacc-token-two")},
			},
		},
	})
}

func TestIntegrationResourceCreateReadBackFails(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.mutate(func(a *fakeAPI) {
		a.intercept = func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodGet || r.URL.Path == "/api/integrations" {
				return false
			}
			api.intercept = nil
			apiErrorReply(w, http.StatusForbidden, "Insufficient scope")
			return true
		}
	})

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				Config:      integrationConfig(srv.URL, "pagerduty", ""),
				ExpectError: regexp.MustCompile(`(?s)Unable to read the new KeeperHub integration.*HTTP 403`),
			},
			{
				// The integration was kept in state, so the next apply replaces it instead of leaving it behind.
				Config: integrationConfig(srv.URL, "pagerduty", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(integrationAddr, plancheck.ResourceActionReplace)},
				},
				Check: func(*terraform.State) error {
					var n int
					srv.mutate(func(a *fakeAPI) {
						for _, i := range a.integrations {
							if i.Type == "pagerduty" {
								n++
							}
						}
					})
					if n != 1 {
						return fmt.Errorf("KeeperHub holds %d pagerduty integrations, want 1", n)
					}
					return nil
				},
			},
		},
	})
}
