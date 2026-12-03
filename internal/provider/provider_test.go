package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/keeperhub/keeperhub-go"
)

// configValues are raw provider attribute values.
type configValues struct {
	APIKey  tftypes.Value
	Host    tftypes.Value
	Headers tftypes.Value
}

func nullConfig() configValues {
	return configValues{
		APIKey:  tftypes.NewValue(tftypes.String, nil),
		Host:    tftypes.NewValue(tftypes.String, nil),
		Headers: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil),
	}
}

// keyAndHost is a configuration with an API key and the given host.
func keyAndHost(host string) configValues {
	values := nullConfig()
	values.APIKey = str("key")
	values.Host = str(host)
	return values
}

func str(v string) tftypes.Value {
	return tftypes.NewValue(tftypes.String, v)
}

func headerValues(h map[string]string) tftypes.Value {
	vals := make(map[string]tftypes.Value, len(h))
	for k, v := range h {
		vals[k] = str(v)
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, vals)
}

// configure runs the provider's Configure with the given attribute values and environment.
func configure(t *testing.T, values configValues, deferralAllowed bool, getenv func(string) string) provider.ConfigureResponse {
	t.Helper()
	return configureCtx(context.Background(), t, values, deferralAllowed, getenv)
}

// configureCtx is configure with a caller-supplied context, such as one carrying a test logger.
func configureCtx(ctx context.Context, t *testing.T, values configValues, deferralAllowed bool, getenv func(string) string) provider.ConfigureResponse {
	t.Helper()
	p := testProvider(getenv)

	var schemaResp provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schemaResp)
	objType, ok := schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatalf("schema type is not an object")
	}

	raw := tftypes.NewValue(objType, map[string]tftypes.Value{
		"api_key": values.APIKey,
		"host":    values.Host,
		"headers": values.Headers,
	})

	req := provider.ConfigureRequest{
		Config:             tfsdk.Config{Raw: raw, Schema: schemaResp.Schema},
		ClientCapabilities: provider.ConfigureProviderClientCapabilities{DeferralAllowed: deferralAllowed},
	}
	var resp provider.ConfigureResponse
	p.Configure(ctx, req, &resp)
	return resp
}

// configured runs Configure, fails on any error and returns the provider data.
func configured(t *testing.T, values configValues, getenv func(string) string) *providerData {
	t.Helper()
	resp := configure(t, values, false, getenv)
	if resp.Diagnostics.HasError() {
		t.Fatalf("configure failed: %s", errorDetails(resp.Diagnostics))
	}
	pd, ok := resp.DataSourceData.(*providerData)
	if !ok || pd.Client == nil {
		t.Fatalf("DataSourceData is %T, want *providerData with a client", resp.DataSourceData)
	}
	if resp.ResourceData != resp.DataSourceData {
		t.Fatal("resources and data sources got different provider data")
	}
	return pd
}

func errorDetails(diags diag.Diagnostics) string {
	var parts []string
	for _, d := range diags.Errors() {
		parts = append(parts, d.Summary()+": "+d.Detail())
	}
	return strings.Join(parts, "\n")
}

func attachedTo(d diag.Diagnostic, p path.Path) bool {
	withPath, ok := d.(diag.DiagnosticWithPath)
	return ok && withPath.Path().Equal(p)
}

func modelWith(apiKey, host string, headers map[string]string) providerModel {
	data := providerModel{
		APIKey:  types.StringNull(),
		Host:    types.StringNull(),
		Headers: types.MapNull(types.StringType),
	}
	if apiKey != "" {
		data.APIKey = types.StringValue(apiKey)
	}
	if host != "" {
		data.Host = types.StringValue(host)
	}
	if headers != nil {
		elems := make(map[string]attr.Value, len(headers))
		for k, v := range headers {
			elems[k] = types.StringValue(v)
		}
		data.Headers = types.MapValueMust(types.StringType, elems)
	}
	return data
}

// requestHeaders lists chains through pd and returns the headers of that one request.
func requestHeaders(t *testing.T, srv *fakeServer, pd *providerData) http.Header {
	t.Helper()
	if _, err := pd.Client.ListChains(context.Background()); err != nil {
		t.Fatalf("ListChains: %v", err)
	}
	reqs := srv.recorded()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want one", len(reqs))
	}
	return reqs[0].Header
}

