# Keep two of the node's worker slots for this space (needs SpaceMan 0.1.34 or later).
resource "spaceman_node_slot_reservation" "platform" {
  node_id        = spaceman_node.builder.id
  space_id       = spaceman_space.platform.id
  reserved_slots = 2
}
