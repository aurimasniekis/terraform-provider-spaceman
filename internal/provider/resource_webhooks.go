package provider

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// needsSpaceMan0134 ends the descriptions and diagnostics of what SpaceMan has only from 0.1.34.
const needsSpaceMan0134 = "needs SpaceMan 0.1.34 or later"

// addMissingAPIError reports a failed call of an operation that older SpaceMan versions lack. A 404 is ambiguous (no
// such object, or no such operation), so probe, a call that answers 404 only on such a server, decides.
func addMissingAPIError(d *diag.Diagnostics, summary, what string, err, probe error) {
	if client.IsNotFound(err) && client.IsNotFound(probe) {
		d.AddError(summary, err.Error()+"\n\nThis SpaceMan has no "+what+": the resource "+needsSpaceMan0134+". Upgrade SpaceMan.")
		return
	}
	addAPIError(d, summary, err)
}

func (b *base) addWebhookError(ctx context.Context, d *diag.Diagnostics, summary string, err error) {
	var probe error
	if client.IsNotFound(err) {
		_, probe = b.c.ListWebhookSources(ctx)
	}
	addMissingAPIError(d, summary, "GitLab webhook sources", err, probe)
}

// webhookGone reports whether a 404 of a read means the object is gone. On a SpaceMan without webhook sources it does
// not: that is reported, and the state is kept.
func (b *base) webhookGone(ctx context.Context, d *diag.Diagnostics, summary string, err error) bool {
	if client.IsNotFound(err) {
		if _, probe := b.c.ListWebhookSources(ctx); !client.IsNotFound(probe) {
			return true
		}
	}
	b.addWebhookError(ctx, d, summary, err)
	return false
}

// ---- validators ----

// signingTokenFormat checks a GitLab signing token without ever putting it in a diagnostic. It is SpaceMan's check: the
// encoded length too, because the base64 decoder skips line breaks.
type signingTokenFormat struct{}

func (signingTokenFormat) Description(context.Context) string {
	return "`whsec_` followed by the base64 of 32 bytes"
}
func (s signingTokenFormat) MarkdownDescription(ctx context.Context) string {
	return s.Description(ctx)
}
func (signingTokenFormat) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	enc, ok := strings.CutPrefix(req.ConfigValue.ValueString(), "whsec_")
	key, err := base64.StdEncoding.Strict().DecodeString(enc)
	if !ok || len(enc) != base64.StdEncoding.EncodedLen(32) || err != nil || len(key) != 32 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid signing token",
			"The signing token must be whsec_ followed by the base64 of 32 bytes, with no white space around it: file() keeps a "+
				"trailing newline, so use trimspace() (the value is not shown).")
	}
}

// canonicalAddress accepts an IP address or CIDR range only as SpaceMan stores it, so the value read back equals the
// configured one.
type canonicalAddress struct{}

func (canonicalAddress) Description(context.Context) string {
	return "an IP address or CIDR range in canonical form, e.g. `192.0.2.7` or `192.0.2.0/24`"
}
func (c canonicalAddress) MarkdownDescription(ctx context.Context) string { return c.Description(ctx) }
func (canonicalAddress) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	s := req.ConfigValue.ValueString()
	if p, err := netip.ParsePrefix(s); err == nil && !p.Addr().Is4In6() && p.Masked().String() == s {
		return
	}
	if ip, err := netip.ParseAddr(s); err == nil && !ip.Is4In6() && ip.Zone() == "" && ip.String() == s {
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Not a canonical address",
		"\""+s+"\" must be an IP address or a CIDR range in canonical form (lower case, host bits zero, IPv4 not written as IPv6).")
}

// distinctIgnoringCase refuses entries that differ only in case: SpaceMan keeps one of them, so the value read back
// would not be the configured one.
type distinctIgnoringCase struct{}