func TestResolveSettingsDefaultHost(t *testing.T) {
	t.Parallel()
	cfg, diags := resolveSettings(modelWith("key", "", nil), emptyEnv)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.Host != "app.keeperhub.com" {
		t.Fatalf("host = %q, want app.keeperhub.com", cfg.Host)
	}
}

func TestResolveSettingsEnvFallback(t *testing.T) {
	t.Parallel()
	env := mapEnv(map[string]string{envAPIKey: "env-key", envHost: "env.example.com"})
	cfg, diags := resolveSettings(modelWith("", "", nil), env)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.APIKey != "env-key" || cfg.Host != "env.example.com" {
		t.Fatalf("got api key %q host %q, want env values", cfg.APIKey, cfg.Host)
	}
}

func TestResolveSettingsCLIEnvFallback(t *testing.T) {
	t.Parallel()
	env := mapEnv(map[string]string{envCLIAPIKey: "cli-key", envCLIHost: "cli.example.com"})
	cfg, diags := resolveSettings(modelWith("", "", nil), env)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.APIKey != "cli-key" || cfg.Host != "cli.example.com" {
		t.Fatalf("got api key %q host %q, want the KH_ values", cfg.APIKey, cfg.Host)
	}
}

func TestResolveSettingsProviderEnvWinsOverCLIEnv(t *testing.T) {
	t.Parallel()
	env := mapEnv(map[string]string{
		envAPIKey: "provider-key", envHost: "provider.example.com",
		envCLIAPIKey: "cli-key", envCLIHost: "cli.example.com",
	})
	cfg, diags := resolveSettings(modelWith("", "", nil), env)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.APIKey != "provider-key" || cfg.Host != "provider.example.com" {
		t.Fatalf("got api key %q host %q, want the KEEPERHUB_ values", cfg.APIKey, cfg.Host)
	}
}

func TestSchemaMarksSecretsSensitive(t *testing.T) {
	t.Parallel()
	var resp provider.SchemaResponse
	testProvider(emptyEnv).Schema(context.Background(), provider.SchemaRequest{}, &resp)
	for _, name := range []string{"api_key", "headers"} {
		if !resp.Schema.Attributes[name].IsSensitive() {
			t.Errorf("%s is not sensitive", name)
		}
	}
}

func TestResolveSettingsConfigOverridesEnv(t *testing.T) {
	t.Parallel()
	env := mapEnv(map[string]string{envAPIKey: "env-key", envHost: "env.example.com"})
	cfg, diags := resolveSettings(modelWith("config-key", "config.example.com", nil), env)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.APIKey != "config-key" || cfg.Host != "config.example.com" {
		t.Fatalf("got api key %q host %q, want config values", cfg.APIKey, cfg.Host)
	}
}

func TestResolveSettingsMissingAPIKey(t *testing.T) {
	t.Parallel()
	_, diags := resolveSettings(modelWith("", "", nil), emptyEnv)
	if !diags.HasError() || !attachedTo(diags.Errors()[0], path.Root("api_key")) {
		t.Fatalf("diagnostics = %v, want an error on api_key", diags)
	}
}

func TestResolveSettingsTrimsAPIKeyAndHost(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		apiKey, host string
		env          map[string]string
	}{
		"config":                         {apiKey: "key\n", host: " keeperhub.example.com\n"},
		"provider env":                   {env: map[string]string{envAPIKey: "key\r\n", envHost: "keeperhub.example.com\n"}},
		"cli env":                        {env: map[string]string{envCLIAPIKey: "\tkey\n", envCLIHost: "keeperhub.example.com "}},
		"blank config falls back to env": {apiKey: " \n", host: "\n", env: map[string]string{envAPIKey: "key", envHost: "keeperhub.example.com"}},
		"blank provider env falls back to cli env": {env: map[string]string{
			envAPIKey: "\n", envCLIAPIKey: "key", envHost: " ", envCLIHost: "keeperhub.example.com",
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, diags := resolveSettings(modelWith(tc.apiKey, tc.host, nil), mapEnv(tc.env))
			if diags.HasError() {
				t.Fatalf("unexpected diagnostics: %v", diags)
			}
			if cfg.APIKey != "key" || cfg.Host != "keeperhub.example.com" {
				t.Fatalf("got api key %q host %q, want them trimmed", cfg.APIKey, cfg.Host)
			}
		})
	}
}

