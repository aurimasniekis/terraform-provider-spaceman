package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

func TestSigningTokenValidatorNeverShowsTheValue(t *testing.T) {
	good := "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	for _, c := range []struct {
		in string
		ok bool
	}{
		{good, true},
		{strings.TrimPrefix(good, "whsec_"), false},
		{"whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 16)), false},
		{"hunter2-hunter2", false},
		{good + "\n", false},
		{good[:20] + "\r\n" + good[20:], false},
		{" " + good, false},
	} {
		resp := &validator.StringResponse{}
		signingTokenFormat{}.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("signing_token_wo"), ConfigValue: types.StringValue(c.in)}, resp)
		if got := !resp.Diagnostics.HasError(); got != c.ok {
			t.Errorf("case of length %d: valid %v, want %v", len(c.in), got, c.ok)
		}
		for _, d := range resp.Diagnostics {
			if strings.Contains(d.Detail()+d.Summary(), c.in) {
				t.Errorf("the diagnostic shows the token (length %d)", len(c.in))
			}
		}
	}
}

func TestCanonicalAddress(t *testing.T) {
	for in, want := range map[string]bool{
		"192.0.2.7": true, "192.0.2.0/24": true, "2001:db8::/32": true,
		"192.0.2.7/24": false, "2001:DB8::1": false, "::ffff:192.0.2.1": false, "gitlab.example.com": false,
	} {
		resp := &validator.StringResponse{}
		canonicalAddress{}.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("a"), ConfigValue: types.StringValue(in)}, resp)
		if got := !resp.Diagnostics.HasError(); got != want {
			t.Errorf("%s: valid %v, want %v", in, got, want)
		}
	}
}

func TestDistinctIgnoringCase(t *testing.T) {
	for _, c := range []struct {
		in []string
		ok bool
	}{{[]string{"a/b", "a/c/"}, true}, {[]string{"a/b", "A/B"}, false}} {
		resp := &validator.SetResponse{}
		distinctIgnoringCase{}.ValidateSet(context.Background(), validator.SetRequest{Path: path.Root("allowed_projects"), ConfigValue: setValue(c.in)}, resp)
		if got := !resp.Diagnostics.HasError(); got != c.ok {
			t.Errorf("%v: valid %v, want %v", c.in, got, c.ok)
		}
	}
}

// A new secret is set only by a change of mode or of the version number; dropping the number rotates nothing.
func TestWebhookRotates(t *testing.T) {
	mode, v := types.StringValue, types.Int64Value
	prior := &webhookSourceModel{AuthMode: mode("signing"), SigningTokenWOVersion: v(1)}
	for _, c := range []struct {
		name    string
		mode    types.String
		version types.Int64
		want    bool
	}{
		{"unchanged", mode("signing"), v(1), false},
		{"mode unknown", types.StringUnknown(), v(1), false},
		{"version raised", mode("signing"), v(2), true},
		{"version unknown", mode("signing"), types.Int64Unknown(), true},
		{"version removed", mode("signing"), types.Int64Null(), false},
		{"mode changed", mode("secret_token"), v(1), true},
	} {
		if got := rotates(&webhookSourceModel{AuthMode: c.mode, SigningTokenWOVersion: c.version}, prior); got != c.want {
			t.Errorf("%s: rotates = %v, want %v", c.name, got, c.want)
		}
	}
}

