package provider

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// setCapacityOverride gives a node of the harness, which no agent is connected to, a capacity (nil: none).
func setCapacityOverride(t *testing.T, nodeID string, capacity any) {
	t.Helper()
	n, err := acc.client.GetNode(context.Background(), nodeID)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, acc.client.BaseURL()+"/nodes/"+nodeID+"/capacity",
		strings.NewReader(fmt.Sprintf(`{"capacity_override": %v}`, capacity)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+acc.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, n.Version))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("set the node's capacity: %s", res.Status)
	}
}

// TestAccNodeSlotReservation covers reserved worker slots: create beside a second reservation on the same node (their
// writes conflict on the node's version), a stable plan, import, an update, drift of the number and of a removal, the
// capacity refusal, the plan-time bounds and destroy. On a SpaceMan before 0.1.34 it checks the error instead.
func TestAccNodeSlotReservation(t *testing.T) {
	testAccPreCheck(t)
	sfx := suffix()
	spaces := spaceHCL("tf-slot-"+sfx, "Slots", "work", acc.nodeA.ID) + fmt.Sprintf(`
resource "spaceman_space" "t" {
  slug             = %q
  name             = "Slots too"
  goals            = "work"
  node_id          = %q
  purge_on_destroy = true
}
`, "tf-slot2-"+sfx, acc.nodeA.ID)
	hcl := func(a, b int) string {
		return spaces + fmt.Sprintf(`
resource "spaceman_node_slot_reservation" "a" {
  node_id        = %[1]q
  space_id       = spaceman_space.s.id
  reserved_slots = %[2]d
}
resource "spaceman_node_slot_reservation" "b" {
  node_id        = %[1]q
  space_id       = spaceman_space.t.id
  reserved_slots = %[3]d
}
`, acc.nodeA.ID, a, b)
	}
	const res = "spaceman_node_slot_reservation.a"

	if _, err := acc.client.GetNodeSlots(context.Background(), acc.nodeA.ID); err != nil {
		accSteps(t, resource.TestStep{Config: hcl(2, 1), ExpectError: regexp.MustCompile(`needs\s+SpaceMan\s+0\.1\.34\s+or\s+later`)})
		return
	}

	setCapacityOverride(t, acc.nodeA.ID, 4)
	t.Cleanup(func() { setCapacityOverride(t, acc.nodeA.ID, "null") })
	var spaceID string
	reserved := func(want int64) error {
		s, err := acc.client.GetNodeSlots(context.Background(), acc.nodeA.ID)
		if err != nil {
			return err
		}
		if x, _ := s.Reservation(spaceID); x.ReservedSlots != want {
			return fmt.Errorf("reserved %d, want %d", x.ReservedSlots, want)
		}
		return nil
	}
	set := func(slots int64) func() {
		return func() {
			s, err := acc.client.GetNodeSlots(context.Background(), acc.nodeA.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := acc.client.SetNodeSlotReservation(context.Background(), acc.nodeA.ID, spaceID, s.Version, slots); err != nil {
				t.Fatal(err)
			}
		}
	}
	accSteps(t,
		resource.TestStep{Config: hcl(0, 1), PlanOnly: true, ExpectError: regexp.MustCompile(`between\s+1\s+and\s+256`)},
		resource.TestStep{Config: hcl(257, 1), PlanOnly: true, ExpectError: regexp.MustCompile(`between\s+1\s+and\s+256`)},
		resource.TestStep{Config: hcl(2, 1), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(res, "reserved_slots", "2"),
			resource.TestCheckResourceAttr(res, "reservation_counts", "true"),
			func(s *terraform.State) error {
				spaceID = stateAttr(s, "spaceman_space.s", "id")
				return reserved(2)
			},
		)},
		resource.TestStep{Config: hcl(2, 1), PlanOnly: true},
		resource.TestStep{Config: hcl(2, 1), ResourceName: res, ImportState: true, ImportStateVerify: true},
		resource.TestStep{Config: hcl(3, 1), Check: func(*terraform.State) error { return reserved(3) }},
		// The capacity is 4: the other space has 1.
		resource.TestStep{Config: hcl(4, 1), ExpectError: regexp.MustCompile(`above\s+its\s+capacity`)},
		resource.TestStep{PreConfig: set(1), Config: hcl(3, 1), PlanOnly: true, ExpectNonEmptyPlan: true},
		resource.TestStep{Config: hcl(3, 1), Check: func(*terraform.State) error { return reserved(3) }},
		resource.TestStep{PreConfig: set(0), Config: hcl(3, 1), PlanOnly: true, ExpectNonEmptyPlan: true},
		resource.TestStep{Config: hcl(3, 1), Check: func(*terraform.State) error { return reserved(3) }},
		// Destroy removes the reservations; the spaces stay.
		resource.TestStep{Config: spaces, Check: func(*terraform.State) error { return reserved(0) }},
	)
}