func TestResolveSettingsBlankAPIKeyIsMissing(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		apiKey string
		env    map[string]string
	}{
		"config": {apiKey: " \n\t"},
		"env":    {env: map[string]string{envAPIKey: "\n", envCLIAPIKey: "  "}},
		"both":   {apiKey: "\r\n", env: map[string]string{envAPIKey: " "}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, diags := resolveSettings(modelWith(tc.apiKey, "", nil), mapEnv(tc.env))
			if !diags.HasError() || diags.Errors()[0].Summary() != "Missing KeeperHub API key" ||
				!attachedTo(diags.Errors()[0], path.Root("api_key")) {
				t.Fatalf("diagnostics = %v, want a missing API key error on api_key", diags)
			}
		})
	}
}

func TestResolveSettingsRejectsHeadersDifferingOnlyInCase(t *testing.T) {
	t.Parallel()
	for range 20 {
		_, diags := resolveSettings(modelWith("key", "", map[string]string{"X-Token": "a", "x-token": "b"}), emptyEnv)
		if len(diags.Errors()) != 1 {
			t.Fatalf("diagnostics = %v, want one duplicate header error", diags)
		}
		got := diags.Errors()[0]
		want := "Headers X-Token and x-token differ only in letter case; set it once."
		if got.Summary() != "Duplicate header" || got.Detail() != want {
			t.Fatalf("got %q: %q, want Duplicate header: %q", got.Summary(), got.Detail(), want)
		}
		if !attachedTo(got, path.Root("headers").AtMapKey("x-token")) {
			t.Fatalf("error is not attached to headers[\"x-token\"]: %v", got)
		}
	}
}

func TestResolveSettingsRejectsEmptyHeaderValues(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", " ", "\n", "\t\r\n"} {
		_, diags := resolveSettings(modelWith("key", "", map[string]string{"X-Proxy-Token": value, "X-Other": "ok"}), emptyEnv)
		if len(diags.Errors()) != 1 {
			t.Fatalf("value %q: diagnostics = %v, want one error", value, diags)
		}
		got := diags.Errors()[0]
		if got.Summary() != "Empty header value" || !strings.Contains(got.Detail(), "Header X-Proxy-Token has no value") ||
			!attachedTo(got, path.Root("headers").AtMapKey("X-Proxy-Token")) {
			t.Fatalf("value %q: got %q: %q, want an empty value error on headers[\"X-Proxy-Token\"]", value, got.Summary(), got.Detail())
		}
	}
}

func TestResolveSettingsEmptyHeaderNextToItsCaseTwin(t *testing.T) {
	t.Parallel()
	for range 20 {
		cfg, diags := resolveSettings(modelWith("key", "", map[string]string{"X-A": " ", "x-a": "v"}), emptyEnv)
		if len(diags.Errors()) != 1 {
			t.Fatalf("diagnostics = %v, want exactly one error", diags)
		}
		if got := diags.Errors()[0]; got.Summary() != "Empty header value" || !attachedTo(got, path.Root("headers").AtMapKey("X-A")) {
			t.Fatalf("got %q: %q, want the empty value error on headers[\"X-A\"]", got.Summary(), got.Detail())
		}
		if cfg.Headers["x-a"] != "v" {
			t.Fatalf("headers = %v, want x-a kept", cfg.Headers)
		}
	}
}

func TestResolveSettingsRejectsInvalidHeaderNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Bad Name", "", "X-A:b", "X\nY"} {
		_, diags := resolveSettings(modelWith("key", "", map[string]string{name: "s3cret-value"}), emptyEnv)
		if len(diags.Errors()) != 1 {
			t.Fatalf("name %q: diagnostics = %v, want one error", name, diags)
		}
		got := diags.Errors()[0]
		if got.Summary() != "Invalid header name" || !strings.Contains(got.Detail(), fmt.Sprintf("%q", name)) ||
			!attachedTo(got, path.Root("headers").AtMapKey(name)) {
			t.Fatalf("name %q: got %q: %q, want an invalid name error naming it", name, got.Summary(), got.Detail())
		}
		if strings.Contains(got.Detail(), "s3cret") {
			t.Fatalf("name %q: diagnostic leaks the value: %q", name, got.Detail())
		}
	}
}

