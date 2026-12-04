package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// withProvider prefixes body with a provider block pointing at host.
func withProvider(host, body string) string {
	return fmt.Sprintf(`
provider "keeperhub" {
  host    = %q
  api_key = "test-key"
}
`, host) + body
}

func chainsConfig(host string) string {
	return withProvider(host, `
data "keeperhub_chains" "all" {}
`)
}

// The Terraform tests below call t.Parallel and resource.UnitTest: resource.ParallelTest
// is for acceptance tests and skips without TF_ACC.

func TestChainsDataSource(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
		Steps: []resource.TestStep{
			{
				Config: chainsConfig(srv.URL),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.keeperhub_chains.all", tfjsonpath.New("chains"), knownvalue.ListExact([]knownvalue.Check{
						knownvalue.ObjectExact(map[string]knownvalue.Check{
							"id":         knownvalue.StringExact("chain_eth"),
							"chain_id":   knownvalue.Int64Exact(1),
							"name":       knownvalue.StringExact("Ethereum"),
							"symbol":     knownvalue.StringExact("ETH"),
							"chain_type": knownvalue.StringExact("evm"),
							"is_testnet": knownvalue.Bool(false),
							"is_enabled": knownvalue.Bool(true),
						}),
						knownvalue.ObjectExact(map[string]knownvalue.Check{
							"id":         knownvalue.StringExact("chain_sep"),
							"chain_id":   knownvalue.Int64Exact(11155111),
							"name":       knownvalue.StringExact("Sepolia"),
							"symbol":     knownvalue.StringExact("ETH"),
							"chain_type": knownvalue.StringExact("evm"),
							"is_testnet": knownvalue.Bool(true),
							"is_enabled": knownvalue.Bool(true),
						}),
					})),
				},
			},
		},
	})

	if srv.countPath("/api/chains") == 0 {
		t.Fatal("the data source never called /api/chains")
	}
}

func TestChainsDataSourceErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"not found": {
			handler: respond(http.StatusNotFound, `{"error":"not_found","request_id":"req_404"}`),
			want:    `(?s)Unable to list KeeperHub chains.*Check that host points at a KeeperHub\s+server.*HTTP 404.*Request ID: req_404`,
		},
		"unauthorized": {
			handler: respond(http.StatusUnauthorized, `{"error":"unauthorized"}`),
			want:    `(?s)Unable to list KeeperHub chains.*rejected the API key`,
		},
		"not JSON": {
			handler: respond(http.StatusOK, `<html>sign in</html>`),
			want:    `(?s)Unable to list KeeperHub chains.*could not read`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			srv.chainsHandler = tc.handler

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(testProvider(emptyEnv)),
				Steps: []resource.TestStep{
					{
						Config:      chainsConfig(srv.URL),
						ExpectError: regexp.MustCompile(tc.want),
					},
				},
			})
		})
	}
}

func TestChainsDataSourceReadTimesOut(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	srv.chainsHandler = hang

	start := time.Now()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(withReadTimeout(testProvider(emptyEnv), 500*time.Millisecond)),
		Steps: []resource.TestStep{
			{
				Config:      chainsConfig(srv.URL),
				ExpectError: regexp.MustCompile(`(?s)Unable to list KeeperHub chains.*timed out`),
			},
		},
	})
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("plan took %s, want the read bounded by the timeout", elapsed)
	}
}

// TestAccChainsDataSource runs against a live server named by KEEPERHUB_HOST and KEEPERHUB_API_KEY.
// Access proxy credentials, when needed, come from the same environment variables the provider reads.
func TestAccChainsDataSource(t *testing.T) {
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(New(testVersion)()),
		Steps: []resource.TestStep{
			{
				Config: `
provider "keeperhub" {}

data "keeperhub_chains" "all" {}
`,
				Check: resource.TestCheckResourceAttrSet("data.keeperhub_chains.all", "chains.0.chain_id"),
			},
		},
	})
}

// accName is a name for an object an acceptance test creates, unique to this run so a
// leftover from a cancelled run never collides with it.
func accName() string {
	return "tfacc-" + acctest.RandString(10)
}
