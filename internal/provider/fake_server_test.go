package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/keeperhub/keeperhub-go"
)

const testVersion = "1.2.3"

// emptyEnv is an environment with nothing set.
func emptyEnv(string) string { return "" }

// mapEnv is an environment holding only the given variables.
func mapEnv(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// testProvider is the provider with an injected environment and default timeouts.
func testProvider(getenv func(string) string) *keeperhubProvider {
	return &keeperhubProvider{
		version:      testVersion,
		getenv:       getenv,
		readTimeout:  defaultReadTimeout,
		writeTimeout: defaultWriteTimeout,
	}
}

// factories serves p in process for terraform-plugin-testing.
func factories(p provider.Provider) map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"keeperhub": providerserver.NewProtocol6WithError(p),
	}
}

// recordedRequest is what the fake server saw for one request.
type recordedRequest struct {
	Method string
	Path   string
	Header http.Header
}

// fakeServer is a minimal KeeperHub API serving /api/chains and the routes of fakeAPI.
type fakeServer struct {
	*httptest.Server

	mu       sync.Mutex
	requests []recordedRequest

	chains []keeperhub.Chain

	workflows fakeWorkflows

	// chainsHandler, when set, replaces the default /api/chains handler.
	chainsHandler http.HandlerFunc

	api fakeAPI
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{
		chains: []keeperhub.Chain{
			{ID: "chain_eth", ChainID: 1, Name: "Ethereum", Symbol: "ETH", ChainType: "evm", IsEnabled: true},
			{ID: "chain_sep", ChainID: 11155111, Name: "Sepolia", Symbol: "ETH", ChainType: "evm", IsTestnet: true, IsEnabled: true},
		},
		api: newFakeAPI(),
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeServer) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, recordedRequest{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone()})
	chains, chainsHandler := f.chains, f.chainsHandler
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/chains":
		if chainsHandler != nil {
			chainsHandler(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(chains)
	default:
		if f.serveAPI(w, r) || f.workflows.serve(w, r) {
			return
		}
		respond(http.StatusNotFound, `{"error":"not_found"}`)(w, r)
	}
}

// respond returns a handler that writes a fixed status and body.
func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// hang never answers; it returns once the client gives up.
func hang(_ http.ResponseWriter, r *http.Request) {
	<-r.Context().Done()
}

func (f *fakeServer) recorded() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.requests...)
}

func (f *fakeServer) countPath(path string) int {
	n := 0
	for _, r := range f.recorded() {
		if r.Path == path {
			n++
		}
	}
	return n
}

// withReadTimeout returns p with a shorter read timeout.
func withReadTimeout(p *keeperhubProvider, d time.Duration) *keeperhubProvider {
	p.readTimeout = d
	return p
}
