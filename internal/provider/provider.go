// Package provider implements the KeeperHub Terraform provider.
package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/keeperhub/keeperhub-go"
	"golang.org/x/net/http/httpguts"
)

const (
	// APIVersion is the KeeperHub API version the provider is written against.
	APIVersion = "1"

	envAPIKey = "KEEPERHUB_API_KEY"
	envHost   = "KEEPERHUB_HOST"

	// The kh CLI's names, read when the provider's own are not set.
	envCLIAPIKey = "KH_API_KEY"
	envCLIHost   = "KH_HOST"

	// envAccessPrefix namespaces the Cloudflare Access variables the SDK reads.
	envAccessPrefix = "KEEPERHUB_"

	userAgentPrefix = "terraform-provider-keeperhub/"

	defaultReadTimeout  = 60 * time.Second
	defaultWriteTimeout = 2 * time.Minute
)

// accessEnvNames are the Cloudflare Access variables the SDK asks for; the provider reads them with envAccessPrefix.
var accessEnvNames = map[string]bool{
	"CF_ACCESS_CLIENT_ID":     true,
	"CF_ACCESS_CLIENT_SECRET": true,
	"CF_AUTHORIZATION":        true,
}

var _ provider.Provider = (*keeperhubProvider)(nil)

type keeperhubProvider struct {
	version      string
	getenv       func(string) string
	readTimeout  time.Duration
	writeTimeout time.Duration
}

type providerModel struct {
	APIKey  types.String `tfsdk:"api_key"`
	Host    types.String `tfsdk:"host"`
	Headers types.Map    `tfsdk:"headers"`
}

// settings is the resolved provider configuration used to build the API client.
type settings struct {
	APIKey  string
	Host    string
	Headers map[string]string
}

// New returns a constructor for the provider at the given release version.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &keeperhubProvider{
			version:      version,
			getenv:       os.Getenv,
			readTimeout:  defaultReadTimeout,
			writeTimeout: defaultWriteTimeout,
		}
	}
}

func (p *keeperhubProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "keeperhub"
	resp.Version = p.version
}

func (p *keeperhubProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages KeeperHub workflows and reads KeeperHub platform data.",
		Attributes: map[string]schema.Attribute{
			"api_key": schema.StringAttribute{
				Description: "KeeperHub API key used as a Bearer token. API keys are scoped to one " +
					"organization, so every request acts on that organization. Can also be set " +
					"with the " + envAPIKey + " environment variable, or " + envCLIAPIKey + " as the kh " +
					"CLI uses. One of them is required. Surrounding whitespace, such as the newline a " +
					"key read with file() keeps, is removed.",
				Optional:  true,
				Sensitive: true,
			},
			"host": schema.StringAttribute{
				Description: "KeeperHub host or base URL, for example " + keeperhub.DefaultHost + " or " +
					"https://keeperhub.example.com. A host without a scheme uses https. http is only " +
					"accepted for a loopback address (localhost, 127.0.0.0/8 or ::1), and credentials " +
					"(user:password@) are rejected. Can also be set with the " + envHost + " environment " +
					"variable, or " + envCLIHost + " as the kh CLI uses. Defaults to " + keeperhub.DefaultHost + ".",
				Optional: true,
			},
			"headers": schema.MapAttribute{
				Description: "Extra HTTP headers sent on every request, for example the credentials " +
					"an access proxy in front of KeeperHub expects. Cloudflare Access credentials are " +
					"also read from the environment: KEEPERHUB_CF_ACCESS_CLIENT_ID and " +
					"KEEPERHUB_CF_ACCESS_CLIENT_SECRET (both required) are sent as CF-Access-Client-Id " +
					"and CF-Access-Client-Secret, and KEEPERHUB_CF_AUTHORIZATION is sent as the " +
					"CF_Authorization cookie. A header set here wins over one from the environment with " +
					"the same name. Surrounding whitespace, such as the newline a value read with file() " +
					"keeps, is removed from every value; a header set here that is left empty is an error, " +
					"and an empty environment variable counts as unset. Authorization, User-Agent and " +
					"KeeperHub-Version are set by the provider and cannot be overridden.",
				ElementType: types.StringType,
				Optional:    true,
				Sensitive:   true,
			},
		},
	}
}