func (distinctIgnoringCase) Description(context.Context) string {
	return "entries differ by more than case"
}
func (v distinctIgnoringCase) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (distinctIgnoringCase) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	seen := map[string]bool{}
	for _, e := range req.ConfigValue.Elements() {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		if k := strings.ToLower(s.ValueString()); seen[k] {
			resp.Diagnostics.AddAttributeError(req.Path, "Entries differ only in case", "\""+s.ValueString()+"\" is listed twice; SpaceMan compares projects without regard to case.")
			return
		} else {
			seen[k] = true
		}
	}
}

// ---- webhook source ----

var webhookSourceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

type webhookSourceResource struct{ base }

func newWebhookSourceResource() resource.Resource { return &webhookSourceResource{} }

type webhookSourceModel struct {
	ID                    types.String `tfsdk:"id"`
	Name                  types.String `tfsdk:"name"`
	SpaceID               types.String `tfsdk:"space_id"`
	GitLabURL             types.String `tfsdk:"gitlab_url"`
	AuthMode              types.String `tfsdk:"auth_mode"`
	Enabled               types.Bool   `tfsdk:"enabled"`
	AllowedProjects       types.Set    `tfsdk:"allowed_projects"`
	AllowedAddresses      types.Set    `tfsdk:"allowed_addresses"`
	SigningTokenWO        types.String `tfsdk:"signing_token_wo"`
	SigningTokenWOVersion types.Int64  `tfsdk:"signing_token_wo_version"`
	SecretOverlapSeconds  types.Int64  `tfsdk:"secret_overlap_seconds"`
	Secret                types.String `tfsdk:"secret"`
	SecretSetAt           types.String `tfsdk:"secret_set_at"`
	HookID                types.String `tfsdk:"hook_id"`
	SourceKey             types.String `tfsdk:"source_key"`
	URL                   types.String `tfsdk:"url"`
}

func (r *webhookSourceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_webhook_source"
}

