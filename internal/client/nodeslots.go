package client

import "context"

// ---- reserved worker slots (SpaceMan ADR-0131) ----

// NodeSlots are the parts of a node's worker slots (GET /nodes/{id}/slots) the provider reads.
type NodeSlots struct {
	NodeID string `json:"node_id"`
	// Version is the node's version, the If-Match of a change to a reservation.
	Version int64           `json:"version"`
	Spaces  []NodeSlotSpace `json:"spaces"`
}

// NodeSlotSpace is one space's part of a node's worker slots.
type NodeSlotSpace struct {
	SpaceID       string `json:"space_id"`
	ReservedSlots int64  `json:"reserved_slots"`
	// Counts is false for the reservation of a space that is archived or has moved to another node.
	Counts bool `json:"reservation_counts"`
}

// Reservation is the space's reservation on the node, if it has one.
func (s *NodeSlots) Reservation(spaceID string) (NodeSlotSpace, bool) {
	for _, x := range s.Spaces {
		if x.SpaceID == spaceID && x.ReservedSlots > 0 {
			return x, true
		}
	}
	return NodeSlotSpace{}, false
}

// GetNodeSlots is GET /nodes/{id}/slots (404 on a SpaceMan without reserved slots).
func (c *Client) GetNodeSlots(ctx context.Context, nodeID string) (*NodeSlots, error) {
	var out NodeSlots
	return &out, c.get(ctx, "/nodes/"+esc(nodeID)+"/slots", &out)
}

// SetNodeSlotReservation is PUT /nodes/{id}/slots/{space_id} (If-Match: the node's version); 0 slots removes the
// reservation.
func (c *Client) SetNodeSlotReservation(ctx context.Context, nodeID, spaceID string, version, slots int64) (*NodeSlots, error) {
	var out NodeSlots
	return &out, c.put(ctx, "/nodes/"+esc(nodeID)+"/slots/"+esc(spaceID), version, map[string]int64{"reserved_slots": slots}, &out)
}
