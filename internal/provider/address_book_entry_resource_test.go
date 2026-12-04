package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/keeperhub/keeperhub-go"
)

const (
	addressBookAddr = "keeperhub_address_book_entry.test"
	// checksummedAddress is an EIP-55 example address; otherAddress is another valid address.
	checksummedAddress = "0x52908400098527886E0F7030069857D2E4169EE7"
	otherAddress       = "0xde709f2102306220921060314715629080e2fb77"
)

func addressBookConfig(host, label, address string) string {
	return withProvider(host, fmt.Sprintf(`
resource "keeperhub_address_book_entry" "test" {
  label   = %q
  address = %q
}
`, label, address))
}

func (f *fakeServer) addressBook() []keeperhub.AddressBookEntry {
	var out []keeperhub.AddressBookEntry
	f.mutate(func(a *fakeAPI) { out = append(out, a.addressBook...) })
	return out
}

func (f *fakeServer) addressPatches() []keeperhub.AddressBookInput {
	var out []keeperhub.AddressBookInput
	f.mutate(func(a *fakeAPI) { out = append(out, a.addressPatches...) })
	return out
}

// lastPatchAddress checks the address the latest update sent, where "" means it sent none.
func lastPatchAddress(srv *fakeServer, want string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		patches := srv.addressPatches()
		if len(patches) == 0 {
			return fmt.Errorf("no update was sent")
		}
		if got := deref(patches[len(patches)-1].Address); got != want {
			return fmt.Errorf("the last update sent address %q, want %q", got, want)
		}
		return nil
	}
}

func TestAddressBookEntryResource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	lower := strings.ToLower(checksummedAddress)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		CheckDestroy: func(*terraform.State) error {
			if n := len(srv.addressBook()); n != 0 {
				return fmt.Errorf("%d entries left after destroy", n)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: addressBookConfig(srv.URL, "Treasury", checksummedAddress),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("id"), knownvalue.StringRegexp(regexp.MustCompile(`^ab_`))),
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("label"), knownvalue.StringExact("Treasury")),
					// The configured letter case stays in state.
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("address"), knownvalue.StringExact(checksummedAddress)),
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("created_at"), knownvalue.NotNull()),
				},
				Check: func(*terraform.State) error {
					if got := srv.addressBook(); len(got) != 1 || got[0].Address != lower {
						return fmt.Errorf("KeeperHub holds %+v, want the address in lower case", got)
					}
					return nil
				},
			},
			{
				ResourceName:            addressBookAddr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"address"},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if got := states[0].Attributes["address"]; got != lower {
						return fmt.Errorf("imported address %q, want %q", got, lower)
					}
					return nil
				},
			},
			{
				// The stored lower case never shows as drift.
				Config: addressBookConfig(srv.URL, "Treasury", checksummedAddress),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				// Terraform shows a change of letter case in the configuration, but it saves nothing new.
				Config: addressBookConfig(srv.URL, "Treasury", lower),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("address"), knownvalue.StringExact(lower)),
				},
				Check: lastPatchAddress(srv, ""),
			},
			{
				// A new label leaves the address out of the update.
				Config: addressBookConfig(srv.URL, "Main treasury", checksummedAddress),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addressBookAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("label"), knownvalue.StringExact("Main treasury")),
				},
				Check: lastPatchAddress(srv, ""),
			},
			{
				// A new address is updated in place.
				Config: addressBookConfig(srv.URL, "Main treasury", otherAddress),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addressBookAddr, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("address"), knownvalue.StringExact(otherAddress)),
				},
				Check: lastPatchAddress(srv, otherAddress),
			},
			{
				// Drift: the app relabels the entry; the plan puts the label back.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) { a.addressBook[0].Label = "Renamed in the app" })
				},
				Config: addressBookConfig(srv.URL, "Main treasury", otherAddress),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(addressBookAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("label"), knownvalue.StringExact("Main treasury")),
					},
				},
			},
			{
				// Deleted in the app: the plan creates it again.
				PreConfig: func() {
					srv.mutate(func(a *fakeAPI) { a.addressBook = nil })
				},
				Config: addressBookConfig(srv.URL, "Main treasury", otherAddress),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addressBookAddr, plancheck.ResourceActionCreate)},
				},
			},
		},
	})
}

