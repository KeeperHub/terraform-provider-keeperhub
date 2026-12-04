package provider

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/keeperhub/keeperhub-go"
)

const orgAlertAddr = "keeperhub_org_failure_alert.test"

func orgAlertConfig(host, attrs string) string {
	return withProvider(host, fmt.Sprintf(`
resource "keeperhub_org_failure_alert" "test" {
%s
}
`, attrs))
}

// newOrgServer is a fake server that reports org_1 as the organization of the API key.
func newOrgServer(t *testing.T) *fakeServer {
	srv := newFakeServer(t)
	orgID := "org_1"
	srv.mutate(func(a *fakeAPI) { a.userOrganizationID = &orgID })
	return srv
}

func (f *fakeServer) orgAlerts() fakeOrgAlerts {
	var s fakeOrgAlerts
	f.mutate(func(a *fakeAPI) { s = a.orgAlerts })
	return s
}

func (f *fakeServer) orgPuts() []keeperhub.OrgFailureAlertsInput {
	var puts []keeperhub.OrgFailureAlertsInput
	f.mutate(func(a *fakeAPI) { puts = append(puts, a.orgPuts...) })
	return puts
}

// orgAlertsAreDefaults reports how the fake's settings differ from KeeperHub's defaults.
func (f *fakeServer) orgAlertsAreDefaults() error {
	s := f.orgAlerts()
	got := s
	got.version, got.channels = 0, nil
	if !reflect.DeepEqual(got, fakeOrgAlertDefaults()) || len(s.channels) != 0 {
		return fmt.Errorf("settings are %+v, want the defaults", s)
	}
	return nil
}

const orgAlertFull = `
  threshold          = 5
  time_limit_minutes = 60
  remind_daily       = false
  notify_recovery    = false
  recipient_user_ids = ["user_owner", "user_member"]
  channels = [
    { integration_id = "int_slack", destination = "#alerts", role = "always" },
    { integration_id = "int_discord", role = "backup" },
  ]
`

func TestOrgFailureAlertResource(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		CheckDestroy:             func(*terraform.State) error { return srv.orgAlertsAreDefaults() },
		Steps: []resource.TestStep{
			{
				Config: orgAlertConfig(srv.URL, orgAlertFull),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("id"), knownvalue.StringExact("org_1")),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("organization_id"), knownvalue.StringExact("org_1")),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(5)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Int64Exact(60)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("remind_daily"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("notify_recovery"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("user_owner"), knownvalue.StringExact("user_member"),
					})),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("channels"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.ObjectExact(map[string]knownvalue.Check{
							"integration_id": knownvalue.StringExact("int_slack"),
							"destination":    knownvalue.StringExact("#alerts"),
							"role":           knownvalue.StringExact("always"),
						}),
						knownvalue.ObjectExact(map[string]knownvalue.Check{
							"integration_id": knownvalue.StringExact("int_discord"),
							"destination":    knownvalue.Null(),
							"role":           knownvalue.StringExact("backup"),
						}),
					})),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(1)),
				},
			},
			{
				ResourceName:      orgAlertAddr,
				ImportState:       true,
				ImportStateId:     "organization",
				ImportStateVerify: true,
			},
			{
				// An in-place change keeps the saved channels, so KeeperHub does not check them again.
				Config: orgAlertConfig(srv.URL, strings.Replace(orgAlertFull, "threshold          = 5", "threshold          = 7", 1)),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(orgAlertAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(7)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(2)),
				},
				Check: func(*terraform.State) error {
					if n := srv.channelChecks(); n != 2 {
						return fmt.Errorf("KeeperHub checked %d channels, want only the 2 created first", n)
					}
					return nil
				},
			},
			{
				// Drift: the app changes the threshold; the plan puts it back.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						a.orgAlerts.threshold = 10
						a.orgAlerts.version++
					})
				},
				Config: orgAlertConfig(srv.URL, strings.Replace(orgAlertFull, "threshold          = 5", "threshold          = 7", 1)),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(orgAlertAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(7)),
					},
				},
			},
			{
				// Every setting left out takes KeeperHub's default.
				Config: orgAlertConfig(srv.URL, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(3)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Int64Exact(360)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("remind_daily"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("notify_recovery"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact("user_owner")})),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("channels"), knownvalue.Null()),
				},
				Check: func(*terraform.State) error { return srv.orgAlertsAreDefaults() },
			},
			{
				// Drift: the app picks other recipients; the plan returns to the owners.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						a.orgAlerts.recipientUserIDs = []string{"user_admin"}
						a.orgAlerts.version++
					})
				},
				Config: orgAlertConfig(srv.URL, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(orgAlertAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectUnknownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids")),
					},
				},
				Check: func(*terraform.State) error {
					if got := srv.orgAlerts().recipientUserIDs; got != nil {
						return fmt.Errorf("recipients are %v, want the owners", got)
					}
					return nil
				},
			},
			{
				// Time limit off.
				Config: orgAlertConfig(srv.URL, `time_limit_minutes = 0`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Int64Exact(0)),
				},
				Check: func(*terraform.State) error {
					if got := srv.orgAlerts().timeLimitMinutes; got != nil {
						return fmt.Errorf("time limit is %d, want off", *got)
					}
					return nil
				},
			},
		},
	})
}

