package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

func slotResource(t *testing.T, h http.HandlerFunc) *slotReservationResource {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := client.New(srv.URL, "test-token", client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return &slotReservationResource{base{c: c}}
}

func slotModel(n int64) *slotReservationModel {
	return &slotReservationModel{NodeID: types.StringValue("nod_1"), SpaceID: types.StringValue("spc_1"), ReservedSlots: types.Int64Value(n)}
}

// Every change of a reservation changes the node's version, so a write that lost the race reads it again.
func TestSlotReservationRetriesAVersionConflict(t *testing.T) {
	version, puts := int64(4), []string{}
	r := slotResource(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPut {
			puts = append(puts, req.Header.Get("If-Match"))
			if len(puts) == 1 {
				version++
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"status":409,"code":"conflict","detail":"the node changed"}`))
				return
			}
		}
		spaces := []client.NodeSlotSpace{}
		if len(puts) > 1 {
			spaces = append(spaces, client.NodeSlotSpace{SpaceID: "spc_1", ReservedSlots: 2, Counts: true})
		}
		_ = json.NewEncoder(w).Encode(client.NodeSlots{NodeID: "nod_1", Version: version, Spaces: spaces})
	})
	var d diag.Diagnostics
	m := slotModel(2)
	r.set(context.Background(), m, &d, "x")
	if d.HasError() {
		t.Fatal(d)
	}
	if strings.Join(puts, " ") != `"4" "5"` {
		t.Errorf("If-Match of the writes: %v", puts)
	}
	if m.ID.ValueString() != "nod_1/spc_1" || !m.Counts.ValueBool() {
		t.Errorf("state %+v", m)
	}
}

// Another refusal (the capacity, a space elsewhere) is reported at once.
func TestSlotReservationDoesNotRetryAPrecondition(t *testing.T) {
	puts := 0
	r := slotResource(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPut {
			puts++
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":409,"code":"precondition_failed","detail":"only an active space on this node"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(client.NodeSlots{NodeID: "nod_1", Version: 1})
	})
	var d diag.Diagnostics
	r.set(context.Background(), slotModel(2), &d, "x")
	if puts != 1 || !d.HasError() || !strings.Contains(d[0].Detail(), "only an active space") {
		t.Errorf("%d writes, %v", puts, d)
	}
}

// A SpaceMan before 0.1.34 has the node but not its slots; a missing node is something else.
func TestSlotReservationOlderSpaceMan(t *testing.T) {
	for _, nodeExists := range []bool{true, false} {
		r := slotResource(t, func(w http.ResponseWriter, req *http.Request) {
			if nodeExists && req.URL.Path == "/api/v1/nodes/nod_1" {
				_, _ = w.Write([]byte(`{"id":"nod_1"}`))
				return
			}
			http.NotFound(w, req)
		})
		var d diag.Diagnostics
		_, gone := r.slots(context.Background(), &d, "x", "nod_1")
		if nodeExists && (gone || !d.HasError() || !strings.Contains(d[0].Detail(), "needs SpaceMan 0.1.34 or later")) {
			t.Errorf("older SpaceMan: gone %v, %v", gone, d)
		}
		if !nodeExists && (!gone || d.HasError()) {
			t.Errorf("missing node: gone %v, %v", gone, d)
		}
	}
}

func TestNodeUpdateVersion(t *testing.T) {
	for _, c := range []struct {
		name    string
		stored  int64
		enabled bool // the state's enabled
		cur     client.Node
		want    int64
	}{
		{"only the version moved", 3, true, client.Node{Name: "a", Description: "d", State: "active", Version: 5}, 5},
		{"changed elsewhere", 3, true, client.Node{Name: "a", Description: "other", State: "active", Version: 5}, 3},
		{"nothing stored", 0, true, client.Node{Name: "b", State: "active", Version: 5}, 5},
		{"disabled by somebody else", 3, true, client.Node{Name: "a", Description: "d", State: "disabled", Version: 5}, 3},
		{"enabled by somebody else", 3, false, client.Node{Name: "a", Description: "d", State: "active", Version: 5}, 3},
		{"disabled as the state says", 3, false, client.Node{Name: "a", Description: "d", State: "disabled", Version: 5}, 5},
	} {
		prior := &nodeResourceModel{Name: types.StringValue("a"), Description: types.StringValue("d"), Enabled: types.BoolValue(c.enabled)}
		if got := nodeUpdateVersion(c.stored, &c.cur, prior, nil); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
