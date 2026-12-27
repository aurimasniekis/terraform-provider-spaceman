package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// ---- connections ----

type eventConnectionResource struct{ base }

func newEventConnectionResource() resource.Resource { return &eventConnectionResource{} }

type eventConnectionModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	URL            types.String `tfsdk:"url"`
	CAPEM          types.String `tfsdk:"ca_pem"`
	Stream         types.String `tfsdk:"stream"`
	Enabled        types.Bool   `tfsdk:"enabled"`
	CredsWO        types.String `tfsdk:"creds_wo"`
	CredsWOVersion types.Int64  `tfsdk:"creds_wo_version"`
	ClientID       types.String `tfsdk:"client_id"`
	HasCA          types.Bool   `tfsdk:"has_ca"`
}

func (r *eventConnectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_event_connection"
}

func (r *eventConnectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Pulse connection (`/event-connections`). The `.creds` content is write-only: sealed by SpaceMan, never returned and never " +
			"stored by Terraform (requires Terraform 1.11 or later). Deleting is refused while a subscription uses the connection.",
		Attributes: map[string]schema.Attribute{
			"id":   idAttr("The connection ID."),
			"name": schema.StringAttribute{Required: true, MarkdownDescription: "Unique name: lowercase letters, digits and dashes (2-63)."},
			"url":  schema.StringAttribute{Required: true, MarkdownDescription: "`nats://host:port` or `tls://host:port`."},
			"ca_pem": schema.StringAttribute{Optional: true, Computed: true, Default: stringDefaultEmpty,
				MarkdownDescription: "A PEM CA certificate for `tls://` (not secret, but never returned: the API reports only `has_ca`)."},
			"stream": optString("The JetStream stream (default `EVENTS`)."),
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "Whether subscriptions on the connection consume (default `true`)."},
			"creds_wo": schema.StringAttribute{Required: true, WriteOnly: true, Sensitive: true,
				MarkdownDescription: "The `.creds` file content issued by Pulse (write-only). Sent on create and whenever `creds_wo_version` changes."},
			"creds_wo_version": woVersion("creds_wo"),
			"client_id":        schema.StringAttribute{Computed: true, MarkdownDescription: "The Pulse client the credentials belong to (from the JWT)."},
			"has_ca":           schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether a CA certificate is stored."},
		},
	}
}

func (r *eventConnectionResource) toModel(c *client.EventConnection, m *eventConnectionModel) {
	m.ID = types.StringValue(c.ID)
	m.Name = types.StringValue(c.Name)
	m.URL = types.StringValue(c.URL)
	m.Stream = types.StringValue(c.Stream)
	m.Enabled = types.BoolValue(c.Enabled)
	m.ClientID = types.StringValue(c.ClientID)
	m.HasCA = types.BoolValue(c.HasCA)
	// ca_pem is never returned: keep the configured value, but notice a CA removed (or added) elsewhere.
	if m.CAPEM.IsNull() || m.CAPEM.IsUnknown() || (strOrEmpty(m.CAPEM) != "") != c.HasCA {
		if c.HasCA {
			m.CAPEM = types.StringValue("(set outside Terraform)")
		} else {
			m.CAPEM = types.StringValue("")
		}
	}
	m.CredsWO = types.StringNull()
}

func (r *eventConnectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m eventConnectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	var creds types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("creds_wo"), &creds)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c, err := r.c.CreateEventConnection(ctx, client.EventConnectionInput{Name: m.Name.ValueString(), URL: m.URL.ValueString(), Creds: creds.ValueString(),
		CAPEM: strOrEmpty(m.CAPEM), Stream: strOrEmpty(m.Stream), Enabled: m.Enabled.ValueBool()})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not create the event connection", err)
		return
	}
	r.toModel(c, &m)
	setVersion(ctx, resp.Private, c.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *eventConnectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m eventConnectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c, err := r.c.GetEventConnection(ctx, m.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	} else if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the event connection", err)
		return
	}
	r.toModel(c, &m)
	setVersion(ctx, resp.Private, c.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *eventConnectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior eventConnectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := client.EventConnectionInput{Name: m.Name.ValueString(), URL: m.URL.ValueString(), CAPEM: strOrEmpty(m.CAPEM), Stream: strOrEmpty(m.Stream),
		Enabled: m.Enabled.ValueBool()}
	if !m.CredsWOVersion.Equal(prior.CredsWOVersion) {
		var creds types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("creds_wo"), &creds)...)
		in.Creds = creds.ValueString()
	}
	v := getVersion(ctx, req.Private, &resp.Diagnostics)
	if v == 0 {
		cur, err := r.c.GetEventConnection(ctx, prior.ID.ValueString())
		if err != nil {
			addAPIError(&resp.Diagnostics, "Could not read the event connection", err)
			return
		}
		v = cur.Version
	}
	c, err := r.c.UpdateEventConnection(ctx, prior.ID.ValueString(), v, in)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not update the event connection", err)
		return
	}
	r.toModel(c, &m)
	setVersion(ctx, resp.Private, c.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *eventConnectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m eventConnectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteEventConnection(ctx, m.ID.ValueString()); err != nil {
		addAPIError(&resp.Diagnostics, "Could not delete the event connection", err)
	}
}