func TestOrgFailureAlertResourceOwnersByName(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)
	owners := `recipient_user_ids = ["user_owner"]`
	emptyPlan := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	// KeeperHub stores exactly the owners as its default, which naming them or leaving them out
	// both match.
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				Config: orgAlertConfig(srv.URL, owners),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("user_owner"),
					})),
				},
				Check: func(*terraform.State) error {
					if got := srv.orgAlerts().recipientUserIDs; got != nil {
						return fmt.Errorf("recipients are %v, want the owners", got)
					}
					return nil
				},
			},
			{Config: orgAlertConfig(srv.URL, owners), ConfigPlanChecks: emptyPlan},
			{Config: orgAlertConfig(srv.URL, ""), ConfigPlanChecks: emptyPlan},
			{
				// A change elsewhere keeps the owners in the plan.
				Config: orgAlertConfig(srv.URL, `threshold = 4`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(orgAlertAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
							knownvalue.StringExact("user_owner"),
						})),
					},
				},
			},
			{
				// The default follows a new owner without a change.
				PreConfig: func() { srv.mutate(func(a *fakeAPI) { a.members["user_admin"] = "owner" }) },
				Config:    orgAlertConfig(srv.URL, `threshold = 4`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("user_admin"), knownvalue.StringExact("user_owner"),
					})),
				},
			},
		},
	})
}

func TestOrgFailureAlertResourceImportOwners(t *testing.T) {
	t.Parallel()
	for name, attrs := range map[string]string{
		"named":   `recipient_user_ids = ["user_owner"]`,
		"omitted": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newOrgServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{
						Config:             orgAlertConfig(srv.URL, attrs),
						ResourceName:       orgAlertAddr,
						ImportState:        true,
						ImportStateId:      "organization",
						ImportStatePersist: true,
					},
					{
						Config:           orgAlertConfig(srv.URL, attrs),
						ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
						Check: func(*terraform.State) error {
							if puts := srv.orgPuts(); len(puts) != 0 {
								return fmt.Errorf("settings were saved %d times after the import, want none", len(puts))
							}
							return nil
						},
					},
				},
			})
		})
	}
}

func TestOrgFailureAlertResourceCreateOverExisting(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)
	srv.mutate(func(a *fakeAPI) {
		a.orgAlerts.version, a.orgAlerts.threshold, a.orgAlerts.recipientUserIDs = 4, 9, []string{"user_admin"}
	})

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config: orgAlertConfig(srv.URL, `threshold = 4`),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(4)),
				statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact("user_owner")})),
				statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(5)),
			},
			Check: func(*terraform.State) error {
				if puts := srv.orgPuts(); len(puts) == 0 || puts[0].Version != 4 {
					return fmt.Errorf("saves were %+v, want the first to send version 4", puts)
				}
				return nil
			},
		}},
	})
}

// bumpOrgAfterNextRead answers the next read of the organization's settings, then saves over them
// as another client would.
func bumpOrgAfterNextRead(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/organizations/") {
		return false
	}
	writeJSON(w, http.StatusOK, api.orgAlertsView())
	api.orgAlerts.version++
	api.intercept = nil
	return true
}

func TestOrgFailureAlertResourceVersionConflict(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: orgAlertConfig(srv.URL, `threshold = 4`)},
			{
				// Someone saves in the app right after Terraform's refresh reads the settings.
				PreConfig:   func() { srv.mutate(func(a *fakeAPI) { a.intercept = bumpOrgAfterNextRead }) },
				Config:      orgAlertConfig(srv.URL, `threshold = 6`),
				ExpectError: regexp.MustCompile(`(?s)Unable to save KeeperHub organization failure alert settings.*changed on\s+KeeperHub,\s+outside\s+Terraform.*Refresh and plan again.*HTTP 409`),
			},
			{
				// A new plan reads the newer version and the apply goes through.
				Config: orgAlertConfig(srv.URL, `threshold = 6`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(6)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(3)),
				},
			},
		},
	})
}

