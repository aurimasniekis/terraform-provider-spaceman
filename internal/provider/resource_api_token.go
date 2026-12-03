package provider

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// ---- API tokens (SpaceMan ADR-0019; Terraform-managed by operator decision, SpaceMan ADR-0116) ----
//
// The secret is a computed, sensitive attribute set once, by Create, from SpaceMan's create response. Nothing else ever
// writes it: Read, import and plan keep whatever the state holds and never fetch it (SpaceMan cannot return it again).
// It is never logged and never put into a diagnostic.

type apiTokenResource struct{ base }

func newAPITokenResource() resource.Resource { return &apiTokenResource{} }

var (
	_ resource.ResourceWithModifyPlan  = (*apiTokenResource)(nil)
	_ resource.ResourceWithImportState = (*apiTokenResource)(nil)
)

type apiTokenModel struct {
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	Grants        types.Set    `tfsdk:"grants"`
	ExpiresInDays types.Int64  `tfsdk:"expires_in_days"`
	NeverExpires  types.Bool   `tfsdk:"never_expires"`
	Rotation      types.String `tfsdk:"rotation"`
	Token         types.String `tfsdk:"token"`
	Hint          types.String `tfsdk:"hint"`
	UserID        types.String `tfsdk:"user_id"`
	ParentTokenID types.String `tfsdk:"parent_token_id"`
	CreatedAt     types.String `tfsdk:"created_at"`
	ExpiresAt     types.String `tfsdk:"expires_at"`
}

func (r *apiTokenResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_api_token"
}

const apiTokenDescription = "A SpaceMan API token (`POST /tokens`, `GET /tokens`, `DELETE /tokens/{id}`) for an external service, with its " +
	"secret in `token` (SpaceMan ADR-0116, which reverses \"Terraform does not manage API tokens\").\n\n" +
	"**The secret is stored in the Terraform state.** `token` is sensitive, so plans and the CLI hide it, but anyone who can read " +
	"the state (or a plan file) can read it and act as the token. Keep the state in a backend that is encrypted at rest and " +
	"readable only by the people and pipelines that would be allowed to hold the token itself, and never commit a local state " +
	"file. The provider sets `token` only when it creates the token, never reads it again (SpaceMan cannot return it) and never " +
	"logs it or puts it in a diagnostic.\n\n" +
	"**Who owns the token.** SpaceMan issues a token to the user whose API token the provider uses (the root token cannot issue " +
	"tokens), and records the provider's token as its parent (`parent_token_id`). Each grant must be covered by that user's " +
	"grants and, since the request carries the provider's token, by that token's grants too: the provider checks both at plan " +
	"time, and refuses a provider token that was itself issued by a token (SpaceMan refuses it too). Requests with the new token " +
	"are authorized as the token **and** its user, so it loses whatever the user loses. Revoking the provider's own token (for " +
	"example when rotating the Terraform credential) revokes every token it issued: the next plan then creates them again. " +
	"For a service, prefer a dedicated SpaceMan user (`spaceman_user` with `spaceman_user_grants` holding only what the service needs) " +
	"and a provider configuration (an alias) that authenticates as that user, so the service's actions are attributed to it and " +
	"its token does not depend on the Terraform user's credential. SpaceMan has no service principals.\n\n" +
	"**Checks.** The provider, not SpaceMan, checks at plan time that the new token's grants are covered by the provider user's and the provider token's grants (SpaceMan 0.1.23 and later enforce it centrally too). The check only sees grants that exist when planning: a grant whose role or domain is unknown until apply (for example a domain taken from a space created in the same run) is skipped, and grants that `spaceman_user_grants` adds in the same apply are not in the provider user's grants yet, so a token that needs them is refused. Apply the grants first (for example `terraform apply -target=spaceman_user_grants.x`), then the token.\n\n" +
	"**The provider's own token** (the one it authenticates with) cannot be managed or imported: destroying it would revoke the provider's credential and every token it issued.\n\n" +
	"**Grants.** A grant is a role (`viewer`, `operator`, `admin`) in a domain (a space ID or `*`), optionally narrowed with `permissions` to some " +
	"permissions of the role (SpaceMan 0.1.23, ADR-0117). For a service that files inbox items and reads back only what it filed, use " +
	"`{ role = \"operator\", domain = \"*\", permissions = [\"inbox:write\", \"inbox:read_own\", \"queue:read_own\"] }` on a token owned by a dedicated " +
	"user. Without `permissions`, the narrowest grant that may add inbox items is `operator` in a domain (which also allows running and steering " +
	"agents there), and `viewer` reads every inbox item and task in its domain, not only the ones the token filed.\n\n" +
	"**Lifecycle.** A token cannot be changed in place: a change of `name`, `grants`, `expires_in_days` or `rotation` replaces it. Use " +
	"`lifecycle { create_before_destroy = true }` so the new token exists before the old one is revoked. Destroying the resource " +
	"revokes the token. A token revoked or expired outside Terraform is removed from the state at the next refresh (with a " +
	"warning), so the plan creates a new one.\n\n" +
	"**Import** takes the token ID (`atk_…`) and adopts only its metadata: SpaceMan never returns a secret, so `token` stays " +
	"empty after an import, and `rotation` and `expires_in_days` are adopted from the configuration without replacing the token. To " +
	"get a secret into the state, replace it (for example with `terraform apply -replace`).\n\n" +
	"Needs SpaceMan 0.1.0 or later; grants narrowed with `permissions` need 0.1.23 or later."