func (r *eventConnectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importPassthrough(ctx, req, resp)
}

// ---- templates ----

type eventTemplateResource struct{ base }

func newEventTemplateResource() resource.Resource { return &eventTemplateResource{} }

type eventTemplateModel struct {
	ID              types.String `tfsdk:"id"`
	Slug            types.String `tfsdk:"slug"`
	Name            types.String `tfsdk:"name"`
	Description     types.String `tfsdk:"description"`
	Definition      types.String `tfsdk:"definition"`
	Notes           types.String `tfsdk:"notes"`
	LatestVersion   types.Int64  `tfsdk:"latest_version"`
	LatestVersionID types.String `tfsdk:"latest_version_id"`
}

// definitionValidator checks that a definition parses into the API's shape, with known filter ops and optional filters
// naming defined variables (the server validates the rest of its meaning).
type definitionValidator struct{}

func (definitionValidator) Description(context.Context) string {
	return "must be a template definition as JSON"
}
func (v definitionValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (definitionValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	d, err := parseDefinition(req.ConfigValue.ValueString())
	if err == nil {
		err = checkDefinition(d)
	}
	if err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid template definition", err.Error())
	}
}

func (r *eventTemplateResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_event_template"
}

func (r *eventTemplateResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A custom event template (`/event-templates`). `definition` and `notes` describe the latest published version; changing them " +
			"publishes the next immutable version (`PUT /event-templates/{id}/draft`, `POST /event-template-versions/{id}/publish`). Subscriptions " +
			"that follow the latest version move to it when its subject stays the same and they do not include confidential events; the others are reported. SpaceMan has no API to rename or " +
			"delete a template: identifying fields are fixed and destroying the resource only removes it from Terraform's state.",
		Attributes: map[string]schema.Attribute{
			"id":          idAttr("The template ID."),
			"slug":        fixedString("Unique identifier. Fixed after creation.", "An event template's slug"),
			"name":        fixedString("Display name. Fixed after creation.", "An event template's name"),
			"description": fixedOptString("Description. Fixed after creation.", "An event template's description"),
			"definition": schema.StringAttribute{Required: true, Validators: []validatorString{definitionValidator{}},
				MarkdownDescription: "The definition as JSON (use `jsonencode`): `subject`, `variables`, `filters`, `input_schema`, `title`, `body`, " +
					"`instructions`, `correlation`, `urgency`. A filter has `path`, `op` (`eq`, `ne`, `in`, `exists`, `absent`, `prefix`), `value` " +
					"or `values`, and optionally `if_set` or `unless_set` naming a variable: the filter applies only when that variable has a value " +
					"(`if_set`) or has none (`unless_set`). Formatting and key order never cause a diff."},
			"notes":             defaultEmpty("Notes recorded with the published version."),
			"latest_version":    schema.Int64Attribute{Computed: true, MarkdownDescription: "Number of the latest published version."},
			"latest_version_id": schema.StringAttribute{Computed: true, MarkdownDescription: "ID of the latest published version (subscribe to it)."},
		},
	}
}