func (p *keeperhubProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var data providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if hasUnknown(data) {
		tflog.Debug(ctx, "Provider configuration has unknown values, deferring configuration")
		if req.ClientCapabilities.DeferralAllowed {
			resp.Deferred = &provider.Deferred{Reason: provider.DeferredReasonProviderConfigUnknown}
		}
		return
	}

	cfg, diags := resolveSettings(data, p.getenv)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := keeperhub.NewClient(keeperhub.ClientOptions{
		Host:       cfg.Host,
		Token:      cfg.APIKey,
		UserAgent:  userAgentPrefix + p.version,
		APIVersion: APIVersion,
		Headers:    cfg.Headers,
	})
	if err != nil {
		addClientError(&resp.Diagnostics, err)
		return
	}

	tflog.Debug(ctx, "KeeperHub client configured", map[string]any{"keeperhub_host": cfg.Host})
	pd := &providerData{Client: client, ReadTimeout: p.readTimeout, WriteTimeout: p.writeTimeout}
	resp.DataSourceData = pd
	resp.ResourceData = pd
}

func (p *keeperhubProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewProjectResource,
		NewTagResource,
		NewWorkflowFailureAlertResource,
		NewIntegrationResource,
		NewOrgFailureAlertResource,
		NewAddressBookEntryResource,
		NewWorkflowResource,
	}
}

func (p *keeperhubProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewChainsDataSource,
		NewProjectDataSource,
		NewTagDataSource,
		NewActionSchemaDataSource,
		NewIntegrationDataSource,
		NewWorkflowDataSource,
	}
}

// hasUnknown reports whether any provider attribute, or any header value, is unknown.
func hasUnknown(data providerModel) bool {
	if data.APIKey.IsUnknown() || data.Host.IsUnknown() || data.Headers.IsUnknown() {
		return true
	}
	for _, v := range data.Headers.Elements() {
		if v.IsUnknown() {
			return true
		}
	}
	return false
}

// resolveSettings applies environment fallbacks and defaults to a fully known configuration.
func resolveSettings(data providerModel, getenv func(string) string) (settings, diag.Diagnostics) {
	var diags diag.Diagnostics
	cfg := settings{
		APIKey: strings.TrimSpace(data.APIKey.ValueString()),
		Host:   strings.TrimSpace(data.Host.ValueString()),
	}

	keySource := "api_key"
	if cfg.APIKey == "" {
		cfg.APIKey, keySource = firstEnv(getenv, envAPIKey, envCLIAPIKey)
	}
	switch {
	case cfg.APIKey == "":
		diags.AddAttributeError(
			path.Root("api_key"),
			"Missing KeeperHub API key",
			"Set api_key in the provider configuration, or the "+envAPIKey+" or "+envCLIAPIKey+
				" environment variable.",
		)
	case !httpguts.ValidHeaderFieldValue(cfg.APIKey):
		diags.AddAttributeError(path.Root("api_key"), "Invalid KeeperHub API key", unsendable(keySource))
	}

	if cfg.Host == "" {
		cfg.Host, _ = firstEnv(getenv, envHost, envCLIHost)
	}
	if cfg.Host == "" {
		cfg.Host = keeperhub.DefaultHost
	}
	if detail := hostProblem(cfg.Host); detail != "" {
		diags.AddAttributeError(path.Root("host"), "Invalid KeeperHub host", detail)
	}

	headers := make(map[string]string, len(data.Headers.Elements()))
	seen := make(map[string]string, len(data.Headers.Elements()))
	for name, value := range data.Headers.Elements() {
		if !httpguts.ValidHeaderFieldName(name) {
			diags.AddAttributeError(
				path.Root("headers").AtMapKey(name),
				"Invalid header name",
				fmt.Sprintf("Header name %q is not a valid HTTP header name: use letters, digits and "+
					"symbols such as - and _, with no spaces, colons or line breaks.", name),
			)
			continue
		}
		str, ok := value.(types.String)
		if !ok || str.IsNull() {
			diags.AddAttributeError(
				path.Root("headers").AtMapKey(name),
				"Invalid header value",
				"Header "+name+" must have a string value.",
			)
			continue
		}
		value := strings.TrimSpace(str.ValueString())
		if value == "" {
			diags.AddAttributeError(
				path.Root("headers").AtMapKey(name),
				"Empty header value",
				"Header "+name+" has no value once surrounding whitespace is removed. Set a value or remove the header.",
			)
			continue
		}
		if !httpguts.ValidHeaderFieldValue(value) {
			diags.AddAttributeError(path.Root("headers").AtMapKey(name), "Invalid header value", unsendable("Header "+name))
			continue
		}
		// MergeHeaders keeps only one of two names that differ in case, so they are refused here.
		if dup, ok := seen[strings.ToLower(name)]; ok {
			first, second := min(dup, name), max(dup, name)
			diags.AddAttributeError(
				path.Root("headers").AtMapKey(second),
				"Duplicate header",
				"Headers "+first+" and "+second+" differ only in letter case; set it once.",
			)
			continue
		}
		seen[strings.ToLower(name)] = name
		headers[name] = value
	}
	access := accessEnv(getenv)
	for _, name := range slices.Sorted(maps.Keys(accessEnvNames)) {
		if !httpguts.ValidHeaderFieldValue(access(name)) {
			diags.AddError("Invalid Cloudflare Access variable", unsendable(envAccessPrefix+name))
		}
	}
	cfg.Headers = keeperhub.MergeHeaders(keeperhub.MergeCloudflareAccessEnv(access, nil), headers)

	return cfg, diags
}

