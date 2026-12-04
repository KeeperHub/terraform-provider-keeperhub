package provider

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// readChains runs the chains data source Read with pd and returns its diagnostics.
func readChains(ctx context.Context, pd *providerData) diag.Diagnostics {
	d := &chainsDataSource{data: pd}
	var schemaResp datasource.SchemaResponse
	d.Schema(ctx, datasource.SchemaRequest{}, &schemaResp)
	resp := datasource.ReadResponse{State: tfsdk.State{
		Schema: schemaResp.Schema,
		Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil),
	}}
	d.Read(ctx, datasource.ReadRequest{}, &resp)
	return resp.Diagnostics
}

func TestAPIKeyNeverInLogsOrDiagnostics(t *testing.T) {
	t.Parallel()
	const secret = "kh_test_d0n0tl3ak"

	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &logs)
	var diags diag.Diagnostics

	withKey := func(host string) configValues {
		values := keyAndHost(host)
		values.APIKey = str(secret)
		return values
	}
	configureAndRead := func(srv *fakeServer, readTimeout time.Duration) {
		resp := configureCtx(ctx, t, withKey(srv.URL), false, emptyEnv)
		diags.Append(resp.Diagnostics...)
		pd := providerDataFrom(resp.DataSourceData, &diags)
		if pd == nil {
			t.Fatalf("configure failed: %s", errorDetails(resp.Diagnostics))
		}
		pd.ReadTimeout = readTimeout
		diags.Append(readChains(ctx, pd)...)
	}

	configureAndRead(newFakeServer(t), time.Minute)
	for _, handler := range []http.HandlerFunc{
		respond(http.StatusUnauthorized, `{"error":"unauthorized","request_id":"req_1"}`),
		respond(http.StatusNotFound, `{"error":"not_found"}`),
		respond(http.StatusOK, `<html>sign in</html>`),
		hang,
	} {
		srv := newFakeServer(t)
		srv.chainsHandler = handler
		configureAndRead(srv, 200*time.Millisecond)
	}

	closed := newFakeServer(t)
	closed.Close()
	configureAndRead(closed, 200*time.Millisecond)

	envKey := mapEnv(map[string]string{envAPIKey: secret})
	for _, values := range []configValues{
		withKey("http://keeperhub.example.com"),
		withKey("https://user:" + secret + "@keeperhub.example.com"),
		func() configValues {
			v := withKey("https://keeperhub.example.com")
			v.Headers = headerValues(map[string]string{"Authorization": "Bearer " + secret})
			return v
		}(),
	} {
		diags.Append(configureCtx(ctx, t, values, false, emptyEnv).Diagnostics...)
	}
	diags.Append(configureCtx(ctx, t, keyAndHost("ftp://keeperhub.example.com"), false, envKey).Diagnostics...)

	if diags.ErrorsCount() < 9 {
		t.Fatalf("got %d errors, want one from every failing path:\n%s", diags.ErrorsCount(), errorDetails(diags))
	}
	for _, want := range []string{"KeeperHub client configured", "Listed KeeperHub chains"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("logs do not contain %q, so the logger was not captured:\n%s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), secret) {
		t.Errorf("the API key appears in the logs:\n%s", logs.String())
	}
	for _, d := range diags {
		if strings.Contains(d.Summary()+d.Detail(), secret) {
			t.Errorf("the API key appears in a diagnostic: %s: %s", d.Summary(), d.Detail())
		}
	}
}