func (r *webhookSourceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	optStringSet := func(desc string, checks ...validator.Set) schema.SetAttribute {
		return schema.SetAttribute{Optional: true, Computed: true, ElementType: types.StringType, MarkdownDescription: desc,
			PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()}, Validators: checks}
	}
	stable := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, MarkdownDescription: desc,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A GitLab webhook source: GitLab posts its events to SpaceMan (`/webhook-sources`, SpaceMan ADR-0129). It " +
			"**" + needsSpaceMan0134 + "**, and the provider's token must be an installation administrator's. A source without " +
			"`space_id` belongs to the installation and reaches a space only through `spaceman_webhook_grant`. One source is one trust " +
			"boundary: whoever holds its secret can forge events for every project it covers.\n\n" +
			"**The secret.** Either give GitLab's signing token in `signing_token_wo` (write-only: never in a plan or the state), or leave " +
			"it out and SpaceMan generates the secret, which it shows once: the provider then keeps it in the **state** as the sensitive " +
			"`secret`, so protect the state backend. Change `signing_token_wo_version` to rotate. A source in use by a subscription " +
			"cannot be destroyed. Import takes the source ID and adopts no secret.",
		Attributes: map[string]schema.Attribute{
			"id": idAttr("The source ID, also the `connection_id` of a subscription."),
			"name": schema.StringAttribute{Required: true, MarkdownDescription: "Lowercase letters, digits and dashes (2-63), unique among event connections.",
				Validators: []validator.String{stringvalidator.RegexMatches(webhookSourceName, "must be 2-63 lowercase letters, digits and dashes")}},
			"space_id": schema.StringAttribute{Optional: true, MarkdownDescription: "The owning space. Left out: the installation's source. Changing it replaces the source.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"gitlab_url": schema.StringAttribute{Required: true, MarkdownDescription: "The GitLab's address; links to other hosts are dropped from events.",
				Validators: []validator.String{stringvalidator.UTF8LengthAtMost(500)}},
			"auth_mode": optString("`signing` (default, GitLab 19.0 and later) or `secret_token` (older GitLab; no replay protection, needs an https "+
				"public address, the secret is always generated). Changing it ends the old secret at once.",
				stringvalidator.OneOf("signing", "secret_token")),
			"enabled": optBool("Whether events are accepted (`true` on create). Left out: kept as is, also when SpaceMan itself disabled the source. " +
				"**`enabled = true` turns a source on again that a restore of SpaceMan disabled**: a restore brings back revoked grants and old " +
				"secrets, so it disables every source until an administrator has reviewed it, and the next apply would skip that review. Leave " +
				"`enabled` out, or review the source first; a refresh warns about a source SpaceMan disabled."),
			"allowed_projects": optStringSet("Projects (`group/project`) and groups (`group/`) the source accepts. Left out: kept as is (empty on create: no restriction). Set `[]` to lift it. Entries must differ by more than case.", setvalidator.SizeAtMost(200), distinctIgnoringCase{}),
			"allowed_addresses": optStringSet("IP addresses and CIDR ranges requests may come from, in canonical form. Left out: kept as is (empty on create: no "+
				"restriction). Set `[]` to lift it.", setvalidator.SizeAtMost(100), setvalidator.ValueStringsAre(canonicalAddress{})),
			"signing_token_wo": schema.StringAttribute{Optional: true, WriteOnly: true, Sensitive: true,
				Validators: []validator.String{signingTokenFormat{}},
				MarkdownDescription: "A signing token GitLab generated (`whsec_…`), signing mode only (write-only). Sent on create, on a change of " +
					"`auth_mode` and when `signing_token_wo_version` changes."},
			"signing_token_wo_version": schema.Int64Attribute{Optional: true,
				MarkdownDescription: "Change this number to rotate the secret: `signing_token_wo` is sent when set, otherwise SpaceMan generates a new " +
					"secret. Removing it rotates nothing. After an import it is unset, so setting it rotates."},
			"secret_overlap_seconds": schema.Int64Attribute{Optional: true, Validators: []validator.Int64{int64validator.Between(0, 604800)},
				MarkdownDescription: "How long the old secret stays valid after a rotation (SpaceMan's default 86400, at most 604800; `0` drops it " +
					"at once, after a leak). Used only when rotating."},
			"secret": schema.StringAttribute{Computed: true, Sensitive: true,
				MarkdownDescription: "The secret SpaceMan generated, for GitLab's webhook. Null when you gave the token, after an import, and after a rotation outside Terraform."},
			"secret_set_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When the current secret was set (RFC 3339)."},
			"hook_id": schema.StringAttribute{Computed: true, MarkdownDescription: "The unguessable part of the endpoint: GitLab posts to " +
				"`/webhooks/gitlab/<hook_id>`.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"source_key": stable("The source's part of an event subject (`evt.gitlab.<source_key>.webhook.…`); it stays when the source is renamed."),
			"url": stable("The full URL GitLab posts to. Null while central has no `webhooks.public_base_url`: it is then central's public URL " +
				"followed by `/webhooks/gitlab/<hook_id>`."),
		},
	}
}

func (r *webhookSourceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var mode, token types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("auth_mode"), &mode)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("signing_token_wo"), &token)...)
	if mode.ValueString() == "secret_token" && !token.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("signing_token_wo"), "No signing token in secret_token mode",
			"SpaceMan generates the secret token itself (the `secret` attribute). Remove signing_token_wo.")
	}
}

// rotates reports whether applying plan over prior sets a new secret.
func rotates(plan, prior *webhookSourceModel) bool {
	mode := !plan.AuthMode.IsUnknown() && !plan.AuthMode.IsNull() && !plan.AuthMode.Equal(prior.AuthMode)
	return mode || (!plan.SigningTokenWOVersion.IsNull() && !plan.SigningTokenWOVersion.Equal(prior.SigningTokenWOVersion))
}