// Values with a line break inside cannot be sent; the errors name the setting and hide the value.
func TestResolveSettingsRejectsUnsendableValues(t *testing.T) {
	t.Parallel()
	const secret = "s3cret\nrest"
	cases := map[string]struct {
		apiKey  string
		headers map[string]string
		env     map[string]string
		summary string
		at      path.Path
		names   string
	}{
		"header value": {
			apiKey: "key", headers: map[string]string{"X-Token": "a\nb" + secret},
			summary: "Invalid header value", at: path.Root("headers").AtMapKey("X-Token"), names: "Header X-Token",
		},
		"api_key in config": {apiKey: secret, summary: "Invalid KeeperHub API key", at: path.Root("api_key"), names: "api_key"},
		"api key in env": {
			env:     map[string]string{envAPIKey: secret},
			summary: "Invalid KeeperHub API key", at: path.Root("api_key"), names: envAPIKey,
		},
		"api key in cli env": {
			env:     map[string]string{envCLIAPIKey: secret},
			summary: "Invalid KeeperHub API key", at: path.Root("api_key"), names: envCLIAPIKey,
		},
		"access client secret": {
			apiKey: "key", env: map[string]string{"KEEPERHUB_CF_ACCESS_CLIENT_ID": "id", "KEEPERHUB_CF_ACCESS_CLIENT_SECRET": secret},
			summary: "Invalid Cloudflare Access variable", names: "KEEPERHUB_CF_ACCESS_CLIENT_SECRET",
		},
		"access client id": {
			apiKey: "key", env: map[string]string{"KEEPERHUB_CF_ACCESS_CLIENT_ID": secret, "KEEPERHUB_CF_ACCESS_CLIENT_SECRET": "s"},
			summary: "Invalid Cloudflare Access variable", names: "KEEPERHUB_CF_ACCESS_CLIENT_ID",
		},
		"access cookie": {
			apiKey: "key", env: map[string]string{"KEEPERHUB_CF_AUTHORIZATION": secret},
			summary: "Invalid Cloudflare Access variable", names: "KEEPERHUB_CF_AUTHORIZATION",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, diags := resolveSettings(modelWith(tc.apiKey, "", tc.headers), mapEnv(tc.env))
			if len(diags.Errors()) != 1 {
				t.Fatalf("diagnostics = %v, want one error", diags)
			}
			got := diags.Errors()[0]
			if got.Summary() != tc.summary || !strings.HasPrefix(got.Detail(), tc.names+" contains a character") {
				t.Fatalf("got %q: %q, want %q naming %s", got.Summary(), got.Detail(), tc.summary, tc.names)
			}
			if len(tc.at.Steps()) > 0 && !attachedTo(got, tc.at) {
				t.Fatalf("error is not attached to %s: %v", tc.at, got)
			}
			if strings.Contains(got.Detail(), "s3cret") {
				t.Fatalf("diagnostic leaks the value: %q", got.Detail())
			}
		})
	}
}

func TestResolveSettingsRejectsInvalidHosts(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		host string
		env  func(string) string
		want string
	}{
		"bare host with credentials": {host: "user:s3cret@keeperhub.example.com", env: emptyEnv},
		"url with credentials":       {host: "https://user:s3cret@keeperhub.example.com", env: emptyEnv, want: "credentials"},
		"user only":                  {host: "https://user@keeperhub.example.com", env: emptyEnv, want: "credentials"},
		"credentials from env": {
			env:  mapEnv(map[string]string{envHost: "https://user:s3cret@keeperhub.example.com"}),
			want: "credentials",
		},
		"unparseable with credentials":    {host: "https://user:s3cret@keeperhub.example.com:port", env: emptyEnv},
		"no host name":                    {host: "https://", env: emptyEnv},
		"other scheme":                    {host: "ftp://keeperhub.example.com", env: emptyEnv},
		"query":                           {host: "https://keeperhub.example.com/?a=b", env: emptyEnv},
		"http to the unspecified address": {host: "http://0.0.0.0:3000", env: emptyEnv, want: "unencrypted"},
		"http to localhost with a dot":    {host: "http://localhost.", env: emptyEnv, want: "unencrypted"},
		"http to a public host":           {host: "http://keeperhub.example.com", env: emptyEnv, want: "unencrypted"},
		"http to a private address":       {host: "http://10.0.0.1:3000", env: emptyEnv, want: "unencrypted"},
		"http to a localhost lookalike":   {host: "http://localhost.example.com", env: emptyEnv, want: "unencrypted"},
		"http from env":                   {env: mapEnv(map[string]string{envHost: "http://keeperhub.example.com"}), want: "unencrypted"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, diags := resolveSettings(modelWith("key", tc.host, nil), tc.env)
			if !diags.HasError() || diags.Errors()[0].Summary() != "Invalid KeeperHub host" {
				t.Fatalf("diagnostics = %v, want an invalid host error", diags)
			}
			d := diags.Errors()[0]
			if !attachedTo(d, path.Root("host")) {
				t.Fatalf("error is not attached to host: %v", d)
			}
			if tc.want != "" && !strings.Contains(d.Detail(), tc.want) {
				t.Fatalf("detail = %q, want the provider's %q explanation", d.Detail(), tc.want)
			}
			if strings.Contains(d.Detail(), "s3cret") {
				t.Fatalf("diagnostic leaks the password: %q", d.Detail())
			}
		})
	}
}

