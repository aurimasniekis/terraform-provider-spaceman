package client

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// include_confidential: create sends it only when on; update sends false to turn it off and leaves it out when nil.
func TestSubscriptionIncludeConfidential(t *testing.T) {
	f := &fakeAPI{resp: []func(http.ResponseWriter){
		jsonResp(200, map[string]any{"id": "sub_1", "include_confidential": true, "version": 1}),
		jsonResp(200, map[string]any{"id": "sub_1", "version": 2}),
		jsonResp(200, map[string]any{"id": "sub_1", "include_confidential": false, "version": 3}),
		jsonResp(200, map[string]any{"id": "sub_1", "version": 4}),
	}}
	c := newTest(t, f)
	ctx := context.Background()
	s, err := c.CreateSubscription(ctx, "spc_1", CreateSubscriptionInput{Name: "n", ConnectionID: "evc_1", IncludeConfidential: true})
	if err != nil || !s.IncludeConfidential {
		t.Fatalf("create: %v %+v", err, s)
	}
	if _, err = c.CreateSubscription(ctx, "spc_1", CreateSubscriptionInput{Name: "n", ConnectionID: "evc_1"}); err != nil {
		t.Fatal(err)
	}
	off := false
	if s, err = c.UpdateSubscription(ctx, "spc_1", "sub_1", 1, UpdateSubscriptionInput{IncludeConfidential: &off}); err != nil || s.IncludeConfidential {
		t.Fatalf("update off: %v %+v", err, s)
	}
	if _, err = c.UpdateSubscription(ctx, "spc_1", "sub_1", 2, UpdateSubscriptionInput{}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{`"include_confidential":true`, "", `"include_confidential":false`, ""} {
		b := f.reqs[i].body
		if want == "" && strings.Contains(b, "include_confidential") || !strings.Contains(b, want) {
			t.Errorf("request %d: %s", i, b)
		}
	}
}