func (r *apiTokenResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: apiTokenDescription,
		Attributes: map[string]schema.Attribute{
			"id": idAttr("The token ID (`atk_…`)."),
			"name": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("terraform"),
				MarkdownDescription: "Display name, 1-100 characters (default `terraform`). Changing it replaces the token.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)}},
			"grants": schema.SetNestedAttribute{Required: true,
				MarkdownDescription: "The token's role grants (1-64), each meant to be covered by the grants of the provider's user and token (the provider checks this at plan time when the values are known). A grant " +
					"is a role in a domain, optionally narrowed to `permissions`. Changing them replaces the token.",
				Validators: []validator.Set{setvalidator.SizeBetween(1, 64)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"role": schema.StringAttribute{Required: true, MarkdownDescription: "`viewer`, `operator` or `admin`.",
						Validators: []validator.String{stringvalidator.OneOf("viewer", "operator", "admin")}},
					"domain": schema.StringAttribute{Required: true, MarkdownDescription: "A space ID, or `*` for every space and global administration."},
					"permissions": schema.SetAttribute{Optional: true, ElementType: types.StringType,
						MarkdownDescription: "Narrows the grant to these permissions of its role (1-32 names like `inbox:write`, `inbox:read_own`, `queue:read_own`); " +
							"left out, the grant is the whole role. Each must be held by the role and effective in the domain, and covered by the grants of the provider's user and token (SpaceMan answers 422 for an unknown name). " +
							"SpaceMan stores them sorted and without duplicates. Needs SpaceMan 0.1.23 or later.",
						Validators: []validator.Set{setvalidator.SizeBetween(1, 32),
							setvalidator.ValueStringsAre(stringvalidator.RegexMatches(permissionNameRE, "must look like object:action (for example inbox:write)"))}},
				}}},
			"expires_in_days": schema.Int64Attribute{Optional: true,
				MarkdownDescription: "Lifetime in days (1-366), counted from creation. Left out, the token never expires. Changing it " +
					"replaces the token. An expired token is created again at the next apply.",
				Validators: []validator.Int64{int64validator.Between(1, 366)}},
			"never_expires": schema.BoolAttribute{Computed: true,
				MarkdownDescription: "Whether the token never expires (`expires_in_days` left out)."},
			"rotation": schema.StringAttribute{Optional: true,
				MarkdownDescription: "Any value; changing it replaces the token (a new secret, the old token revoked). Feed it a counter " +
					"you bump by hand or, for scheduled rotation, `time_rotating.<name>.id` (hashicorp/time)."},
			"token": schema.StringAttribute{Computed: true, Sensitive: true, PlanModifiers: keep,
				MarkdownDescription: "The bearer secret (`spaceman_at_…`), set once when the token is created and kept in the state " +
					"(protect the state backend). Empty after an import: SpaceMan never returns a secret again."},
			"hint":            computedString("The last four characters of the secret, as SpaceMan shows them."),
			"user_id":         computedString("The user the token acts for (the provider's user when it was created)."),
			"parent_token_id": computedString("The API token that issued this one (the provider's token), if any. Revoking it revokes this token too."),
			"created_at":      computedString("When the token was created (RFC 3339)."),
			"expires_at":      computedString("When the token expires (RFC 3339); empty when it never does."),
		},
	}
}