func TestOrgFailureAlertResourceDeleteConflict(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: orgAlertConfig(srv.URL, `threshold = 4`)},
			{
				PreConfig:   func() { srv.mutate(func(a *fakeAPI) { a.intercept = bumpOrgAfterNextRead }) },
				Config:      withProvider(srv.URL, ""),
				ExpectError: regexp.MustCompile(`(?s)Unable to reset KeeperHub organization failure alert settings.*changed\s+on\s+KeeperHub,\s+outside\s+Terraform.*HTTP 409`),
			},
			{
				Config: withProvider(srv.URL, ""),
				Check:  func(*terraform.State) error { return srv.orgAlertsAreDefaults() },
			},
		},
	})
}

func TestOrgFailureAlertResourceOrganizationLookup(t *testing.T) {
	t.Parallel()
	empty := ""
	cases := map[string]struct {
		seed func(a *fakeAPI)
		want string
	}{
		"not reported": {
			func(*fakeAPI) {},
			`(?s)Unable to find the organization of the API key.*does not report the organization.*organizationId from\s+GET\s+/api/user`,
		},
		"empty": {
			func(a *fakeAPI) { a.userOrganizationID = &empty },
			`(?s)Unable to find the organization of the API key.*does not report the organization`,
		},
		"no user behind the key": {
			func(a *fakeAPI) {
				a.intercept = func(_ *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path != "/api/user" {
						return false
					}
					apiErrorReply(w, http.StatusBadRequest, "Auth context missing user. Please recreate the API key.")
					return true
				}
			},
			`(?s)Unable to find the organization of the API key.*no user behind the API key.*Create a new API\s+key.*HTTP 400: Auth context missing user`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.mutate(tc.seed)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{{
					Config:      orgAlertConfig(srv.URL, `threshold = 4`),
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
			for _, r := range srv.recorded() {
				if strings.HasPrefix(r.Path, "/api/organizations/") {
					t.Fatalf("%s %s was sent without a known organization", r.Method, r.Path)
				}
			}
		})
	}

	t.Run("import", func(t *testing.T) {
		t.Parallel()
		srv := newFakeServer(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{{
				Config:        orgAlertConfig(srv.URL, ""),
				ResourceName:  orgAlertAddr,
				ImportState:   true,
				ImportStateId: "organization",
				ExpectError:   regexp.MustCompile(`(?s)Unable to find the organization of the API key`),
			}},
		})
	})
}

func TestOrgFailureAlertResourceNotAvailable(t *testing.T) {
	t.Parallel()

	t.Run("on create", func(t *testing.T) {
		t.Parallel()
		srv := newOrgServer(t)
		srv.mutate(func(a *fakeAPI) { a.orgAlertsHidden = true })
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{{
				Config:      orgAlertConfig(srv.URL, `threshold = 4`),
				ExpectError: regexp.MustCompile(`(?s)Unable to read KeeperHub organization failure alert settings.*not available to\s+this\s+organization.*HTTP 404`),
			}},
		})
	})

	t.Run("after create", func(t *testing.T) {
		t.Parallel()
		srv := newOrgServer(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{
				{Config: orgAlertConfig(srv.URL, `threshold = 4`)},
				{
					PreConfig:          func() { srv.mutate(func(a *fakeAPI) { a.orgAlertsHidden = true }) },
					Config:             orgAlertConfig(srv.URL, `threshold = 4`),
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectResourceAction(orgAlertAddr, plancheck.ResourceActionCreate)},
					},
				},
			},
		})
	})

	t.Run("on destroy", func(t *testing.T) {
		t.Parallel()
		srv := newOrgServer(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{
				{Config: orgAlertConfig(srv.URL, `threshold = 4`)},
				{
					// Hidden between the refresh and the destroy.
					PreConfig: func() {
						srv.mutate(func(a *fakeAPI) {
							a.intercept = func(api *fakeAPI, _ http.ResponseWriter, r *http.Request) bool {
								if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/organizations/") {
									api.orgAlertsHidden = true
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
	})
}

func TestOrgFailureAlertResourceImportID(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config:        orgAlertConfig(srv.URL, ""),
			ResourceName:  orgAlertAddr,
			ImportState:   true,
			ImportStateId: "org_1",
			ExpectError:   regexp.MustCompile(`(?s)Unexpected import id.*imported with the id\s+"organization"`),
		}},
	})
}

func TestOrgFailureAlertResourceSavedDifferently(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config:      orgAlertConfig(srv.URL, `recipient_user_ids = ["user_owner", "user_gone"]`),
			ExpectError: regexp.MustCompile(`(?s)KeeperHub saved a different failure alert setting.*recipient_user_ids.*member of the\s+organization`),
		}},
	})
}