func TestResolveSettingsAcceptsHostForms(t *testing.T) {
	t.Parallel()
	hosts := []string{
		"app.keeperhub.com", "https://keeperhub.example.com", "https://10.0.0.1",
		"http://127.0.0.1:3000", "http://127.0.0.5", "http://localhost:3000", "http://LOCALHOST", "http://[::1]:3000",
		"http://[::ffff:127.0.0.1]:3000",
	}
	for _, host := range hosts {
		if _, diags := resolveSettings(modelWith("key", host, nil), emptyEnv); diags.HasError() {
			t.Errorf("host %q rejected: %v", host, diags)
		}
	}
}

func TestResolveSettingsMergesAccessHeaders(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		env    map[string]string
		config map[string]string
		want   map[string]string
	}{
		"config wins over env, case-insensitively": {
			env:    map[string]string{"KEEPERHUB_CF_ACCESS_CLIENT_ID": "a", "KEEPERHUB_CF_ACCESS_CLIENT_SECRET": "s"},
			config: map[string]string{"cf-access-client-id": "b"},
			want:   map[string]string{"cf-access-client-id": "b", "CF-Access-Client-Secret": "s"},
		},
		"env only": {
			env: map[string]string{
				"KEEPERHUB_CF_ACCESS_CLIENT_ID":     "a",
				"KEEPERHUB_CF_ACCESS_CLIENT_SECRET": "s",
				"KEEPERHUB_CF_AUTHORIZATION":        "jwt",
			},
			want: map[string]string{"CF-Access-Client-Id": "a", "CF-Access-Client-Secret": "s", "Cookie": "CF_Authorization=jwt"},
		},
		"generic Cloudflare names are ignored": {
			env:  map[string]string{"CF_ACCESS_CLIENT_ID": "a", "CF_ACCESS_CLIENT_SECRET": "s", "CF_AUTHORIZATION": "jwt"},
			want: map[string]string{},
		},
		"config only": {
			config: map[string]string{"X-Proxy-Token": "p"},
			want:   map[string]string{"X-Proxy-Token": "p"},
		},
		"values are trimmed": {
			env: map[string]string{
				"KEEPERHUB_CF_ACCESS_CLIENT_ID":     "a\n",
				"KEEPERHUB_CF_ACCESS_CLIENT_SECRET": " s\r\n",
				"KEEPERHUB_CF_AUTHORIZATION":        "jwt\n",
			},
			config: map[string]string{"X-Proxy-Token": "\tp\n"},
			want: map[string]string{
				"CF-Access-Client-Id": "a", "CF-Access-Client-Secret": "s",
				"Cookie": "CF_Authorization=jwt", "X-Proxy-Token": "p",
			},
		},
		"blank env values are unset": {
			env: map[string]string{
				"KEEPERHUB_CF_ACCESS_CLIENT_ID":     "a",
				"KEEPERHUB_CF_ACCESS_CLIENT_SECRET": "\n",
				"KEEPERHUB_CF_AUTHORIZATION":        " ",
			},
			want: map[string]string{},
		},
		"neither": {
			want: map[string]string{},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 20 {
				cfg, diags := resolveSettings(modelWith("key", "", tc.config), mapEnv(tc.env))
				if diags.HasError() {
					t.Fatalf("unexpected diagnostics: %v", diags)
				}
				got := cfg.Headers
				if got == nil {
					got = map[string]string{}
				}
				if !maps.Equal(got, tc.want) {
					t.Fatalf("headers = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestConfigureMakesNoRequests(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	configured(t, keyAndHost(srv.URL), emptyEnv)
	if n := len(srv.recorded()); n != 0 {
		t.Fatalf("configure made %d requests, want none", n)
	}
}

func TestConfigureEnvFallback(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	env := mapEnv(map[string]string{envAPIKey: "env-key", envHost: srv.URL})

	pd := configured(t, nullConfig(), env)
	if got := requestHeaders(t, srv, pd).Get("Authorization"); got != "Bearer env-key" {
		t.Fatalf("Authorization = %q, want the env key", got)
	}
}

func TestConfigureSendsTrimmedAPIKey(t *testing.T) {
	t.Parallel()
	for _, fromEnv := range []bool{false, true} {
		t.Run(fmt.Sprintf("from env %t", fromEnv), func(t *testing.T) {
			t.Parallel()
			srv := newFakeServer(t)
			values := nullConfig()
			env := map[string]string{envHost: srv.URL + "\n"}
			if fromEnv {
				env[envAPIKey] = "file-key\n"
			} else {
				values.APIKey = str("file-key\n")
			}
			pd := configured(t, values, mapEnv(env))
			if got := requestHeaders(t, srv, pd).Get("Authorization"); got != "Bearer file-key" {
				t.Fatalf("Authorization = %q, want the key without its newline", got)
			}
		})
	}
}

func TestConfigureProviderDataTimeouts(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	pd := configured(t, keyAndHost(srv.URL), emptyEnv)
	if pd.ReadTimeout != defaultReadTimeout || pd.WriteTimeout != defaultWriteTimeout {
		t.Fatalf("timeouts = %s/%s, want %s/%s", pd.ReadTimeout, pd.WriteTimeout, defaultReadTimeout, defaultWriteTimeout)
	}
}

func TestConfigureMissingAPIKey(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	values := nullConfig()
	values.Host = str(srv.URL)

	resp := configure(t, values, false, emptyEnv)
	if !strings.Contains(errorDetails(resp.Diagnostics), "Missing KeeperHub API key") {
		t.Fatalf("errors = %q, want a missing API key error", errorDetails(resp.Diagnostics))
	}
	if resp.DataSourceData != nil {
		t.Fatal("provider data was handed out without an API key")
	}
}

func TestConfigureRejectsReservedHeaders(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"authorization", "User-Agent", "KEEPERHUB-VERSION"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			values := keyAndHost("https://keeperhub.example.com")
			values.Headers = headerValues(map[string]string{name: "x"})

			resp := configure(t, values, false, emptyEnv)
			errs := resp.Diagnostics.Errors()
			if len(errs) != 1 || errs[0].Summary() != "Reserved header" || !attachedTo(errs[0], path.Root("headers").AtMapKey(name)) {
				t.Fatalf("diagnostics = %v, want one reserved header error on headers[%q]", resp.Diagnostics, name)
			}
		})
	}
}

func TestConfigureSendsIdentityAndCustomHeaders(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	values := keyAndHost(srv.URL)
	values.APIKey = str("config-key")
	values.Headers = headerValues(map[string]string{"X-Proxy-Token": "proxy-secret"})

	h := requestHeaders(t, srv, configured(t, values, emptyEnv))
	want := map[string]string{
		"Authorization":     "Bearer config-key",
		"User-Agent":        "terraform-provider-keeperhub/" + testVersion,
		"KeeperHub-Version": "1",
		"X-Proxy-Token":     "proxy-secret",
	}
	for name, value := range want {
		if got := h.Get(name); got != value {
			t.Errorf("header %s = %q, want %q", name, got, value)
		}
	}
}

func TestConfigureUnknownValuesDefer(t *testing.T) {
	t.Parallel()
	unknownHost := keyAndHost("")
	unknownHost.Host = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)

	unknownHeader := keyAndHost("https://keeperhub.example.com")
	unknownHeader.Headers = tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{
		"X-Proxy-Token": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
	})

	for name, values := range map[string]configValues{"host": unknownHost, "header": unknownHeader} {
		t.Run(name+" deferral allowed", func(t *testing.T) {
			t.Parallel()
			resp := configure(t, values, true, emptyEnv)
			if resp.Diagnostics.HasError() {
				t.Fatalf("configure failed: %s", errorDetails(resp.Diagnostics))
			}
			if resp.Deferred == nil || resp.Deferred.Reason != provider.DeferredReasonProviderConfigUnknown {
				t.Fatalf("Deferred = %+v, want provider config unknown", resp.Deferred)
			}
		})
		t.Run(name+" deferral not allowed", func(t *testing.T) {
			t.Parallel()
			resp := configure(t, values, false, emptyEnv)
			if resp.Diagnostics.HasError() {
				t.Fatalf("configure failed: %s", errorDetails(resp.Diagnostics))
			}
			if resp.Deferred != nil || resp.DataSourceData != nil {
				t.Fatalf("got Deferred %+v and data %v, want neither", resp.Deferred, resp.DataSourceData)
			}
		})
	}
}

