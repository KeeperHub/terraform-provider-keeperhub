package provider

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const alertAddr = "keeperhub_workflow_failure_alert.test"

func alertConfig(host, attrs string) string {
	return withProvider(host, fmt.Sprintf(`
resource "keeperhub_workflow_failure_alert" "test" {
  workflow_id = "wf_scheduled"
%s
}
`, attrs))
}

const alertFull = `
  threshold          = 5
  time_limit_minutes = 60
  recipient_user_ids = ["user_owner", "user_member"]
  disable_workflow   = true
  channels = [
    { integration_id = "int_slack", destination = "#alerts", role = "always" },
    { integration_id = "int_discord", role = "backup" },
  ]
`

// alerts returns a copy of the fake's stored settings of workflow wf_scheduled.
func (f *fakeServer) alerts() fakeAlerts {
	var s fakeAlerts
	f.mutate(func(a *fakeAPI) { s = *a.alerts["wf_scheduled"] })
	return s
}

func (f *fakeServer) putVersions() []int {
	var v []int
	f.mutate(func(a *fakeAPI) { v = append(v, a.putVersions...) })
	return v
}

func (f *fakeServer) channelChecks() int {
	var n int
	f.mutate(func(a *fakeAPI) { n = a.channelChecks })
	return n
}

func TestWorkflowFailureAlertResource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		CheckDestroy: func(*terraform.State) error {
			s := srv.alerts()
			if s.threshold != nil || s.timeLimitMinutes != nil || s.recipientUserIDs != nil ||
				s.customChannels || s.disableWorkflow || len(s.channels) != 0 {
				return fmt.Errorf("destroy left settings behind: %+v", s)
			}
			if s.pausedUntil == nil {
				return fmt.Errorf("destroy resumed a pause set in the app")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: alertConfig(srv.URL, alertFull),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("id"), knownvalue.StringExact("wf_scheduled")),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(5)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Int64Exact(60)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("user_owner"), knownvalue.StringExact("user_member"),
					})),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("channels"), knownvalue.SetExact([]knownvalue.Check{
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
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("disable_workflow"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("applies"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(1)),
				},
			},
			{
				ResourceName:      alertAddr,
				ImportState:       true,
				ImportStateId:     "wf_scheduled",
				ImportStateVerify: true,
			},
			{
				// An in-place change keeps the saved channels, so KeeperHub does not check them again.
				Config: alertConfig(srv.URL, `
  threshold          = 7
  recipient_user_ids = ["user_owner", "user_member"]
  disable_workflow   = true
  channels = [
    { integration_id = "int_slack", destination = "#alerts", role = "always" },
    { integration_id = "int_discord", role = "backup" },
  ]
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(alertAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(7)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Null()),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(2)),
				},
				Check: func(*terraform.State) error {
					if n := srv.channelChecks(); n != 2 {
						return fmt.Errorf("KeeperHub checked %d channels, want only the 2 created first", n)
					}
					return nil
				},
			},
			{
				// Drift: the app changes the threshold and pauses alerts. The plan restores the
				// threshold and the apply leaves the pause alone.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						s := a.alerts["wf_scheduled"]
						ten, until, reason := 10, "2026-03-05T00:00:00.000Z", "maintenance"
						s.threshold, s.pausedUntil, s.pauseReason = &ten, &until, &reason
						s.version++
					})
				},
				Config: alertConfig(srv.URL, `
  threshold          = 7
  recipient_user_ids = ["user_owner", "user_member"]
  disable_workflow   = true
  channels           = []
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(alertAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(7)),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("channels"), knownvalue.SetExact(nil)),
				},
				Check: func(*terraform.State) error {
					s := srv.alerts()
					if s.pausedUntil == nil || *s.pauseReason != "maintenance" {
						return fmt.Errorf("the apply resumed or changed the pause: %+v", s)
					}
					if !s.customChannels || len(s.channels) != 0 {
						return fmt.Errorf("channels = [] did not clear the workflow's channels: %+v", s)
					}
					return nil
				},
			},
			{
				// Following the organization again: every setting left out.
				Config: alertConfig(srv.URL, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Null()),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.Null()),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("channels"), knownvalue.Null()),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("disable_workflow"), knownvalue.Bool(false)),
				},
			},
			{
				// Reset in the app: drift that the plan puts back.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) {
						s := a.alerts["wf_scheduled"]
						s.disableWorkflow = true
						s.version++
					})
				},
				Config: alertConfig(srv.URL, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(alertAddr, plancheck.ResourceActionUpdate)},
				},
			},
		},
	})
}