// apiTokenReplaces reports why the plan needs a new token, or "" when the state's token stays. An imported token (no
// secret in the state) adopts rotation and a configured lifetime instead of being replaced: SpaceMan returns neither.
func apiTokenReplaces(plan, prior *apiTokenModel) string {
	imported := prior.Token.IsNull() || prior.Token.ValueString() == ""
	switch {
	case !plan.Name.IsUnknown() && !plan.Name.Equal(prior.Name):
		return "name"
	case !plan.Grants.IsUnknown() && !plan.Grants.Equal(prior.Grants):
		return "grants"
	case !plan.Rotation.Equal(prior.Rotation) && (!imported || !prior.Rotation.IsNull()):
		return "rotation"
	}
	if plan.ExpiresInDays.IsUnknown() {
		return "expires_in_days"
	}
	neverPlanned := plan.ExpiresInDays.IsNull()
	if !prior.NeverExpires.IsNull() && neverPlanned != prior.NeverExpires.ValueBool() {
		return "expires_in_days"
	}
	if neverPlanned || plan.ExpiresInDays.Equal(prior.ExpiresInDays) {
		return ""
	}
	if imported && prior.ExpiresInDays.IsNull() {
		return "" // an imported expiring token: adopt the configured lifetime
	}
	return "expires_in_days"
}