func (r *eventTemplateResource) toModel(t *client.EventTemplate, m *eventTemplateModel) {
	m.ID = types.StringValue(t.ID)
	m.Slug = types.StringValue(t.Slug)
	m.Name = types.StringValue(t.Name)
	m.Description = types.StringValue(t.Description)
	if lp := t.LatestPublished(); lp != nil {
		m.Definition = definitionValue(m.Definition, lp.Definition)
		m.Notes = types.StringValue(lp.Notes)
		m.LatestVersion = types.Int64Value(lp.Version)
		m.LatestVersionID = types.StringValue(lp.ID)
	} else {
		m.Definition = types.StringValue("{}")
		m.Notes = types.StringValue("")
		m.LatestVersion, m.LatestVersionID = types.Int64Value(0), types.StringValue("")
	}
}

func (r *eventTemplateResource) publishVersion(ctx context.Context, versionID string, diags *diagnostics) bool {
	res, err := r.c.PublishEventTemplateVersion(ctx, versionID)
	if err != nil {
		addAPIError(diags, "Could not publish the event template", err)
		return false
	}
	if len(res.HeldSubscriptions) > 0 {
		diags.AddWarning("Some subscriptions did not move to the new version",
			fmt.Sprintf("Subscriptions following the template's latest version stay on their version when the new definition changes their "+
				"subject or no longer binds their variables (a subject change needs a new Pulse grant), or when they have include_confidential on "+
				"(an installation administrator moves those by setting template_version_id, unless this apply also updates their template_version_id): %s.", strings.Join(res.HeldSubscriptions, ", ")))
	}
	return true
}

func (r *eventTemplateResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m eventTemplateModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	def, err := parseDefinition(m.Definition.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid template definition", err.Error())
		return
	}
	t, err := r.c.CreateEventTemplate(ctx, client.CreateEventTemplateInput{Slug: m.Slug.ValueString(), Name: m.Name.ValueString(),
		Description: strOrEmpty(m.Description), Definition: *def})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not create the event template", err)
		return
	}
	id := t.ID
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	d := t.Draft()
	if d == nil {
		resp.Diagnostics.AddError("Could not publish the event template", "the created template has no draft")
		return
	}
	if notes := strOrEmpty(m.Notes); notes != "" {
		if d, err = r.c.SaveEventTemplateDraft(ctx, id, client.EventTemplateDraftInput{Definition: *def, Notes: notes}); err != nil {
			addAPIError(&resp.Diagnostics, "Could not save the event template's draft", err)
			return
		}
	}
	if !r.publishVersion(ctx, d.ID, &resp.Diagnostics) {
		return
	}
	if t, err = r.c.GetEventTemplate(ctx, id); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the event template", err)
		return
	}
	r.toModel(t, &m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *eventTemplateResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m eventTemplateModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	t, err := r.c.GetEventTemplate(ctx, m.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	} else if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the event template", err)
		return
	}
	r.toModel(t, &m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *eventTemplateResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m eventTemplateModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	def, err := parseDefinition(m.Definition.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid template definition", err.Error())
		return
	}
	id := m.ID.ValueString()
	t, err := r.c.GetEventTemplate(ctx, id)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the event template", err)
		return
	}
	if d := t.Draft(); d != nil {
		draftReplacedWarning(&resp.Diagnostics, "event template", d.Version)
	}
	d, err := r.c.SaveEventTemplateDraft(ctx, id, client.EventTemplateDraftInput{Definition: *def, Notes: strOrEmpty(m.Notes)})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not save the event template's draft", err)
		return
	}
	if !r.publishVersion(ctx, d.ID, &resp.Diagnostics) {
		return
	}
	if t, err = r.c.GetEventTemplate(ctx, id); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the event template", err)
		return
	}
	r.toModel(t, &m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *eventTemplateResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m eventTemplateModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	noDeleteWarning(&resp.Diagnostics, "event template", m.ID.ValueString())
}

func (r *eventTemplateResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importPassthrough(ctx, req, resp)
}

// ---- subscriptions ----

type subscriptionResource struct{ base }

func newEventSubscriptionResource() resource.Resource { return &subscriptionResource{} }

type startModel struct {
	Policy types.String `tfsdk:"policy"`
	Time   types.String `tfsdk:"time"`
	Seq    types.Int64  `tfsdk:"seq"`
}