func TestOrgFailureAlertResourceDiscordDestination(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config:      orgAlertConfig(srv.URL, `channels = [{ integration_id = "int_discord", destination = "general", role = "always" }]`),
			ExpectError: regexp.MustCompile(`(?s)Discord channel with a destination.*int_discord is a Discord\s+connection`),
		}},
	})
	if puts := srv.orgPuts(); len(puts) != 0 {
		t.Fatalf("settings were saved %d times, want none", len(puts))
	}
}

func TestOrgFailureAlertResourceValidation(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		attrs string
		want  string
	}{
		"threshold":       {`threshold = 0`, `(?s)threshold.*between 1 and 20`},
		"time limit":      {`time_limit_minutes = 30`, `(?s)time_limit_minutes.*one of`},
		"no recipients":   {`recipient_user_ids = []`, `(?s)recipient_user_ids.*at least 1`},
		"empty channels":  {`channels = []`, `(?s)channels.*at least 1 elements`},
		"duplicate route": {`channels = [{ integration_id = "int_slack", destination = "#a", role = "always" }, { integration_id = "int_slack", destination = "#a", role = "backup" }]`, `Duplicate failure alert channel`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: orgAlertConfig(srv.URL, tc.attrs), ExpectError: regexp.MustCompile(tc.want)},
				},
			})
			if n := len(srv.recorded()); n != 0 {
				t.Fatalf("an invalid configuration sent %d requests", n)
			}
		})
	}
}

// TestAccOrgFailureAlertResource changes the failure alert settings of the API key's organization
// on a live server, then resets them to KeeperHub's defaults. It runs only when
// KEEPERHUB_ACC_ORG_FAILURE_ALERT is 1, since it overwrites the organization's settings.
func TestAccOrgFailureAlertResource(t *testing.T) {
	if os.Getenv(resource.EnvTfAcc) != "" && os.Getenv("KEEPERHUB_ACC_ORG_FAILURE_ALERT") != "1" {
		t.Skip("KEEPERHUB_ACC_ORG_FAILURE_ALERT is not 1")
	}
	config := func(threshold int) string {
		return fmt.Sprintf(`
resource "keeperhub_org_failure_alert" "test" {
  threshold          = %d
  time_limit_minutes = 0
}
`, threshold)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: config(4),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(4)),
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Int64Exact(0)),
				},
			},
			{ResourceName: orgAlertAddr, ImportState: true, ImportStateId: "organization", ImportStateVerify: true},
			{
				Config: config(6),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(6)),
				},
			},
		},
	})
}

// newOrgServerWithUnreachableOwner adds a second owner who cannot receive email, so KeeperHub's
// default emails only user_owner while it stores all the owners as that default.
func newOrgServerWithUnreachableOwner(t *testing.T) *fakeServer {
	srv := newOrgServer(t)
	srv.mutate(func(a *fakeAPI) {
		a.members["user_owner_2"] = "owner"
		a.unreachable = map[string]bool{"user_owner_2": true}
	})
	return srv
}

func TestOrgFailureAlertResourceDefaultWithUnreachableOwner(t *testing.T) {
	t.Parallel()
	srv := newOrgServerWithUnreachableOwner(t)
	storesDefault := func(*terraform.State) error {
		if got := srv.orgAlerts().recipientUserIDs; got != nil {
			return fmt.Errorf("recipients are %v, want KeeperHub's default", got)
		}
		return nil
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				// Only the owner who can receive email, which KeeperHub stores as a chosen list.
				Config: orgAlertConfig(srv.URL, `recipient_user_ids = ["user_owner"]`),
				Check: func(*terraform.State) error {
					if got := srv.orgAlerts().recipientUserIDs; !slices.Equal(got, []string{"user_owner"}) {
						return fmt.Errorf("recipients are %v, want user_owner chosen", got)
					}
					return nil
				},
			},
			{
				// Leaving them out after naming them plans a return to the default and sends it.
				Config: orgAlertConfig(srv.URL, `threshold = 4`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids")),
					},
				},
				Check: storesDefault,
			},
			{
				// The default follows the second owner once they can receive email.
				PreConfig: func() { srv.mutate(func(a *fakeAPI) { a.unreachable = nil }) },
				Config:    orgAlertConfig(srv.URL, `threshold = 4`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("user_owner"), knownvalue.StringExact("user_owner_2"),
					})),
				},
			},
		},
	})
}

