package provider

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// ---- reserved worker slots (SpaceMan ADR-0131) ----

// A reservation is its own resource, not an attribute: the API sets one (node, space) pair at a time
// (PUT /nodes/{node_id}/slots/{space_id}). A map on spaceman_node would make Terraform own every reservation of the node,
// also those set for spaces it does not manage, and a number on spaceman_space could not say which node it is on when the
// space moves.

// maxReservedSlots is SpaceMan's limits.MaxReservedSlots.
const maxReservedSlots = 256

// slotWriteAttempts bounds the retries of a write whose If-Match lost: every change of any reservation on a node changes
// the node's version, so reservations applied in parallel conflict with each other.
const slotWriteAttempts = 30

type slotReservationResource struct{ base }

func newSlotReservationResource() resource.Resource { return &slotReservationResource{} }

type slotReservationModel struct {
	ID            types.String `tfsdk:"id"`
	NodeID        types.String `tfsdk:"node_id"`
	SpaceID       types.String `tfsdk:"space_id"`
	ReservedSlots types.Int64  `tfsdk:"reserved_slots"`
	Counts        types.Bool   `tfsdk:"reservation_counts"`
}

func (r *slotReservationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_node_slot_reservation"
}

func (r *slotReservationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Keeps worker slots of a node for a space (`PUT /nodes/{node_id}/slots/{space_id}`, SpaceMan ADR-0131; the CLI's " +
			"`spaceman node reserve-slots`). It **needs SpaceMan 0.1.34 or later**, and the provider's token needs `node:write` (an " +
			"installation administrator). Unused reserved slots stay empty for the space, also while it has no work; running runs are " +
			"never stopped.\n\n" +
			"A node's reservations cannot be raised above its capacity in total, so to move slots from one space to another, make the " +
			"new reservation `depends_on` the lowered one. Use one resource per node and space: creating it takes over a reservation " +
			"already set for the pair, and destroying it removes the reservation. Import with `<node_id>/<space_id>`.",
		Attributes: map[string]schema.Attribute{
			"id":       idAttr("`<node_id>/<space_id>`."),
			"node_id":  requiredReplace("The node. The space must run on it for the slots to be reserved."),
			"space_id": requiredReplace("The space (active, on that node)."),
			"reserved_slots": schema.Int64Attribute{Required: true,
				Validators:          []validator.Int64{int64validator.Between(1, maxReservedSlots)},
				MarkdownDescription: "How many of the node's worker slots are kept for the space (1-256). To remove the reservation, destroy the resource."},
			"reservation_counts": schema.BoolAttribute{Computed: true,
				MarkdownDescription: "Whether the reservation counts now. `false` while the space is archived or runs on another node."},
		},
	}
}

func (r *slotReservationResource) toModel(nodeID string, x client.NodeSlotSpace, m *slotReservationModel) {
	m.ID = types.StringValue(nodeID + "/" + x.SpaceID)
	m.NodeID = types.StringValue(nodeID)
	m.SpaceID = types.StringValue(x.SpaceID)
	m.ReservedSlots = types.Int64Value(x.ReservedSlots)
	m.Counts = types.BoolValue(x.Counts)
}

// slots reads the node's slots. A 404 means the node is gone, unless the node can be read: then this SpaceMan has no
// reserved slots.
func (r *slotReservationResource) slots(ctx context.Context, d *diag.Diagnostics, summary, nodeID string) (s *client.NodeSlots, gone bool) {
	s, err := r.c.GetNodeSlots(ctx, nodeID)
	switch {
	case err == nil:
		return s, false
	case !client.IsNotFound(err):
		addAPIError(d, summary, err)
		return nil, false
	}
	switch _, nodeErr := r.c.GetNode(ctx, nodeID); {
	case client.IsNotFound(nodeErr):
		return nil, true
	case nodeErr != nil:
		addAPIError(d, summary, nodeErr)
	default:
		d.AddError(summary, err.Error()+"\n\nThis SpaceMan has no reserved worker slots: the resource "+needsSpaceMan0134+". Upgrade SpaceMan.")
	}
	return nil, false
}

// write sets the pair's reservation to want (0 removes it) with the node's current version, again when another change of
// the node got there first. ok false with no error means the node is gone.
func (r *slotReservationResource) write(ctx context.Context, d *diag.Diagnostics, summary, nodeID, spaceID string, want int64) (out *client.NodeSlots, ok bool) {
	for attempt := 1; ; attempt++ {
		cur, gone := r.slots(ctx, d, summary, nodeID)
		if gone || d.HasError() {
			return nil, false
		}
		if _, has := cur.Reservation(spaceID); want == 0 && !has {
			return cur, true
		}
		out, err := r.c.SetNodeSlotReservation(ctx, nodeID, spaceID, cur.Version, want)
		if err == nil {
			return out, true
		}
		var ae *client.APIError
		if attempt >= slotWriteAttempts || !errors.As(err, &ae) || ae.Code != "conflict" {
			addAPIError(d, summary, err)
			return nil, false
		}
		select {
		case <-ctx.Done():
			d.AddError(summary, ctx.Err().Error())
			return nil, false
		// Each round of concurrent writers has a winner, so a short, growing pause is enough.
		case <-time.After(time.Duration(min(attempt, 10)) * 20 * time.Millisecond):
		}
	}
}

func (r *slotReservationResource) set(ctx context.Context, m *slotReservationModel, d *diag.Diagnostics, summary string) {
	nodeID, spaceID := m.NodeID.ValueString(), m.SpaceID.ValueString()
	out, ok := r.write(ctx, d, summary, nodeID, spaceID, m.ReservedSlots.ValueInt64())
	if !ok {
		if !d.HasError() {
			d.AddError(summary, fmt.Sprintf("Node %s was not found.", nodeID))
		}
		return
	}
	x, found := out.Reservation(spaceID)
	if !found {
		d.AddError(summary, "SpaceMan accepted the reservation but does not list it.")
		return
	}
	r.toModel(nodeID, x, m)
}

func (r *slotReservationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m slotReservationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if r.set(ctx, &m, &resp.Diagnostics, "Could not reserve the worker slots"); resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *slotReservationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m slotReservationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, gone := r.slots(ctx, &resp.Diagnostics, "Could not read the worker slot reservation", m.NodeID.ValueString())
	if resp.Diagnostics.HasError() {
		return
	}
	var x client.NodeSlotSpace
	found := false
	if !gone {
		x, found = s.Reservation(m.SpaceID.ValueString())
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	r.toModel(m.NodeID.ValueString(), x, &m)
	if !x.Counts {
		resp.Diagnostics.AddWarning("Reserved worker slots do not count",
			fmt.Sprintf("Space %s is archived or no longer on node %s, so its reservation of %d slots keeps nothing free.",
				x.SpaceID, m.NodeID.ValueString(), x.ReservedSlots))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *slotReservationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m slotReservationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if r.set(ctx, &m, &resp.Diagnostics, "Could not change the worker slot reservation"); resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *slotReservationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m slotReservationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A node that is gone took its reservations with it.
	r.write(ctx, &resp.Diagnostics, "Could not remove the worker slot reservation", m.NodeID.ValueString(), m.SpaceID.ValueString(), 0)
}

func (r *slotReservationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	ids := splitImportID(req.ID, 2, "<node_id>/<space_id>", &resp.Diagnostics)
	if ids == nil {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("node_id"), ids[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("space_id"), ids[1])...)
}