type subscriptionModel struct {
	ID                  types.String `tfsdk:"id"`
	SpaceID             types.String `tfsdk:"space_id"`
	Name                types.String `tfsdk:"name"`
	ConnectionID        types.String `tfsdk:"connection_id"`
	TemplateVersionID   types.String `tfsdk:"template_version_id"`
	Follow              types.String `tfsdk:"follow"`
	Custom              types.String `tfsdk:"custom"`
	Vars                types.Map    `tfsdk:"vars"`
	Enabled             types.Bool   `tfsdk:"enabled"`
	Start               types.Object `tfsdk:"start"`
	Delivery            types.String `tfsdk:"delivery"`
	WhilePaused         types.String `tfsdk:"while_paused"`
	IngestOwn           types.Bool   `tfsdk:"ingest_own"`
	IngestOwnScope      types.String `tfsdk:"ingest_own_scope"`
	IncludeConfidential types.Bool   `tfsdk:"include_confidential"`
	TemplateID          types.String `tfsdk:"template_id"`
	Subject             types.String `tfsdk:"subject"`
	Durable             types.String `tfsdk:"durable"`
	Consumer            types.String `tfsdk:"consumer"`
	Grant               types.String `tfsdk:"grant"`
}

func (r *subscriptionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_event_subscription"
}

func (r *subscriptionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An event subscription of a space (`/spaces/{id}/subscriptions`): a template version (or a custom definition) bound to a " +
			"Pulse connection. With `follow = \"latest\"` SpaceMan moves the subscription to newly published template versions; that move is not " +
			"drift. Deliveries, quarantine and the consumer's position are runtime state and are not managed.",
		Attributes: map[string]schema.Attribute{
			"id":            idAttr("The subscription ID."),
			"space_id":      requiredReplace("The space."),
			"name":          schema.StringAttribute{Required: true, MarkdownDescription: "Name, unique in the space (at most 80 characters)."},
			"connection_id": requiredReplace("The Pulse connection. Changing it replaces the subscription."),
			"template_version_id": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "A published template version. With `follow = \"latest\"` this is the starting version; SpaceMan moves it forward.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"follow": schema.StringAttribute{Optional: true, Computed: true, Default: stringDefault("pinned"),
				Validators:          []validatorString{stringvalidator.OneOf("pinned", "latest")},
				MarkdownDescription: "`pinned` (default) or `latest` (move to newly published versions that keep the subject, unless `include_confidential` is on)."},
			"custom": schema.StringAttribute{Optional: true, Validators: []validatorString{definitionValidator{}},
				MarkdownDescription: "A custom definition as JSON instead of a template version (cannot follow)."},
			"vars": schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType,
				MarkdownDescription: "Variable values. Only the configured variables are compared: defaults SpaceMan fills in are not drift.",
				PlanModifiers:       []planmodifier.Map{mapUseStateForUnknown()}},
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "Whether the subscription consumes (default `true`)."},
			"start": schema.SingleNestedAttribute{Optional: true,
				MarkdownDescription: "Where the consumer starts: applied on create, and on an update whenever this value changes (recreating the " +
					"consumer; required when the subject changes). Anything but `new` replays history. Left out: `new` (no history).",
				Attributes: map[string]schema.Attribute{
					"policy": schema.StringAttribute{Required: true, Validators: []validatorString{stringvalidator.OneOf("new", "all", "time", "seq")},
						MarkdownDescription: "`new`, `all`, `time` or `seq`."},
					"time": schema.StringAttribute{Optional: true, MarkdownDescription: "RFC 3339 time for `time`."},
					"seq":  schema.Int64Attribute{Optional: true, MarkdownDescription: "Stream sequence for `seq`."},
				}},
			"delivery": schema.StringAttribute{Optional: true, Computed: true, Default: stringDefault("durable"),
				Validators:    []validatorString{stringvalidator.OneOf("durable", "core")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				MarkdownDescription: "`durable` (default): a JetStream durable consumer, acknowledged after the inbox commit, redelivered and replayable. " +
					"`core`: a plain NATS Core subscription for sources that publish without JetStream. **Non-durable**: no replay, no redelivery, " +
					"no cursor (leave `start` out), and messages published while SpaceMan is disconnected are lost. Changing it replaces the subscription."},
			"while_paused": schema.StringAttribute{Optional: true, Computed: true, Default: stringDefault("defer"),
				Validators: []validatorString{stringvalidator.OneOf("defer", "wake", "stop")},
				MarkdownDescription: "While the space is paused: `defer` (default) keeps ingesting and tells control about new items when the " +
					"space resumes; `wake` keeps ingesting and tells control at once; `stop` stops the subscription until the space resumes " +
					"(durable events wait in the stream; core NATS messages published meanwhile are lost)."},
			"ingest_own": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Ingest events this SpaceMan published itself (its `spaceman-origin`); default `false`, when they are filtered as a loop guard. " +
					"Allowed only when the subscription's subject is exactly `evt.spaceman.fleet.run.dialog_detected` or `evt.spaceman.fleet.run.dialog_cleared`; " +
					"any other subject (wildcards, inbox, task and every event ingestion can cause) is refused by SpaceMan when applying. " +
					"Only own events for the subscription's own space at automation depth 0 are ingested, so what an ingestion caused is never ingested again; " +
					"`event_depth`, the rate limit and deduplication still apply. Needs SpaceMan 0.1.16 or later."},
			"ingest_own_scope": schema.StringAttribute{Optional: true, Computed: true, Default: stringDefault("space"),
				Validators: []validatorString{stringvalidator.OneOf("space", "fleet")},
				MarkdownDescription: "Whose run dialog events `ingest_own` admits: `space` (default) only this space's own; `fleet` every space's. " +
					"`fleet` needs `ingest_own = true` and a fleet-scope grant for the space (`spaceman_event_fleet_scope_grant`, which only an " +
					"operator-level token can create); without one SpaceMan refuses it with 403. The grant is checked again for every event, so after a " +
					"revocation other spaces' events are filtered, and updating the subscription is refused until this is set back to `space`. " +
					"A fleet-scoped subscription ingests only the identifying fields of the event data (`space_id`, `run_id`, `dialog_id`, `dialog`, " +
					"`signal`, `detected_at`, `cleared_at`). Sent to SpaceMan only when it is `fleet` (or when leaving `fleet`), so configurations that do not " +
					"set it keep working against an older SpaceMan. Needs SpaceMan 0.1.17 or later."},
			"include_confidential": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Accept confidential issues and confidential or internal comments of a GitLab webhook source " +
					"(`spaceman_webhook_source`); default `false`. Only for a subscription on such a source. **Set by installation " +
					"administrators only:** turning it on, and changing the subject, variables, definition or following while it is on, " +
					"needs the provider's token to be an installation administrator's; turning it off does not. Sent to SpaceMan only when " +
					"it is `true` (or when turning it off). With `follow = \"latest\"`, publishing a new template version does not move a " +
					"subscription while this is on: it stays on its version until an installation administrator sets `template_version_id` " +
					"to the newer one, or until this is turned off, which moves it to the latest version if that keeps the subject. " +
					"It " + needsSpaceMan0134 + "."},
			"template_id": computedString("The template of `template_version_id`."),
			"subject":     schema.StringAttribute{Computed: true, MarkdownDescription: "The effective Pulse filter."},
			"durable":     computedString("The durable name the Pulse operator must grant."),
			"consumer":    schema.StringAttribute{Computed: true, MarkdownDescription: "The JetStream consumer (`<client_id>_<durable>`)."},
			"grant":       schema.StringAttribute{Computed: true, MarkdownDescription: "The Pulse grant the subscription needs."},
		},
	}
}

