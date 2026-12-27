package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// A subscription held back by include_confidential can be moved by the very apply that publishes, when its
// template_version_id is bound to the latest version: the warning must not claim that somebody else has to.
func TestPublishWarningAllowsForThisApply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"held_subscriptions":["confidential"]}`))
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(srv.URL, "test-token", client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var d diagnostics
	r := &eventTemplateResource{base{c: c}}
	if !r.publishVersion(context.Background(), "v1", &d) || d.WarningsCount() != 1 {
		t.Fatal(d)
	}
	if detail := d.Warnings()[0].Detail(); !strings.Contains(detail, "unless this apply also updates their template_version_id") {
		t.Errorf("warning: %s", detail)
	}
}