// An auth_mode unknown at plan time may turn out to be another one, so the secret can't be promised.
func TestWebhookPlanSecret(t *testing.T) {
	ctx := context.Background()
	r := &webhookSourceResource{}
	var s resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &s)
	prior := webhookSourceModel{ID: types.StringValue("evc_1"), AuthMode: types.StringValue("signing"), Secret: types.StringValue("old"),
		SecretSetAt: types.StringValue("then"), AllowedProjects: types.SetNull(types.StringType), AllowedAddresses: types.SetNull(types.StringType)}
	for _, c := range []struct {
		name string
		mode types.String
		kept bool
	}{{"same mode", prior.AuthMode, true}, {"mode unknown", types.StringUnknown(), false}} {
		state := tfsdk.State{Schema: s.Schema}
		planned := prior
		planned.AuthMode = c.mode
		plan := tfsdk.Plan{Schema: s.Schema}
		d := state.Set(ctx, &prior)
		d.Append(plan.Set(ctx, &planned)...)
		resp := &resource.ModifyPlanResponse{Plan: plan}
		r.ModifyPlan(ctx, resource.ModifyPlanRequest{Plan: plan, State: state}, resp)
		var got webhookSourceModel
		d.Append(resp.Diagnostics...)
		d.Append(resp.Plan.Get(ctx, &got)...)
		if d.HasError() {
			t.Fatal(d)
		}
		if kept := got.Secret.Equal(prior.Secret) && got.SecretSetAt.Equal(prior.SecretSetAt); kept != c.kept ||
			(!c.kept && !(got.Secret.IsUnknown() && got.SecretSetAt.IsUnknown())) {
			t.Errorf("%s: secret %v, set at %v", c.name, got.Secret, got.SecretSetAt)
		}
	}
}

// A source SpaceMan disabled, as after a restore, is warned about.
func TestWebhookWarnDisabled(t *testing.T) {
	var d diag.Diagnostics
	warnDisabled(&client.WebhookSource{Name: "g"}, &d)
	if len(d) != 0 {
		t.Fatalf("diagnostics = %v", d)
	}
	var s client.WebhookSource
	if err := json.Unmarshal([]byte(`{"name":"g","disabled_reason":"restored from a backup"}`), &s); err != nil {
		t.Fatal(err)
	}
	warnDisabled(&s, &d)
	if d.WarningsCount() != 1 || !strings.Contains(d[0].Detail(), "restored from a backup") {
		t.Fatalf("diagnostics = %v", d)
	}
}

// The generated secret is taken once; a call that used the given token leaves none.
func TestWebhookTakeSecret(t *testing.T) {
	r, m := &webhookSourceResource{}, &webhookSourceModel{Secret: types.StringValue("old")}
	var d diag.Diagnostics
	r.takeSecret(&client.WebhookSecret{Source: client.WebhookSource{ID: "evc_1"}, Secret: "new"}, m, &d)
	if m.Secret.ValueString() != "new" || !m.SigningTokenWO.IsNull() || !m.URL.IsNull() || !m.SpaceID.IsNull() {
		t.Fatalf("model = %+v", m)
	}
	r.takeSecret(&client.WebhookSecret{Source: client.WebhookSource{ID: "evc_1"}, Warning: "no https"}, m, &d)
	if !m.Secret.IsNull() || d.WarningsCount() != 1 {
		t.Fatalf("secret %v, diagnostics %v", m.Secret, d)
	}
}

// A 404 from a SpaceMan without webhook sources says which version is needed and never drops the state; with the API
// present it is an ordinary "gone".
func TestWebhookMissingAPI(t *testing.T) {
	for _, c := range []struct {
		name     string
		hasAPI   bool
		wantGone bool
	}{{"older server", false, false}, {"object gone", true, true}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.hasAPI && r.URL.Path == "/api/v1/webhook-sources" {
				_, _ = w.Write([]byte(`{"items":[]}`))
				return
			}
			http.NotFound(w, r)
		}))
		api, err := client.New(srv.URL, "token", client.Options{})
		if err != nil {
			t.Fatal(err)
		}
		b := &base{c: api}
		_, notFound := api.GetWebhookSource(context.Background(), "evc_1")
		var d diag.Diagnostics
		if gone := b.webhookGone(context.Background(), &d, "read", notFound); gone != c.wantGone {
			t.Errorf("%s: gone = %v", c.name, gone)
		}
		if !c.wantGone && (len(d.Errors()) != 1 || !strings.Contains(d.Errors()[0].Detail(), needsNewerSpaceMan)) {
			t.Errorf("%s: %v", c.name, d)
		}
		srv.Close()
	}
}