func TestWorkflowFailureAlertResourceVersionConflict(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: alertConfig(srv.URL, `threshold = 4`)},
			{
				// Someone saves in the app right after Terraform's refresh reads the settings.
				PreConfig:   func() { srv.mutate(func(a *fakeAPI) { a.intercept = bumpAfterNextRead }) },
				Config:      alertConfig(srv.URL, `threshold = 6`),
				ExpectError: regexp.MustCompile(`(?s)Unable to save KeeperHub failure alert settings.*changed on KeeperHub,\s+outside\s+Terraform.*Refresh and plan again.*HTTP 409`),
			},
			{
				// A new plan reads the newer version and the apply goes through.
				Config: alertConfig(srv.URL, `threshold = 6`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(6)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(3)),
				},
			},
		},
	})
}

func TestWorkflowFailureAlertResourceWorkflowDeleted(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: alertConfig(srv.URL, `threshold = 4`)},
			{
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) { delete(a.alerts, "wf_scheduled") })
				},
				Config:             alertConfig(srv.URL, `threshold = 4`),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectResourceAction(alertAddr, plancheck.ResourceActionCreate)},
				},
			},
			{
				Config:      alertConfig(srv.URL, `threshold = 4`),
				ExpectError: regexp.MustCompile(`(?s)Unable to read KeeperHub failure alert settings.*workflow does not exist`),
			},
		},
	})
}

func TestWorkflowFailureAlertResourceSavedDifferently(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		attrs string
		want  string
	}{
		"unknown recipient": {
			`recipient_user_ids = ["user_owner", "user_gone"]`,
			`(?s)KeeperHub saved a different failure alert setting.*recipient_user_ids.*member of the\s+organization`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: alertConfig(srv.URL, tc.attrs), ExpectError: regexp.MustCompile(tc.want)},
				},
			})
		})
	}
}

func TestWorkflowFailureAlertResourceDiscordDestination(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"one":           `channels = [{ integration_id = "int_discord", destination = "general", role = "always" }]`,
		"same, twice":   `channels = [{ integration_id = "int_discord", destination = "a", role = "always" }, { integration_id = "int_discord", destination = "b", role = "backup" }]`,
		"one of a pair": `channels = [{ integration_id = "int_slack", destination = "#a", role = "always" }, { integration_id = "int_discord", destination = "b", role = "backup" }]`,
	}
	for name, attrs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{{
					Config:      alertConfig(srv.URL, attrs),
					ExpectError: regexp.MustCompile(`(?s)Discord channel with a destination.*int_discord is a Discord\s+connection.*Leave\s+destination out`),
				}},
			})
			if v := srv.putVersions(); len(v) != 0 {
				t.Fatalf("settings were saved %d times, want none", len(v))
			}
		})
	}
}

func TestWorkflowFailureAlertResourceDiscordCheckSkipped(t *testing.T) {
	t.Parallel()
	// Without a destination there is nothing to check, so no integration is looked up.
	cases := map[string]string{
		"no channels":           `threshold = 4`,
		"empty channels":        `channels = []`,
		"no destination at all": `channels = [{ integration_id = "int_discord", role = "always" }]`,
	}
	for name, attrs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps:                    []resource.TestStep{{Config: alertConfig(srv.URL, attrs)}},
			})
			if n := srv.countPath("/api/integrations"); n != 0 {
				t.Fatalf("got %d integration lookups, want none", n)
			}
			if v := srv.putVersions(); len(v) == 0 {
				t.Fatal("the settings were never saved")
			}
		})
	}
}

func TestWorkflowFailureAlertResourceDiscordCheckFails(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		status int
		want   string
	}{
		"server error": {http.StatusInternalServerError, `(?s)Unable to list KeeperHub integrations.*HTTP 500`},
		"not found": {http.StatusNotFound,
			`(?s)Unable to list KeeperHub integrations.*no integrations endpoint here.*HTTP 404`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.mutate(func(a *fakeAPI) {
				a.intercept = func(_ *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path != "/api/integrations" {
						return false
					}
					respond(tc.status, `{"error":"unavailable"}`)(w, r)
					return true
				}
			})
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{{
					Config:      alertConfig(srv.URL, `channels = [{ integration_id = "int_slack", destination = "#a", role = "always" }]`),
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
			if v := srv.putVersions(); len(v) != 0 {
				t.Fatalf("settings were saved %d times, want none", len(v))
			}
		})
	}
}

func TestWorkflowFailureAlertResourceCreateOverExisting(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.mutate(func(a *fakeAPI) {
		s := a.alerts["wf_scheduled"]
		nine := 9
		s.version, s.threshold, s.recipientUserIDs, s.disableWorkflow = 3, &nine, []string{"user_admin"}, true
	})

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{{
			Config: alertConfig(srv.URL, `threshold = 4`),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(4)),
				statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("recipient_user_ids"), knownvalue.Null()),
				statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("disable_workflow"), knownvalue.Bool(false)),
				statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("version"), knownvalue.Int64Exact(4)),
			},
			Check: func(*terraform.State) error {
				if v := srv.putVersions(); len(v) == 0 || v[0] != 3 {
					return fmt.Errorf("saves sent versions %v, want the first to send 3", v)
				}
				return nil
			},
		}},
	})
}