// ModifyPlan derives never_expires, replaces the token when its configuration changes, and checks a new token's grants
// against the provider's principal before anything is created.
func (r *apiTokenResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan apiTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.ExpiresInDays.IsUnknown() {
		plan.NeverExpires = types.BoolValue(plan.ExpiresInDays.IsNull())
	}
	if req.State.Raw.IsNull() {
		r.checkIssuable(ctx, &plan, &resp.Diagnostics)
	} else {
		var prior apiTokenModel
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if attr := apiTokenReplaces(&plan, &prior); attr != "" {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root(attr))
		} else {
			plan.NeverExpires = prior.NeverExpires
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// checkIssuable refuses, at plan time, a token SpaceMan would refuse: the root token issues none, a token issued by a
// token issues none, and every grant must be covered by the provider's user and token (ADR-0019).
func (r *apiTokenResource) checkIssuable(ctx context.Context, plan *apiTokenModel, d *diagnostics) {
	if r.c == nil || plan.Grants.IsUnknown() || plan.Grants.IsNull() {
		return
	}
	want := readTokenGrants(ctx, plan.Grants, d)
	if d.HasError() {
		return
	}
	me, err := r.c.GetMe(ctx)
	if err != nil {
		addAPIError(d, "Could not read the provider's principal", err)
		return
	}
	if me.Root || me.User == nil {
		d.AddAttributeError(path.Root("grants"), "The root token cannot issue API tokens",
			"SpaceMan issues API tokens only to users (ADR-0019). Configure the provider with an API token of the user who should own "+
				"this token (preferably a dedicated user for the service), not the root token.")
		return
	}
	held := make([]client.TokenGrant, 0, len(me.User.Grants))
	for _, g := range me.User.Grants {
		held = append(held, client.TokenGrant{Role: g.Role, Domain: g.Domain})
	}
	var own *client.APIToken // the provider's token, when it authenticates with one
	if me.SessionID != "" {
		mine, err := r.c.ListMyAPITokens(ctx)
		if err != nil {
			addAPIError(d, "Could not list the provider user's API tokens", err)
			return
		}
		for _, t := range mine {
			if t.ID == me.SessionID {
				own = t
			}
		}
	}
	if own != nil && own.ParentTokenID != "" {
		d.AddAttributeError(path.Root("grants"), "The provider's token cannot issue API tokens",
			"The provider authenticates with API token "+own.ID+", which was itself issued by token "+own.ParentTokenID+
				"; SpaceMan does not let such a token issue tokens. Use a token the user created directly.")
		return
	}
	for _, g := range want {
		if g.Role == "" || g.Domain == "" || g.PermsUnknown {
			continue // unknown until apply: SpaceMan checks it when the token is created
		}
		if why := scopeProblem(g); why != "" {
			d.AddAttributeError(path.Root("grants"), "Invalid permissions in grant",
				fmt.Sprintf("The grant %s: %s (SpaceMan refuses it with 422).", describeGrant(g), why))
		} else if !tokenGrantCovered(held, g) {
			d.AddAttributeError(path.Root("grants"), "Grant exceeds the provider user's grants",
				fmt.Sprintf("The grant %s is not covered by the grants of user %s, who would own the token (ADR-0019, ADR-0117): "+
					"a whole-role grant must be covered by the same or a stronger whole role in the same domain, or in *; a grant narrowed to "+
					"permissions, by grants that hold every one of them.", describeGrant(g), me.User.ID))
		} else if own != nil && !tokenGrantCovered(own.Grants, g) {
			d.AddAttributeError(path.Root("grants"), "Grant exceeds the provider token's grants",
				fmt.Sprintf("The grant %s is not covered by the grants of the provider's own token %s, which would issue it: "+
					"a token never issues more than it holds.", describeGrant(g), own.ID))
		}
	}
}

// refuseOwnToken refuses the provider's own token (id == the token it authenticates with): managing it would let a
// destroy revoke the provider's credential and every token it issued.
func (r *apiTokenResource) refuseOwnToken(ctx context.Context, id string, d *diagnostics) bool {
	me, err := r.c.GetMe(ctx)
	if err != nil {
		addAPIError(d, "Could not read the provider's principal", err)
		return true
	}
	if me.SessionID != "" && me.SessionID == id {
		d.AddError("Cannot manage the provider's own API token",
			"API token "+id+" is the token this provider authenticates with. Managing it would let a destroy revoke the provider's "+
				"own credential and every token it issued. Create a separate token for Terraform to manage instead.")
		return true
	}
	return false
}

var roleRank = map[string]int{"viewer": 1, "operator": 2, "admin": 3}

// toModel copies SpaceMan's metadata into m. token, rotation and expires_in_days are Terraform's own and stay as they are.
func (r *apiTokenResource) toModel(t *client.APIToken, m *apiTokenModel) {
	m.ID = types.StringValue(t.ID)
	m.Name = types.StringValue(t.Name)
	m.Grants = tokenGrantsValue(t.Grants)
	m.NeverExpires = types.BoolValue(t.NeverExpires)
	m.Hint = types.StringValue(t.Hint)
	m.UserID = types.StringValue(t.UserID)
	m.ParentTokenID = types.StringValue(t.ParentTokenID)
	m.CreatedAt = types.StringValue(t.CreatedAt.UTC().Format(time.RFC3339))
	m.ExpiresAt = types.StringValue("")
	if t.ExpiresAt != nil && !t.NeverExpires {
		m.ExpiresAt = types.StringValue(t.ExpiresAt.UTC().Format(time.RFC3339))
	}
}

// find returns the token: from the provider user's own tokens, else from every token (token:admin), so that a token of
// another user is reported instead of being silently forgotten. nil means SpaceMan has no such token.
func (r *apiTokenResource) find(ctx context.Context, id string, d *diagnostics) *client.APIToken {
	mine, err := r.c.ListMyAPITokens(ctx)
	if err != nil {
		addAPIError(d, "Could not list the provider user's API tokens", err)
		return nil
	}
	for _, t := range mine {
		if t.ID == id {
			return t
		}
	}
	all, err := r.c.ListAllAPITokens(ctx)
	if err != nil {
		addAPIError(d, "API token "+id+" is not one of the provider user's tokens",
			fmt.Errorf("%w\n\nThe provider can only manage tokens of its own user, unless its token holds token:admin "+
				"(admin in *) to look at other users' tokens", err))
		return nil
	}
	for _, t := range all {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func (r *apiTokenResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m apiTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	in := client.CreateAPITokenInput{Name: m.Name.ValueString(), Grants: tokenGrantsFromPlan(ctx, m.Grants, &resp.Diagnostics),
		ExpiresInDays: int64OrZero(m.ExpiresInDays), NeverExpires: m.ExpiresInDays.IsNull()}
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.c.CreateAPIToken(ctx, in)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not create the API token", err)
		return
	}
	if created.Token == nil || created.Token.ID == "" || created.Secret == "" {
		resp.Diagnostics.AddError("Unexpected answer from SpaceMan", "POST /tokens returned no token ID or no secret.")
		return
	}
	r.toModel(created.Token, &m)
	m.Token = types.StringValue(created.Secret)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *apiTokenResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m apiTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.ID.ValueString()
	if r.refuseOwnToken(ctx, id, &resp.Diagnostics) {
		return
	}
	t := r.find(ctx, id, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if t == nil {
		resp.Diagnostics.AddWarning("API token not found", "SpaceMan has no API token "+id+"; it is removed from the state and will be created again.")
		resp.State.RemoveResource(ctx)
		return
	}
	if t.Purpose != "" {
		resp.Diagnostics.AddError("Not an API token", "Token "+id+" is an internal SpaceMan token (purpose "+t.Purpose+
			"), which has no secret and is managed by its owner (for example spaceman_admin_mcp_server).")
		return
	}
	if !t.Usable(time.Now()) {
		why := "expired"
		if t.RevokedAt != nil {
			why = "was revoked"
		}
		resp.Diagnostics.AddWarning("API token "+why,
			"API token "+id+" ("+t.Name+") "+why+" outside Terraform; it is removed from the state and will be created again. "+
				"Revoking a token also revokes the tokens it issued, so this happens when the provider's own token is rotated.")
		resp.State.RemoveResource(ctx)
		return
	}
	r.toModel(t, &m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update only adopts plan-only values (rotation and a lifetime adopted after an import): every change SpaceMan would see
// replaces the token instead (ModifyPlan).
func (r *apiTokenResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior apiTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.Token = prior.Token
	m.Hint, m.UserID, m.ParentTokenID, m.CreatedAt, m.ExpiresAt = prior.Hint, prior.UserID, prior.ParentTokenID, prior.CreatedAt, prior.ExpiresAt
	m.NeverExpires = prior.NeverExpires
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *apiTokenResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m apiTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.ID.ValueString()
	if r.refuseOwnToken(ctx, id, &resp.Diagnostics) {
		return
	}
	_, err := r.c.RevokeMyAPIToken(ctx, id)
	if client.IsNotFound(err) {
		// Not the provider user's token (or unknown): revoke it as a token administrator; gone is gone.
		if _, err = r.c.RevokeAnyAPIToken(ctx, id); client.IsNotFound(err) {
			return
		}
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not revoke the API token", err)
	}
}

func (r *apiTokenResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// Only the ID: Read fills in the metadata. No secret exists to adopt, so token stays null.
	if r.refuseOwnToken(ctx, req.ID, &resp.Diagnostics) {
		return
	}
	importPassthrough(ctx, req, resp)
}