var _ resource.ResourceWithModifyPlan = (*subscriptionResource)(nil)

// ModifyPlan marks what a change of the subscription's source recomputes. Moving to another template version (of any
// template) or changing the custom definition changes template_id; switching to a custom definition clears
// template_version_id when the configuration leaves it out; and SpaceMan binds the variables against the new definition
// (filling in its defaults), so vars the configuration leaves out are known only after the apply.
func (r *subscriptionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state subscriptionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	customChanged := !plan.Custom.Equal(state.Custom)
	if !customChanged && !plan.TemplateVersionID.IsUnknown() && plan.TemplateVersionID.Equal(state.TemplateVersionID) {
		return
	}
	var cfgVersion types.String
	var cfgVars types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("template_version_id"), &cfgVersion)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("vars"), &cfgVars)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.TemplateID = types.StringUnknown()
	if customChanged && cfgVersion.IsNull() {
		plan.TemplateVersionID = types.StringUnknown()
	}
	if cfgVars.IsNull() {
		plan.Vars = types.MapUnknown(types.StringType)
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

func (r *subscriptionResource) cursor(ctx context.Context, v types.Object, diags *diagnostics) *client.Cursor {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	var s startModel
	diags.Append(v.As(ctx, &s, objectAsOptions)...)
	c := &client.Cursor{Policy: s.Policy.ValueString(), Seq: int64OrZero(s.Seq)}
	if t := strOrEmpty(s.Time); t != "" {
		tm, err := time.Parse(time.RFC3339, t)
		if err != nil {
			diags.AddAttributeError(path.Root("start").AtName("time"), "Invalid start time", err.Error())
			return nil
		}
		c.Time = &tm
	}
	return c
}

// toModel records the server's view. With follow = latest, a version moved forward by SpaceMan within the same
// template keeps the configured starting version; only vars the configuration names are compared.
func (r *subscriptionResource) toModel(s *client.Subscription, m *subscriptionModel) {
	m.ID = types.StringValue(s.ID)
	m.SpaceID = types.StringValue(s.SpaceID)
	m.Name = types.StringValue(s.Name)
	m.ConnectionID = types.StringValue(s.ConnectionID)
	m.Follow = types.StringValue(s.Follow)
	m.Delivery = types.StringValue(s.Delivery)
	if s.Delivery == "" { // a central from before delivery modes
		m.Delivery = types.StringValue("durable")
	}
	m.WhilePaused = types.StringValue(s.WhilePaused)
	if s.WhilePaused == "" { // a central from before paused-space policies
		m.WhilePaused = types.StringValue("defer")
	}
	m.IngestOwn = types.BoolValue(s.IngestOwn)
	m.IngestOwnScope = types.StringValue(s.IngestOwnScope)
	if s.IngestOwnScope == "" { // a central from before fleet scope
		m.IngestOwnScope = types.StringValue("space")
	}
	m.IncludeConfidential = types.BoolValue(s.IncludeConfidential)
	m.Enabled = types.BoolValue(s.Enabled)
	m.Subject = types.StringValue(s.Subject)
	m.Durable = types.StringValue(s.Durable)
	m.Consumer = types.StringValue(s.Consumer)
	m.Grant = types.StringValue(s.Grant)
	tmplID, verID := "", ""
	if s.Template != nil {
		tmplID, verID = s.Template.TemplateID, s.Template.VersionID
	}
	followed := s.Follow == "latest" && !m.TemplateVersionID.IsNull() && !m.TemplateVersionID.IsUnknown() && strOrEmpty(m.TemplateID) == tmplID && tmplID != ""
	if !followed {
		m.TemplateVersionID = types.StringValue(verID)
	}
	m.TemplateID = types.StringValue(tmplID)
	if s.Custom != nil {
		m.Custom = definitionValue(m.Custom, s.Custom)
	} else {
		m.Custom = types.StringNull()
	}
	vars := s.Vars
	if !m.Vars.IsNull() && !m.Vars.IsUnknown() {
		known := map[string]string{}
		for k := range m.Vars.Elements() {
			if v, ok := s.Vars[k]; ok {
				known[k] = v
			}
		}
		vars = known
	}
	m.Vars = mapValue(vars)
}

func (r *subscriptionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m subscriptionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := client.CreateSubscriptionInput{Name: m.Name.ValueString(), ConnectionID: m.ConnectionID.ValueString(), TemplateVersionID: strOrEmpty(m.TemplateVersionID),
		Follow: strOrEmpty(m.Follow), Vars: stringMap(ctx, m.Vars, &resp.Diagnostics), Start: r.cursor(ctx, m.Start, &resp.Diagnostics),
		Delivery: strOrEmpty(m.Delivery), WhilePaused: strOrEmpty(m.WhilePaused), IngestOwn: m.IngestOwn.ValueBool(),
		IncludeConfidential: m.IncludeConfidential.ValueBool()}
	if m.IngestOwnScope.ValueString() == "fleet" { // the default is left out: a central before 0.1.17 rejects the field
		in.IngestOwnScope = "fleet"
	}
	if c := strOrEmpty(m.Custom); c != "" {
		def, err := parseDefinition(c)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("custom"), "Invalid custom definition", err.Error())
			return
		}
		in.Custom = def
	}
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.c.CreateSubscription(ctx, m.SpaceID.ValueString(), in)
	if err != nil {
		addSubscriptionAPIError(&resp.Diagnostics, "Could not create the subscription", err, in.IngestOwn, in.IngestOwnScope != "", in.IncludeConfidential)
		return
	}
	if !m.Enabled.ValueBool() { // created enabled; disabling is an update
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), s.ID)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("space_id"), s.SpaceID)...)
		if s, err = r.c.UpdateSubscription(ctx, s.SpaceID, s.ID, s.Version, client.UpdateSubscriptionInput{Enabled: false}); err != nil {
			addAPIError(&resp.Diagnostics, "Could not disable the new subscription", err)
			return
		}
	}
	m.TemplateID = types.StringNull()
	r.toModel(s, &m)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *subscriptionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m subscriptionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.c.GetSubscription(ctx, m.SpaceID.ValueString(), m.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	} else if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the subscription", err)
		return
	}
	r.toModel(s, &m)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *subscriptionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior subscriptionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := client.UpdateSubscriptionInput{Name: m.Name.ValueString(), Enabled: m.Enabled.ValueBool(), Follow: strOrEmpty(m.Follow),
		Vars: stringMap(ctx, m.Vars, &resp.Diagnostics), WhilePaused: strOrEmpty(m.WhilePaused)}
	in.IngestOwn = ingestOwnPatch(m.IngestOwn, prior.IngestOwn)
	in.IngestOwnScope = ingestOwnScopePatch(m.IngestOwnScope, prior.IngestOwnScope)
	// The same rule as ingest_own: left out unless it is or was on, so older servers that reject the field keep working.
	in.IncludeConfidential = ingestOwnPatch(m.IncludeConfidential, prior.IncludeConfidential)
	if c := strOrEmpty(m.Custom); c != "" {
		def, err := parseDefinition(c)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("custom"), "Invalid custom definition", err.Error())
			return
		}
		in.Custom = def
	} else if !m.TemplateVersionID.Equal(prior.TemplateVersionID) {
		in.TemplateVersionID = strOrEmpty(m.TemplateVersionID)
	}
	if !m.Start.Equal(prior.Start) {
		in.Start = r.cursor(ctx, m.Start, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	v := getVersion(ctx, req.Private, &resp.Diagnostics)
	if v == 0 {
		cur, err := r.c.GetSubscription(ctx, prior.SpaceID.ValueString(), prior.ID.ValueString())
		if err != nil {
			addAPIError(&resp.Diagnostics, "Could not read the subscription", err)
			return
		}
		v = cur.Version
	}
	s, err := r.c.UpdateSubscription(ctx, prior.SpaceID.ValueString(), prior.ID.ValueString(), v, in)
	if client.IsConflict(err) {
		// Publishing a template in the same apply moves following subscriptions, which bumps their version. That move
		// is the only change tolerated here; any other change since the refresh is a real conflict.
		if cur, gerr := r.c.GetSubscription(ctx, prior.SpaceID.ValueString(), prior.ID.ValueString()); gerr == nil && onlyFollowed(&prior, cur) {
			s, err = r.c.UpdateSubscription(ctx, prior.SpaceID.ValueString(), prior.ID.ValueString(), cur.Version, in)
		}
	}
	if err != nil {
		addSubscriptionAPIError(&resp.Diagnostics, "Could not update the subscription", err, in.IngestOwn != nil, in.IngestOwnScope != nil,
			in.IncludeConfidential != nil)
		return
	}
	m.TemplateID = prior.TemplateID
	r.toModel(s, &m)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// addSubscriptionAPIError reports a failed create or update. A SpaceMan that predates ingest_own rejects the field
// (422 "unexpected property"), so when the request sent it the error says which SpaceMan version is needed.
func addSubscriptionAPIError(d *diag.Diagnostics, summary string, err error, sentIngestOwn, sentScope, sentConfidential bool) {
	if sentConfidential && rejectsField(err, "include_confidential") {
		d.AddError(summary, err.Error()+"\n\nThis SpaceMan has no include_confidential: it "+needsSpaceMan0134+". Upgrade SpaceMan or set include_confidential = false.")
		return
	}
	var forbidden *client.APIError
	if sentConfidential && errors.As(err, &forbidden) && forbidden.Status == http.StatusForbidden && strings.Contains(forbidden.Detail, "confidential") {
		d.AddError(summary, err.Error()+"\n\ninclude_confidential is set by installation administrators only: use an installation administrator's token.")
		return
	}
	if sentScope && rejectsField(err, "ingest_own_scope") {
		d.AddError(summary, err.Error()+"\n\ningest_own_scope needs SpaceMan 0.1.17 or later: SpaceMan rejected it. Upgrade SpaceMan or set ingest_own_scope = \"space\".")
		return
	}
	var ae *client.APIError
	if sentScope && errors.As(err, &ae) && ae.Status == http.StatusForbidden {
		d.AddError(summary, err.Error()+"\n\ningest_own_scope = \"fleet\" needs a fleet-scope grant for the space, which only an installation administrator "+
			"gives (spaceman_event_fleet_scope_grant, with an operator-level token), or the token lacks the permission this operation needs.")
		return
	}
	if sentIngestOwn && rejectsField(err, "ingest_own") {
		d.AddError(summary, err.Error()+"\n\ningest_own needs SpaceMan 0.1.16 or later: SpaceMan rejected it. Upgrade SpaceMan or set ingest_own = false.")
		return
	}
	addAPIError(d, summary, err)
}

// rejectsField reports whether err is a 422 that names field as an unexpected property.
func rejectsField(err error, field string) bool {
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity {
		return false
	}
	for _, f := range ae.Errors {
		if strings.HasSuffix(f.Field, field) && strings.Contains(f.Message, "unexpected property") {
			return true
		}
	}
	return strings.Contains(ae.Detail, field) && strings.Contains(ae.Detail, "unexpected property")
}

// ingestOwnPatch is what an update sends for ingest_own: only when it is on in the plan or was on in the prior state
// (turning it off), so updates keep working on a SpaceMan that predates the field and rejects unknown properties.
func ingestOwnPatch(plan, prior types.Bool) *bool {
	if plan.ValueBool() {
		return plan.ValueBoolPointer()
	}
	if prior.ValueBool() {
		off := false
		return &off
	}
	return nil
}

// ingestOwnScopePatch is what an update sends for ingest_own_scope: fleet when the plan has it, "space" when the prior state
// had fleet and the plan leaves it, and nothing otherwise, so a SpaceMan before 0.1.17 never sees the field.
func ingestOwnScopePatch(plan, prior types.String) *string {
	if plan.ValueString() == "fleet" {
		s := "fleet"
		return &s
	}
	if prior.ValueString() == "fleet" {
		s := "space"
		return &s
	}
	return nil
}

// ValidateConfig refuses ingest_own_scope = "fleet" without ingest_own = true: SpaceMan returns the scope to space when
// ingest_own is off, which would show as a permanent difference.
func (r *subscriptionResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var scope types.String
	var ownB types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("ingest_own_scope"), &scope)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("ingest_own"), &ownB)...)
	if resp.Diagnostics.HasError() || scope.IsNull() || scope.IsUnknown() || scope.ValueString() != "fleet" || ownB.IsUnknown() {
		return
	}
	if !ownB.ValueBool() {
		resp.Diagnostics.AddAttributeError(path.Root("ingest_own_scope"), "ingest_own_scope needs ingest_own",
			"ingest_own_scope = \"fleet\" only applies when ingest_own = true.")
	}
}