// hostProblem explains why host cannot be used, or returns "" when it can. It never repeats the host.
func hostProblem(host string) string {
	u, err := keeperhub.ParseBaseURL(host)
	switch {
	case errors.Is(err, keeperhub.ErrHostCredentials):
		return "host must not contain credentials (user:password@). Use api_key for the API key " +
			"and headers for access proxy credentials."
	case err != nil:
		return "host must be a host name or an http(s) URL (" + err.Error() + ")."
	case u.Scheme == "http" && !isLoopback(u.Hostname()):
		return "host uses http, which would send the API key unencrypted. Use https; http is only " +
			"accepted for a loopback address (localhost, 127.0.0.0/8 or ::1)."
	default:
		return ""
	}
}

// isLoopback reports whether hostname is localhost or a loopback IP address.
func isLoopback(hostname string) bool {
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

// firstEnv returns the first value among the named variables that is not blank, with surrounding
// whitespace removed, and the name of the variable it came from.
func firstEnv(getenv func(string) string, names ...string) (string, string) {
	for _, name := range names {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v, name
		}
	}
	return "", ""
}

// unsendable explains that the value of source cannot go in an HTTP header, without repeating it.
func unsendable(source string) string {
	return source + " contains a character that is not allowed in an HTTP header, such as a line " +
		"break or another control character inside it. The value is not shown, since it may be a secret."
}

// accessEnv lets the SDK's Cloudflare Access lookup read only the provider's namespaced variables, trimmed.
func accessEnv(getenv func(string) string) func(string) string {
	return func(name string) string {
		if !accessEnvNames[name] {
			return ""
		}
		return strings.TrimSpace(getenv(envAccessPrefix + name))
	}
}

// addClientError turns a NewClient failure into a diagnostic on the attribute at fault.
func addClientError(diags *diag.Diagnostics, err error) {
	var headerErr *keeperhub.HeaderError
	switch {
	case errors.As(err, &headerErr) && headerErr.Reason == "reserved":
		diags.AddAttributeError(path.Root("headers").AtMapKey(headerErr.Name), "Reserved header",
			"Header "+headerErr.Name+" is set by the provider and cannot be overridden.")
	case errors.As(err, &headerErr) && headerErr.Reason == "duplicate":
		diags.AddAttributeError(path.Root("headers"), "Duplicate header",
			"Headers "+headerErr.Name+" differ only in letter case; set it once.")
	case errors.As(err, &headerErr):
		diags.AddAttributeError(path.Root("headers"), "Invalid header", err.Error())
	case errors.Is(err, keeperhub.ErrInvalidHost):
		diags.AddAttributeError(path.Root("host"), "Invalid KeeperHub host", err.Error())
	default:
		diags.AddError("Unable to create the KeeperHub client", err.Error())
	}
}
