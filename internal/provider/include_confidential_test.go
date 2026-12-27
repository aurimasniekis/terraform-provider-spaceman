package provider

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// A refused include_confidential says who may set it or which SpaceMan has it, and only when the request sent it.
func TestSubscriptionIncludeConfidentialRefused(t *testing.T) {
	forbidden := &client.APIError{Status: http.StatusForbidden, Code: "forbidden",
		Detail: "only an installation administrator may let a subscription receive confidential events"}
	older := &client.APIError{Status: http.StatusUnprocessableEntity, Code: "validation_failed",
		Errors: []client.FieldError{{Field: "body.include_confidential", Message: "unexpected property"}}}
	for _, c := range []struct {
		name string
		err  error
		sent bool
		hint string
	}{
		{"not an administrator", forbidden, true, "installation administrators only"},
		{"older server", older, true, needsNewerSpaceMan},
		{"not sent", forbidden, false, ""},
		{"another permission", &client.APIError{Status: http.StatusForbidden, Detail: "no permission"}, true, ""},
	} {
		var d diag.Diagnostics
		addSubscriptionAPIError(&d, "s", c.err, false, false, c.sent)
		detail := d.Errors()[0].Detail()
		if c.hint != "" && !strings.Contains(detail, c.hint) {
			t.Errorf("%s: %q lacks %q", c.name, detail, c.hint)
		}
		if c.hint == "" && (strings.Contains(detail, "installation administrators only") || strings.Contains(detail, needsNewerSpaceMan)) {
			t.Errorf("%s: unexpected hint in %q", c.name, detail)
		}
	}
}

// A change of include_confidential elsewhere is a real conflict, not a followed template version.
func TestSubscriptionIncludeConfidentialIsNotFollowed(t *testing.T) {
	prior := &subscriptionModel{Follow: types.StringValue("latest"), TemplateID: types.StringValue("tpl_1"), Name: types.StringValue("n"),
		Enabled: types.BoolValue(true), ConnectionID: types.StringValue("evc_1"), Subject: types.StringValue("a.b"),
		IncludeConfidential: types.BoolValue(false), Vars: types.MapNull(types.StringType)}
	cur := &client.Subscription{Follow: "latest", Template: &client.TemplateRef{TemplateID: "tpl_1"}, Name: "n", Enabled: true,
		ConnectionID: "evc_1", Subject: "a.b"}
	if !onlyFollowed(prior, cur) {
		t.Fatal("an unchanged subscription must count as followed")
	}
	cur.IncludeConfidential = true
	if onlyFollowed(prior, cur) {
		t.Fatal("include_confidential changed")
	}
}