func TestOrgFailureAlertResourceNamedRecipientsRemoved(t *testing.T) {
	t.Parallel()
	srv := newOrgServerWithUnreachableOwner(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				// KeeperHub keeps this as a chosen list but reports it as the default.
				Config: orgAlertConfig(srv.URL, `recipient_user_ids = ["user_owner"]`),
			},
			{
				// Removing only the attribute still plans an update that restores the default.
				Config: orgAlertConfig(srv.URL, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(orgAlertAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectUnknownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids")),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: func(*terraform.State) error {
					if got := srv.orgAlerts().recipientUserIDs; got != nil {
						return fmt.Errorf("recipients are %v, want KeeperHub's default", got)
					}
					return nil
				},
			},
		},
	})
}

func TestOrgFailureAlertResourceNamedAdminRemoved(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)
	srv.mutate(func(a *fakeAPI) { a.unreachable = map[string]bool{"user_owner": true} })

	resource.UnitTest(t, resource.TestCase{
		// Destroy cannot restore the owners as recipients, so it keeps the admin and resets the rest.
		CheckDestroy: func(*terraform.State) error {
			got := srv.orgAlerts()
			if !slices.Equal(got.recipientUserIDs, []string{"user_admin"}) || got.threshold != orgAlertDefaultThreshold {
				return fmt.Errorf("after destroy recipients are %v and threshold %d, want [user_admin] and %d",
					got.recipientUserIDs, got.threshold, orgAlertDefaultThreshold)
			}
			return nil
		},
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				// No owner can receive email, so the default is the admin; KeeperHub keeps the chosen list.
				Config: orgAlertConfig(srv.URL, `recipient_user_ids = ["user_admin"]`),
			},
			{
				// The default needs all the owners, which KeeperHub refuses while none can receive email.
				Config:      orgAlertConfig(srv.URL, ""),
				ExpectError: regexp.MustCompile(`Name the\s+recipients instead`),
			},
		},
	})
}

func TestOrgFailureAlertResourceOwnerAddedBeforeApply(t *testing.T) {
	t.Parallel()
	srv := newOrgServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: orgAlertConfig(srv.URL, "")},
			{
				// A new owner joins right after the refresh, so the apply sees other owners than the plan.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						a.intercept = func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
							if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/organizations/") {
								return false
							}
							writeJSON(w, http.StatusOK, api.orgAlertsView())
							api.members["user_owner_2"] = "owner"
							api.intercept = nil
							return true
						}
					})
				},
				Config: orgAlertConfig(srv.URL, `threshold = 4`),
			},
			{
				Config: orgAlertConfig(srv.URL, `threshold = 4`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("user_owner"), knownvalue.StringExact("user_owner_2"),
					})),
				},
			},
		},
	})
}

func TestOrgFailureAlertResourceAllOwnersWithUnreachableOwner(t *testing.T) {
	t.Parallel()
	allOwners := `recipient_user_ids = ["user_owner", "user_owner_2"]`

	t.Run("apply", func(t *testing.T) {
		t.Parallel()
		srv := newOrgServerWithUnreachableOwner(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{
				{
					// KeeperHub stores all the owners as its default and reports only the one it emails.
					Config: orgAlertConfig(srv.URL, allOwners),
					ConfigStateChecks: []statecheck.StateCheck{
						statecheck.ExpectKnownValue(orgAlertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
							knownvalue.StringExact("user_owner"), knownvalue.StringExact("user_owner_2"),
						})),
					},
				},
				{
					Config:           orgAlertConfig(srv.URL, allOwners),
					ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
				},
			},
		})
	})

	for name, attrs := range map[string]string{"import named": allOwners, "import omitted": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newOrgServerWithUnreachableOwner(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{
						Config:             orgAlertConfig(srv.URL, attrs),
						ResourceName:       orgAlertAddr,
						ImportState:        true,
						ImportStateId:      "organization",
						ImportStatePersist: true,
					},
					{
						Config:           orgAlertConfig(srv.URL, attrs),
						ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
					},
				},
			})
		})
	}
}
