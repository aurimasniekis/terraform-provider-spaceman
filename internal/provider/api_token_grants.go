package provider

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// ---- scoped token grants (SpaceMan ADR-0117, v0.1.23) ----
//
// A grant of an API token is a role in a domain, optionally narrowed to some permissions of the role. SpaceMan echoes the
// list sorted and de-duplicated and omits it for a whole-role grant, so the schema holds it as a set and a whole-role grant
// as null.

// permissionNameRE is the shape of a permission name ("object:action"); which names exist is SpaceMan's to say (422).
var permissionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*:[a-z][a-z0-9_]*$`)

var tokenGrantType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"role": types.StringType, "domain": types.StringType, "permissions": types.SetType{ElemType: types.StringType}}}

type tokenGrantModel struct {
	Role        types.String `tfsdk:"role"`
	Domain      types.String `tfsdk:"domain"`
	Permissions types.Set    `tfsdk:"permissions"`
}

// tokenGrantsValue is the state value of SpaceMan's grants: a whole-role grant has null permissions.
func tokenGrantsValue(gs []client.TokenGrant) types.Set {
	elems := make([]attr.Value, 0, len(gs))
	for _, g := range gs {
		perms := types.SetNull(types.StringType)
		if len(g.Permissions) > 0 {
			vs := make([]attr.Value, 0, len(g.Permissions))
			for _, p := range g.Permissions {
				vs = append(vs, types.StringValue(p))
			}
			perms = types.SetValueMust(types.StringType, vs)
		}
		elems = append(elems, types.ObjectValueMust(tokenGrantType.AttrTypes, map[string]attr.Value{
			"role": types.StringValue(g.Role), "domain": types.StringValue(g.Domain), "permissions": perms}))
	}
	return types.SetValueMust(tokenGrantType, elems)
}

// tokenGrant is a planned grant: an empty Role or Domain, or Unknown permissions, stands for a value that is unknown
// until apply (such a grant cannot be checked at plan time).
type tokenGrant struct {
	client.TokenGrant
	PermsUnknown bool
}

func readTokenGrants(ctx context.Context, v types.Set, d *diagnostics) []tokenGrant {
	var ms []tokenGrantModel
	d.Append(v.ElementsAs(ctx, &ms, false)...)
	out := make([]tokenGrant, 0, len(ms))
	for _, m := range ms {
		g := tokenGrant{}
		g.Role, g.Domain = m.Role.ValueString(), m.Domain.ValueString()
		switch {
		case m.Permissions.IsUnknown():
			g.PermsUnknown = true
		case !m.Permissions.IsNull():
			var ps []types.String
			d.Append(m.Permissions.ElementsAs(ctx, &ps, false)...)
			for _, p := range ps {
				if p.IsUnknown() {
					g.PermsUnknown = true
				} else {
					g.Permissions = append(g.Permissions, p.ValueString())
				}
			}
			sort.Strings(g.Permissions)
		}
		out = append(out, g)
	}
	return out
}

// permissionInfo mirrors one entry of SpaceMan's permission catalog (authz.catalog): the weakest role that holds it and
// whether it is effective only in "*".
type permissionInfo struct {
	role       string
	globalOnly bool
}

// permissionCatalog mirrors SpaceMan 0.1.34's catalog for the plan-time check. A name missing here is not an error at
// plan time (a newer SpaceMan may know it): SpaceMan answers 422 for a name it does not know.
var permissionCatalog = buildPermissionCatalog()

func buildPermissionCatalog() map[string]permissionInfo {
	m := map[string]permissionInfo{}
	add := func(role string, globalOnly bool, names ...string) {
		for _, n := range names {
			m[n] = permissionInfo{role: role, globalOnly: globalOnly}
		}
	}
	add("viewer", false, "space:read", "run:read", "inbox:read", "inbox:read_own", "queue:read", "queue:read_own", "message:read",
		"human_action:read", "attachment:read", "subscription:read", "kb:read", "memory:read", "space_config:read", "template:read",
		"human_type:read", "prompt:read", "mcp:read", "skill:read", "approval_policy:read", "xspace:read", "inquiry:read_own")
	add("viewer", true, "node:read")
	add("operator", false, "space:write", "run:control", "run:diagnose", "terminal:watch", "recording:read", "inbox:write", "queue:write",
		"message:write", "human_action:respond", "approval:decide", "attachment:write", "subscription:write", "replay:execute",
		"kb:write", "memory:write", "space_config:write", "xspace:write", "inquiry:ask", "inquiry:read", "inquiry:review")
	add("operator", true, "event_connection:read")
	add("admin", false, "space:export", "terminal:takeover", "recording:delete", "secret:write", "retention:write",
		"space_role_rename:admin", "telegram_group:write", "human_type_permission:write")
	add("admin", true, "space:create", "space:purge", "space:relocate", "node:write", "node:enroll", "approval_policy:write",
		"template:write", "human_type:write", "prompt:write", "mcp:write", "skill:write", "account:read", "account:write",
		"event_connection:write", "user:read", "user:write", "token:admin", "audit:read", "backup:run", "system:read", "system:write",
		"inquiry:configure")
	return m
}

// holdsPermission reports whether a held grant holds permission p (in its own domain), as authz.GrantHolds: a whole role
// holds what its role has; a narrowed grant holds what it lists. The caller skips names the catalog does not know.
func holdsPermission(h client.TokenGrant, p string, info permissionInfo) bool {
	if len(h.Permissions) > 0 {
		for _, q := range h.Permissions {
			if q == p {
				return true
			}
		}
		return false
	}
	return roleRank[h.Role] >= roleRank[info.role]
}

// scopeProblem says why SpaceMan would refuse the permission list of a grant (authz.ScopePermissions), or "".
func scopeProblem(g tokenGrant) string {
	for _, p := range g.Permissions {
		info, ok := permissionCatalog[p]
		switch {
		case !ok:
			continue
		case roleRank[g.Role] < roleRank[info.role]:
			return "permission " + p + " is not held by the role " + g.Role + " (it needs " + info.role + ")"
		case info.globalOnly && g.Domain != "*":
			return "permission " + p + " is only effective in the domain \"*\""
		}
	}
	return ""
}

// tokenGrantCovered mirrors SpaceMan's coverage (ADR-0019, ADR-0117): a whole-role grant is covered by a whole-role grant
// of at least its role in its domain or *, and a narrowed grant never covers one; a narrowed grant is covered when, for
// every listed permission, some held grant in its domain or * holds it. A permission the catalog does not know is skipped.
func tokenGrantCovered(held []client.TokenGrant, want tokenGrant) bool {
	inDomain := func(h client.TokenGrant) bool { return h.Domain == want.Domain || h.Domain == "*" }
	if len(want.Permissions) == 0 {
		w, ok := roleRank[want.Role]
		if !ok {
			return false
		}
		for _, h := range held {
			if len(h.Permissions) == 0 && inDomain(h) && roleRank[h.Role] >= w {
				return true
			}
		}
		return false
	}
	for _, p := range want.Permissions {
		info, ok := permissionCatalog[p]
		if !ok {
			continue
		}
		found := false
		for _, h := range held {
			if inDomain(h) && holdsPermission(h, p, info) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// tokenGrantsFromPlan is the request body's grants.
func tokenGrantsFromPlan(ctx context.Context, v types.Set, d *diagnostics) []client.TokenGrant {
	gs := readTokenGrants(ctx, v, d)
	out := make([]client.TokenGrant, 0, len(gs))
	for _, g := range gs {
		out = append(out, g.TokenGrant)
	}
	return out
}

func describeGrant(g tokenGrant) string {
	s := g.Role + " in " + g.Domain
	if len(g.Permissions) > 0 {
		s += " (" + strings.Join(g.Permissions, ", ") + ")"
	}
	return s
}