// ModifyPlan keeps the secret and its time from the state unless the update rotates, or may: an auth_mode unknown until
// apply can turn out to be another mode.
func (r *webhookSourceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, prior webhookSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.AuthMode.IsUnknown() || rotates(&plan, &prior) {
		plan.Secret, plan.SecretSetAt = types.StringUnknown(), types.StringUnknown()
	} else {
		plan.Secret, plan.SecretSetAt = prior.Secret, prior.SecretSetAt
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// toModel takes the server's view of the source. It leaves the secret alone.
func (r *webhookSourceResource) toModel(s *client.WebhookSource, m *webhookSourceModel) {
	m.ID = types.StringValue(s.ID)
	m.Name = types.StringValue(s.Name)
	m.SpaceID = types.StringNull()
	if s.SpaceID != "" {
		m.SpaceID = types.StringValue(s.SpaceID)
	}
	m.GitLabURL = types.StringValue(s.GitLabURL)
	m.AuthMode = types.StringValue(s.AuthMode)
	m.Enabled = types.BoolValue(s.Enabled)
	m.AllowedProjects = setValue(s.AllowedProjects)
	m.AllowedAddresses = setValue(s.AllowedAddresses)
	m.SigningTokenWO = types.StringNull()
	m.SecretSetAt = types.StringValue(s.SecretSetAt)
	m.HookID = types.StringValue(s.HookID)
	m.SourceKey = types.StringValue(s.SourceKey)
	m.URL = types.StringPointerValue(s.URL)
}

// takeSecret records the answer of a call that set a secret.
func (r *webhookSourceResource) takeSecret(out *client.WebhookSecret, m *webhookSourceModel, d *diag.Diagnostics) {
	r.toModel(&out.Source, m)
	m.Secret = types.StringNull()
	if out.Secret != "" {
		m.Secret = types.StringValue(out.Secret)
	}
	if out.Warning != "" {
		d.AddWarning("GitLab cannot post to this source safely", out.Warning)
	}
}

// configToken reads the write-only token from the configuration (it is never in the plan or the state).
func (r *webhookSourceResource) configToken(ctx context.Context, cfg tfsdk.Config, d *diag.Diagnostics) string {
	var t types.String
	d.Append(cfg.GetAttribute(ctx, path.Root("signing_token_wo"), &t)...)
	return strOrEmpty(t)
}

func (r *webhookSourceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m webhookSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	token := r.configToken(ctx, req.Config, &resp.Diagnostics)
	projects := stringSet(ctx, m.AllowedProjects, &resp.Diagnostics)
	addresses := stringSet(ctx, m.AllowedAddresses, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	out, err := r.c.CreateWebhookSource(ctx, client.WebhookSourceInput{Name: m.Name.ValueString(), SpaceID: strOrEmpty(m.SpaceID),
		GitLabURL: m.GitLabURL.ValueString(), AuthMode: strOrEmpty(m.AuthMode), SigningToken: token, Enabled: boolPtr(m.Enabled),
		AllowedProjects: projects, AllowedAddresses: addresses})
	if err != nil {
		r.addWebhookError(ctx, &resp.Diagnostics, "Could not create the webhook source", err)
		return
	}
	r.takeSecret(out, &m, &resp.Diagnostics)
	setVersion(ctx, resp.Private, out.Source.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *webhookSourceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m webhookSourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.c.GetWebhookSource(ctx, m.ID.ValueString())
	if err != nil {
		if r.webhookGone(ctx, &resp.Diagnostics, "Could not read the webhook source", err) {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	// A secret set elsewhere makes the stored one stale.
	if !m.SecretSetAt.IsNull() && m.SecretSetAt.ValueString() != s.SecretSetAt {
		m.Secret = types.StringNull()
	}
	r.toModel(s, &m)
	warnDisabled(s, &resp.Diagnostics)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// warnDisabled says why SpaceMan itself disabled a source. Enabling it clears the reason, so the plan is the last
// place it shows.
func warnDisabled(s *client.WebhookSource, d *diag.Diagnostics) {
	if s.DisabledReason == "" {
		return
	}
	d.AddWarning("SpaceMan disabled the webhook source "+s.Name, "Reason: "+s.DisabledReason+". After a restore, revoked grants and old "+
		"secrets are back: review the source, its grants and its secret before enabling it. With enabled = true in the configuration "+
		"the next apply enables it.")
}

func (r *webhookSourceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior webhookSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	token := r.configToken(ctx, req.Config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := prior.ID.ValueString()
	version := getVersion(ctx, req.Private, &resp.Diagnostics)
	cur, err := r.c.GetWebhookSource(ctx, id)
	if err != nil {
		r.addWebhookError(ctx, &resp.Diagnostics, "Could not read the webhook source", err)
		return
	}
	if version == 0 {
		version = cur.Version
	}
	m := plan
	m.Secret, m.SigningTokenWO = prior.Secret, types.StringNull()
	if !plan.Name.Equal(prior.Name) || !plan.GitLabURL.Equal(prior.GitLabURL) || !plan.Enabled.Equal(prior.Enabled) ||
		!plan.AllowedProjects.Equal(prior.AllowedProjects) || !plan.AllowedAddresses.Equal(prior.AllowedAddresses) {
		in := client.WebhookSourcePatch{Name: plan.Name.ValueString(), GitLabURL: plan.GitLabURL.ValueString(), Enabled: cur.Enabled,
			AllowedProjects: cur.AllowedProjects, AllowedAddresses: cur.AllowedAddresses}
		if !plan.Enabled.IsUnknown() && !plan.Enabled.IsNull() {
			in.Enabled = plan.Enabled.ValueBool()
		}
		if !plan.AllowedProjects.IsUnknown() && !plan.AllowedProjects.IsNull() {
			in.AllowedProjects = stringSet(ctx, plan.AllowedProjects, &resp.Diagnostics)
		}
		if !plan.AllowedAddresses.IsUnknown() && !plan.AllowedAddresses.IsNull() {
			in.AllowedAddresses = stringSet(ctx, plan.AllowedAddresses, &resp.Diagnostics)
		}
		in.AllowedProjects, in.AllowedAddresses = orEmpty(in.AllowedProjects), orEmpty(in.AllowedAddresses)
		s, err := r.c.UpdateWebhookSource(ctx, id, version, in)
		if err != nil {
			r.addWebhookError(ctx, &resp.Diagnostics, "Could not update the webhook source", err)
			return
		}
		cur, version = s, s.Version
		setVersion(ctx, resp.Private, version, &resp.Diagnostics)
	}
	r.toModel(cur, &m)
	if !rotates(&plan, &prior) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	// Until the new secret is set the state keeps the old mode and version, so a failed rotation is tried again.
	m.SigningTokenWOVersion = prior.SigningTokenWOVersion
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)

	var out *client.WebhookSecret
	if !plan.AuthMode.IsUnknown() && !plan.AuthMode.IsNull() && plan.AuthMode.ValueString() != cur.AuthMode {
		out, err = r.c.ChangeWebhookAuthMode(ctx, id, version, client.WebhookModeInput{AuthMode: plan.AuthMode.ValueString(), SigningToken: token})
	} else {
		in := client.WebhookRotationInput{SigningToken: token}
		if !plan.SecretOverlapSeconds.IsNull() && !plan.SecretOverlapSeconds.IsUnknown() {
			in.OverlapSeconds = plan.SecretOverlapSeconds.ValueInt64Pointer()
		}
		out, err = r.c.RotateWebhookSecret(ctx, id, version, in)
	}
	if err != nil {
		r.addWebhookError(ctx, &resp.Diagnostics, "Could not set the new webhook secret", err)
		return
	}
	m.SigningTokenWOVersion = plan.SigningTokenWOVersion
	r.takeSecret(out, &m, &resp.Diagnostics)
	setVersion(ctx, resp.Private, out.Source.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *webhookSourceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m webhookSourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cur, err := r.c.GetWebhookSource(ctx, m.ID.ValueString())
	if err != nil {
		// A source already gone needs nothing.
		r.webhookGone(ctx, &resp.Diagnostics, "Could not read the webhook source", err)
		return
	}
	if err := r.c.DeleteWebhookSource(ctx, m.ID.ValueString(), cur.Version); err != nil {
		r.addWebhookError(ctx, &resp.Diagnostics, "Could not delete the webhook source", err)
	}
}

func (r *webhookSourceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importPassthrough(ctx, req, resp)
}

// ---- webhook grant ----

type webhookGrantResource struct{ base }

func newWebhookGrantResource() resource.Resource { return &webhookGrantResource{} }

type webhookGrantModel struct {
	ID        types.String `tfsdk:"id"`
	SourceID  types.String `tfsdk:"source_id"`
	SpaceID   types.String `tfsdk:"space_id"`
	Path      types.String `tfsdk:"path"`
	ProjectID types.Int64  `tfsdk:"project_id"`
	CreatedAt types.String `tfsdk:"created_at"`
	CreatedBy types.String `tfsdk:"created_by"`
}

func (r *webhookGrantResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_webhook_grant"
}

func (r *webhookGrantResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Gives a space a GitLab project or group of an installation's webhook source " +
			"(`/webhook-sources/{source_id}/grants`, SpaceMan ADR-0129). Without a grant the space sees none of the source's events. It " +
			"**" + needsSpaceMan0134 + "**, and the provider's token must be an installation administrator's. A space's own source has " +
			"no grants. Every change replaces the grant. Import with `<source_id>/<grant_id>`.",
		Attributes: map[string]schema.Attribute{
			"id":        idAttr("The grant ID."),
			"source_id": requiredReplace("The installation's webhook source."),
			"space_id":  requiredReplace("The space that receives the events (not archived)."),
			"path": schema.StringAttribute{Required: true, MarkdownDescription: "A project (`group/project`) or, ending in `/`, a group with its subgroups (`group/`).",
				Validators:    []validator.String{stringvalidator.UTF8LengthAtMost(500)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"project_id": schema.Int64Attribute{Optional: true, Validators: []validator.Int64{int64validator.AtLeast(1)},
				MarkdownDescription: "Pins a project's grant to GitLab's project ID (not for a group).",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()}},
			"created_at": computedString("When the grant was given (RFC 3339)."),
			"created_by": computedString("Who gave the grant."),
		},
	}
}

func (r *webhookGrantResource) toModel(g *client.WebhookGrant, m *webhookGrantModel) {
	m.ID = types.StringValue(g.ID)
	m.SourceID = types.StringValue(g.SourceID)
	m.SpaceID = types.StringValue(g.SpaceID)
	m.Path = types.StringValue(g.Path)
	m.ProjectID = types.Int64Null()
	if g.ProjectID != 0 {
		m.ProjectID = types.Int64Value(g.ProjectID)
	}
	m.CreatedAt = types.StringValue(g.CreatedAt)
	m.CreatedBy = types.StringValue(g.CreatedBy)
}

func (r *webhookGrantResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m webhookGrantModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	g, err := r.c.AddWebhookGrant(ctx, m.SourceID.ValueString(), client.WebhookGrantInput{SpaceID: m.SpaceID.ValueString(),
		Path: m.Path.ValueString(), ProjectID: int64OrZero(m.ProjectID)})
	if err != nil {
		r.addWebhookError(ctx, &resp.Diagnostics, "Could not create the webhook grant", err)
		return
	}
	r.toModel(g, &m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

var errNoGrant = errors.New("no such grant")

func (r *webhookGrantResource) find(ctx context.Context, sourceID, id string) (*client.WebhookGrant, error) {
	l, err := r.c.ListWebhookGrants(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	for i := range l {
		if l[i].ID == id {
			return &l[i], nil
		}
	}
	return nil, errNoGrant
}

func (r *webhookGrantResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m webhookGrantModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	g, err := r.find(ctx, m.SourceID.ValueString(), m.ID.ValueString())
	if errors.Is(err, errNoGrant) {
		resp.State.RemoveResource(ctx)
		return
	} else if err != nil {
		if r.webhookGone(ctx, &resp.Diagnostics, "Could not read the webhook grant", err) {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	r.toModel(g, &m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update is never called: every configurable attribute replaces the grant.
func (r *webhookGrantResource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
}

func (r *webhookGrantResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m webhookGrantModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteWebhookGrant(ctx, m.SourceID.ValueString(), m.ID.ValueString()); err != nil {
		addAPIError(&resp.Diagnostics, "Could not revoke the webhook grant", err)
	}
}

func (r *webhookGrantResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	p := splitImportID(req.ID, 2, "<source_id>/<grant_id>", &resp.Diagnostics)
	if p == nil {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("source_id"), p[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), p[1])...)
}