func TestConfigureSendsAccessHeadersFromEnv(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	env := mapEnv(map[string]string{
		"KEEPERHUB_CF_ACCESS_CLIENT_ID":     "env-id",
		"KEEPERHUB_CF_ACCESS_CLIENT_SECRET": "env-secret",
		"KEEPERHUB_CF_AUTHORIZATION":        "env-jwt",
		"CF_ACCESS_CLIENT_ID":               "generic-id",
	})

	h := requestHeaders(t, srv, configured(t, keyAndHost(srv.URL), env))
	want := map[string]string{
		"CF-Access-Client-Id":     "env-id",
		"CF-Access-Client-Secret": "env-secret",
		"Cookie":                  "CF_Authorization=env-jwt",
	}
	for name, value := range want {
		if got := h.Get(name); got != value {
			t.Errorf("header %s = %q, want %q", name, got, value)
		}
	}
}

func TestConfigureSendsTrimmedHeaders(t *testing.T) {
	t.Parallel()
	srv := newFakeServer(t)
	env := mapEnv(map[string]string{
		"KEEPERHUB_CF_ACCESS_CLIENT_ID":     "env-id\n",
		"KEEPERHUB_CF_ACCESS_CLIENT_SECRET": "env-secret\n",
		"KEEPERHUB_CF_AUTHORIZATION":        "env-jwt\n",
	})
	values := keyAndHost(srv.URL)
	values.Headers = headerValues(map[string]string{"X-Proxy-Token": "file-token\n"})

	h := requestHeaders(t, srv, configured(t, values, env))
	want := map[string]string{
		"CF-Access-Client-Id":     "env-id",
		"CF-Access-Client-Secret": "env-secret",
		"Cookie":                  "CF_Authorization=env-jwt",
		"X-Proxy-Token":           "file-token",
	}
	for name, value := range want {
		if got := h.Get(name); got != value {
			t.Errorf("header %s = %q, want %q", name, got, value)
		}
	}
}