func TestWorkflowFailureAlertResourceDeleteSendsStateVersion(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{Config: alertConfig(srv.URL, `threshold = 4`)},
			{
				// Someone saves in the app right after the refresh before destroy.
				PreConfig:   func() { srv.mutate(func(a *fakeAPI) { a.intercept = bumpAfterNextRead }) },
				Config:      withProvider(srv.URL, ""),
				ExpectError: regexp.MustCompile(`(?s)Unable to reset KeeperHub failure alert settings.*changed on\s+KeeperHub,\s+outside\s+Terraform.*HTTP 409`),
			},
			{
				// A new plan reads the newer version and the destroy goes through.
				Config: withProvider(srv.URL, ""),
				Check: func(*terraform.State) error {
					if s := srv.alerts(); s.threshold != nil {
						return fmt.Errorf("destroy left threshold %d behind", *s.threshold)
					}
					return nil
				},
			},
		},
	})
}

func TestWorkflowFailureAlertResourceDeleteNotFound(t *testing.T) {
	t.Parallel()
	// The workflow disappears after the refresh, before the read or the save of the destroy.
	cases := map[string]func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool{
		"on read": func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/failure-alerts") {
				return false
			}
			writeJSON(w, http.StatusOK, api.alerts["wf_scheduled"].view("wf_scheduled"))
			delete(api.alerts, "wf_scheduled")
			api.intercept = nil
			return true
		},
		"on save": func(api *fakeAPI, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPut {
				delete(api.alerts, "wf_scheduled")
				api.intercept = nil
			}
			return false
		},
	}
	for name, intercept := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: alertConfig(srv.URL, `threshold = 4`)},
					{
						PreConfig: func() { srv.mutate(func(a *fakeAPI) { a.intercept = intercept }) },
						Config:    withProvider(srv.URL, ""),
					},
				},
			})
			if n := srv.countPath("/api/workflows/wf_scheduled/failure-alerts"); n == 0 {
				t.Fatal("no request reached the failure alert route")
			}
		})
	}
}

// bumpAfterNextRead answers the next read of wf_scheduled's settings, then saves over them
// as another client would.
func bumpAfterNextRead(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/failure-alerts") {
		return false
	}
	s := api.alerts["wf_scheduled"]
	writeJSON(w, http.StatusOK, s.view("wf_scheduled"))
	s.version++
	api.intercept = nil
	return true
}

func TestWorkflowFailureAlertResourceValidation(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		attrs string
		want  string
	}{
		"threshold":         {`threshold = 21`, `(?s)threshold.*between 1 and 20`},
		"time limit":        {`time_limit_minutes = 30`, `(?s)time_limit_minutes.*one of`},
		"no recipients":     {`recipient_user_ids = []`, `(?s)recipient_user_ids.*at least 1`},
		"role":              {`channels = [{ integration_id = "int_slack", destination = "#a", role = "sometimes" }]`, `(?s)role.*one of`},
		"padded dest":       {`channels = [{ integration_id = "int_slack", destination = " #a", role = "always" }]`, `(?s)destination`},
		"duplicate route":   {`channels = [{ integration_id = "int_slack", destination = "#a", role = "always" }, { integration_id = "int_slack", destination = "#a", role = "backup" }]`, `Duplicate failure alert channel`},
		"duplicate discord": {`channels = [{ integration_id = "int_discord", role = "always" }, { integration_id = "int_discord", role = "backup" }]`, `Duplicate failure alert channel`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: alertConfig(srv.URL, tc.attrs), ExpectError: regexp.MustCompile(tc.want)},
				},
			})
			if n := len(srv.recorded()); n != 0 {
				t.Fatalf("an invalid configuration sent %d requests", n)
			}
		})
	}
}

// TestAccWorkflowFailureAlertResource changes the failure alert settings of the workflow named by
// KEEPERHUB_ACC_WORKFLOW_ID on a live server, then resets them to follow the organization.
func TestAccWorkflowFailureAlertResource(t *testing.T) {
	workflowID := os.Getenv("KEEPERHUB_ACC_WORKFLOW_ID")
	if os.Getenv(resource.EnvTfAcc) != "" && workflowID == "" {
		t.Skip("KEEPERHUB_ACC_WORKFLOW_ID is not set")
	}
	config := func(threshold int) string {
		return fmt.Sprintf(`
resource "keeperhub_workflow_failure_alert" "test" {
  workflow_id        = %q
  threshold          = %d
  time_limit_minutes = 0
}
`, workflowID, threshold)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: config(4),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(4)),
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("time_limit_minutes"), knownvalue.Int64Exact(0)),
				},
			},
			{ResourceName: alertAddr, ImportState: true, ImportStateId: workflowID, ImportStateVerify: true},
			{
				Config: config(6),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("threshold"), knownvalue.Int64Exact(6)),
				},
			},
		},
	})
}