func TestAddressBookEntryResourceDuplicateAddress(t *testing.T) {
	t.Parallel()

	t.Run("on create", func(t *testing.T) {
		t.Parallel()
		srv := newFakeServer(t)
		srv.mutate(func(a *fakeAPI) {
			a.addressBook = []keeperhub.AddressBookEntry{{ID: "ab_seed", Label: "Seed", Address: strings.ToLower(checksummedAddress)}}
		})
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{{
				Config:      addressBookConfig(srv.URL, "Treasury", checksummedAddress),
				ExpectError: regexp.MustCompile(`(?s)Address already in the address book.*Entry ab_seed \("Seed"\) already holds\s+` + checksummedAddress + `.*import\s+it`),
			}},
		})
	})

	t.Run("on update", func(t *testing.T) {
		t.Parallel()
		srv := newFakeServer(t)
		two := func(second string) string {
			return withProvider(srv.URL, fmt.Sprintf(`
resource "keeperhub_address_book_entry" "first" {
  label   = "First"
  address = %q
}

resource "keeperhub_address_book_entry" "test" {
  label   = "Second"
  address = %q
}
`, checksummedAddress, second))
		}
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
			Steps: []resource.TestStep{
				{Config: two(otherAddress)},
				{
					Config:      two(strings.ToLower(checksummedAddress)),
					ExpectError: regexp.MustCompile(`(?s)Address already in the address book.*Entry ab_\d+ \("First"\) already holds`),
				},
			},
		})
	})
}

func TestAddressBookEntryResourceValidation(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		label   string
		address string
		want    string
	}{
		"no 0x":       {"Ops", strings.TrimPrefix(otherAddress, "0x"), `must be an EVM address`},
		"too short":   {"Ops", otherAddress[:41], `must be an EVM address`},
		"not hex":     {"Ops", "0x" + strings.Repeat("g", 40), `must be an EVM address`},
		"padded":      {"Ops", " " + otherAddress, `must be an EVM address`},
		"padded name": {"Ops ", otherAddress, `must not be empty or start or end with whitespace`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{Config: addressBookConfig(srv.URL, tc.label, tc.address), ExpectError: regexp.MustCompile(tc.want)},
				},
			})
			if n := len(srv.recorded()); n != 0 {
				t.Fatalf("an invalid configuration sent %d requests", n)
			}
		})
	}
}

func TestAddressBookEntryResourceGoneOnWrite(t *testing.T) {
	t.Parallel()
	// Deleted in the app after the refresh, before the write.
	deleteOn := func(method string) func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool {
		return func(api *fakeAPI, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method == method {
				api.addressBook = nil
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
				{Config: addressBookConfig(srv.URL, "Treasury", otherAddress)},
				{
					PreConfig:   func() { srv.mutate(func(a *fakeAPI) { a.intercept = deleteOn(http.MethodPatch) }) },
					Config:      addressBookConfig(srv.URL, "Renamed", otherAddress),
					ExpectError: regexp.MustCompile(`(?s)Unable to update KeeperHub address book entry.*no longer exists on\s+KeeperHub\.\s+Refresh\s+and\s+plan\s+again.*HTTP 404`),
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
				{Config: addressBookConfig(srv.URL, "Treasury", otherAddress)},
				{
					PreConfig: func() { srv.mutate(func(a *fakeAPI) { a.intercept = deleteOn(http.MethodDelete) }) },
					Config:    withProvider(srv.URL, ""),
				},
			},
		})
	})
}

// TestAccAddressBookEntryResource runs against a live server named by KEEPERHUB_HOST and
// KEEPERHUB_API_KEY with a random address, so it does not clash with an existing entry.
func TestAccAddressBookEntryResource(t *testing.T) {
	name := accName()
	address := "0x" + acctest.RandStringFromCharSet(40, "0123456789abcdef")
	config := func(label string) string {
		return fmt.Sprintf(`
resource "keeperhub_address_book_entry" "test" {
  label   = %q
  address = %q
}
`, label, address)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: config(name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("address"), knownvalue.StringExact(address)),
				},
			},
			{ResourceName: addressBookAddr, ImportState: true, ImportStateVerify: true},
			{
				Config: config(name + "-renamed"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addressBookAddr, tfjsonpath.New("label"), knownvalue.StringExact(name+"-renamed")),
				},
			},
		},
	})
}
