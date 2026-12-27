package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// What the server holds comes back unchanged from the model, so a refresh shows no drift.
func TestInquirySettingsRoundTrip(t *testing.T) {
	want := defaultInquirySettings()
	want.Enabled, want.MaxLevel, want.Model, want.Limits.DailyTokens = true, "documentation", "claude-sonnet-5-6", 1000
	want.Repositories = []client.InquiryRepository{{RepositoryID: "rep_1", Branch: "main", PublicLabel: "api", SummaryPaths: []string{}}}
	want.DeniedPaths = []string{"secret"}
	r, m := &inquirySettingsResource{}, &inquirySettingsModel{SpaceID: types.StringValue("spc_1")}
	r.toModel(&want, m)
	var d diag.Diagnostics
	got := r.input(context.Background(), m, &d)
	if d.HasError() || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v (%v)", got, want, d)
	}
}

// SpaceMan counts extra_text in characters, not bytes.
func TestInquiryExtraTextCountsCharacters(t *testing.T) {
	var resp resource.SchemaResponse
	(&inquirySettingsResource{}).Schema(context.Background(), resource.SchemaRequest{}, &resp)
	a, _ := resp.Schema.Attributes["extra_text"].(schema.StringAttribute)
	for n, ok := range map[int]bool{8000: true, 8001: false} {
		out := &validator.StringResponse{}
		for _, v := range a.Validators {
			v.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("extra_text"),
				ConfigValue: types.StringValue(strings.Repeat("ž", n))}, out)
		}
		if got := !out.Diagnostics.HasError(); got != ok {
			t.Errorf("%d two-byte characters: valid %v, want %v", n, got, ok)
		}
	}
}

// The client says If-Match "0" for settings never set; a refusal to turn on without a confirmed account says who
// confirms it; a 404 for a space that exists is an older SpaceMan.
func TestInquirySettingsErrors(t *testing.T) {
	var ifMatch string
	older := false
	code, detail := "precondition_failed", "no account is confirmed"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/spaces/spc_1":
			_, _ = w.Write([]byte(`{"id":"spc_1"}`))
		case older:
			http.NotFound(w, r)
		case r.Method == http.MethodPut:
			ifMatch = r.Header.Get("If-Match")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":409,"code":"` + code + `","detail":"` + detail + `"}`))
		default:
			_, _ = w.Write([]byte(`{"problem":"no account is confirmed"}`))
		}
	}))
	defer srv.Close()
	api, err := client.New(srv.URL, "token", client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := &inquirySettingsResource{base: base{c: api}}
	in := defaultInquirySettings()
	in.Enabled = true
	var d diag.Diagnostics
	if _, ok := r.save(context.Background(), "spc_1", 0, in, &d); ok || ifMatch != `"0"` {
		t.Fatalf("saved %v, If-Match %q", ok, ifMatch)
	}
	if e := d.Errors(); len(e) != 1 || !strings.Contains(e[0].Summary(), "installation administrator") || !strings.Contains(e[0].Detail(), "no account is confirmed") {
		t.Fatalf("diagnostics = %v", d)
	}
	// Any other refusal keeps its own heading, though the account has a problem too.
	for _, c := range [][2]string{{"conflict", "the inquiry settings changed"}, {"precondition_failed", "the space is archived"}} {
		code, detail, d = c[0], c[1], nil
		r.save(context.Background(), "spc_1", 0, in, &d)
		if e := d.Errors(); len(e) != 1 || strings.Contains(e[0].Summary(), "installation administrator") || !strings.Contains(e[0].Detail(), c[1]) {
			t.Fatalf("%s: diagnostics = %v", c[0], d)
		}
	}
	older, d = true, nil
	r.save(context.Background(), "spc_1", 0, in, &d)
	if e := d.Errors(); len(e) != 1 || !strings.Contains(e[0].Detail(), needsNewerSpaceMan) {
		t.Fatalf("older server = %v", d)
	}
}