// onlyFollowed reports whether cur differs from the refreshed state only by SpaceMan moving a following subscription
// to a newer version of the same template.
func onlyFollowed(prior *subscriptionModel, cur *client.Subscription) bool {
	if cur.Follow != "latest" || prior.Follow.ValueString() != "latest" || cur.Template == nil || cur.Template.TemplateID != prior.TemplateID.ValueString() {
		return false
	}
	if cur.Name != prior.Name.ValueString() || cur.Enabled != prior.Enabled.ValueBool() || cur.ConnectionID != prior.ConnectionID.ValueString() ||
		cur.IncludeConfidential != prior.IncludeConfidential.ValueBool() ||
		cur.Subject != prior.Subject.ValueString() || cur.Custom != nil {
		return false
	}
	for k, v := range prior.Vars.Elements() {
		if sv, ok := v.(types.String); !ok || cur.Vars[k] != sv.ValueString() {
			return false
		}
	}
	return true
}

func (r *subscriptionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m subscriptionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteSubscription(ctx, m.SpaceID.ValueString(), m.ID.ValueString()); err != nil {
		addAPIError(&resp.Diagnostics, "Could not delete the subscription", err)
	}
}

func (r *subscriptionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	p := splitImportID(req.ID, 2, "<space_id>/<subscription_id>", &resp.Diagnostics)
	if p == nil {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("space_id"), p[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), p[1])...)
}