func TestAddClientError(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err     error
		summary string
		path    path.Path
	}{
		"reserved header": {
			err:     &keeperhub.HeaderError{Name: "User-Agent", Reason: "reserved"},
			summary: "Reserved header",
			path:    path.Root("headers").AtMapKey("User-Agent"),
		},
		"duplicate header": {
			err:     &keeperhub.HeaderError{Name: "X-Token and x-token", Reason: "duplicate"},
			summary: "Duplicate header",
			path:    path.Root("headers"),
		},
		"other header problem": {
			err:     &keeperhub.HeaderError{Name: "X-Token", Reason: "something new"},
			summary: "Invalid header",
			path:    path.Root("headers"),
		},
		"invalid host": {
			err:     fmt.Errorf("wrapped: %w", keeperhub.ErrInvalidHost),
			summary: "Invalid KeeperHub host",
			path:    path.Root("host"),
		},
		"credentials in host": {
			err:     fmt.Errorf("wrapped: %w", keeperhub.ErrHostCredentials),
			summary: "Unable to create the KeeperHub client",
		},
		"anything else": {
			err:     errors.New("boom"),
			summary: "Unable to create the KeeperHub client",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var diags diag.Diagnostics
			addClientError(&diags, tc.err)
			if len(diags.Errors()) != 1 || diags.Errors()[0].Summary() != tc.summary {
				t.Fatalf("diagnostics = %v, want one %q error", diags, tc.summary)
			}
			d := diags.Errors()[0]
			if len(tc.path.Steps()) == 0 {
				if _, ok := d.(diag.DiagnosticWithPath); ok {
					t.Fatalf("error is attached to an attribute: %v", d)
				}
				return
			}
			if !attachedTo(d, tc.path) {
				t.Fatalf("error is not attached to %s: %v", tc.path, d)
			}
		})
	}
}
