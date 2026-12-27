package provider

import (
	"context"
	"errors"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// ---- inquiry settings (SpaceMan ADR-0130) ----

// SpaceMan's defaults (internal/inquiries): what a space nobody has set up holds, and what destroy restores.
func defaultInquirySettings() client.InquirySettings {
	return client.InquirySettings{MaxLevel: "project_summary", ReviewMode: "held",
		Limits: client.InquiryLimits{Running: 1, Unfinished: 10, Held: 5, HeldPerToken: 2, HourlyPerToken: 10, Daily: 30, RunMinutes: 10,
			OpenMinutes: 60, ReviewHours: 72, Reads: 80, ReadBytes: 600 << 10},
		Repositories: []client.InquiryRepository{}, DeniedPaths: []string{}, PublicNames: []string{}, LinkHosts: []string{}}
}

// inquiryLimit is one number of the limits object, with SpaceMan's bounds.
type inquiryLimit struct {
	name     string
	min, max int64 // max 0: unbounded
	desc     string
	get      func(*client.InquiryLimits) *int64
}

var inquiryLimits = []inquiryLimit{
	{"running", 1, 10, "Inquiries running at once.", func(l *client.InquiryLimits) *int64 { return &l.Running }},
	{"unfinished", 1, 100, "Inquiries not yet ended.", func(l *client.InquiryLimits) *int64 { return &l.Unfinished }},
	{"held", 1, 100, "Answers waiting for a review.", func(l *client.InquiryLimits) *int64 { return &l.Held }},
	{"held_per_token", 1, 100, "Answers of one token waiting for a review.", func(l *client.InquiryLimits) *int64 { return &l.HeldPerToken }},
	{"hourly_per_token", 1, 1000, "Inquiries one token may ask per hour.", func(l *client.InquiryLimits) *int64 { return &l.HourlyPerToken }},
	{"daily", 1, 10000, "Inquiries per day.", func(l *client.InquiryLimits) *int64 { return &l.Daily }},
	{"run_minutes", 1, 60, "Minutes one run may take.", func(l *client.InquiryLimits) *int64 { return &l.RunMinutes }},
	{"open_minutes", 1, 1440, "Minutes an inquiry may stay unanswered.", func(l *client.InquiryLimits) *int64 { return &l.OpenMinutes }},
	{"review_hours", 1, 720, "Hours a held answer waits for a review.", func(l *client.InquiryLimits) *int64 { return &l.ReviewHours }},
	{"reads", 1, 1000, "Reads per inquiry.", func(l *client.InquiryLimits) *int64 { return &l.Reads }},
	{"read_bytes", 1, 10 << 20, "Bytes read per inquiry.", func(l *client.InquiryLimits) *int64 { return &l.ReadBytes }},
	{"daily_tokens", 0, 0, "Tokens the space's inquiries may use in 24 hours, applied late. `0`: not set, and inquiries can't be turned on.",
		func(l *client.InquiryLimits) *int64 { return &l.DailyTokens }},
}

func inquiryLimitTypes() map[string]attr.Type {
	out := map[string]attr.Type{}
	for _, l := range inquiryLimits {
		out[l.name] = types.Int64Type
	}
	return out
}

func inquiryLimitsValue(in client.InquiryLimits) types.Object {
	v := map[string]attr.Value{}
	for _, l := range inquiryLimits {
		v[l.name] = types.Int64Value(*l.get(&in))
	}
	return types.ObjectValueMust(inquiryLimitTypes(), v)
}

var inquiryRepositoryType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"repository_id": types.StringType, "branch": types.StringType, "public_label": types.StringType,
	"summary_paths": types.SetType{ElemType: types.StringType}}}

type inquiryRepositoryModel struct {
	RepositoryID types.String `tfsdk:"repository_id"`
	Branch       types.String `tfsdk:"branch"`
	PublicLabel  types.String `tfsdk:"public_label"`
	SummaryPaths types.Set    `tfsdk:"summary_paths"`
}

type inquirySettingsModel struct {
	ID           types.String `tfsdk:"id"`
	SpaceID      types.String `tfsdk:"space_id"`
	Enabled      types.Bool   `tfsdk:"enabled"`
	MaxLevel     types.String `tfsdk:"max_level"`
	ReviewMode   types.String `tfsdk:"review_mode"`
	Model        types.String `tfsdk:"model"`
	Limits       types.Object `tfsdk:"limits"`
	Repositories types.Set    `tfsdk:"repositories"`
	ExtraText    types.String `tfsdk:"extra_text"`
	DeniedPaths  types.Set    `tfsdk:"denied_paths"`
	PublicNames  types.Set    `tfsdk:"public_names"`
	LinkHosts    types.Set    `tfsdk:"link_hosts"`
}

type inquirySettingsResource struct{ base }

func newInquirySettingsResource() resource.Resource { return &inquirySettingsResource{} }

func (r *inquirySettingsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_space_inquiry_settings"
}

var (
	inquiryPublicLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	inquiryLinkHost    = regexp.MustCompile(`^(?i)(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z][a-z0-9-]*$`)
)

func (r *inquirySettingsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	def := defaultInquirySettings()
	emptySet := types.SetValueMust(types.StringType, []attr.Value{})
	stringSetAttr := func(desc string, each ...validator.String) schema.SetAttribute {
		a := schema.SetAttribute{Optional: true, Computed: true, ElementType: types.StringType, MarkdownDescription: desc,
			Default: setdefault.StaticValue(emptySet), Validators: []validator.Set{setvalidator.SizeAtMost(200)}}
		if len(each) > 0 {
			a.Validators = append(a.Validators, setvalidator.ValueStringsAre(each...))
		}
		return a
	}
	text := func(desc, value string, more ...validator.String) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: desc, Validators: more,
			Default: stringdefault.StaticString(value)}
	}
	limits := map[string]schema.Attribute{}
	for _, l := range inquiryLimits {
		d := *l.get(&def.Limits)
		var check validator.Int64 = int64validator.AtLeast(l.min)
		if l.max > 0 {
			check = int64validator.Between(l.min, l.max)
		}
		limits[l.name] = schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(d),
			Validators: []validator.Int64{check}, MarkdownDescription: l.desc}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A space's read-only inquiries (`GET/PUT /spaces/{id}/inquiry-settings`, SpaceMan ADR-0130): whether outside " +
			"callers may ask about the project, and what a model may read to answer. It **" + needsNewerSpaceMan + "**, and the " +
			"provider's token must be an installation administrator's.\n\n" +
			"**Turned on, answers leave the installation**, by default without a person looking at them. Turning on, and widening while " +
			"on, also needs an account that an installation administrator has confirmed in SpaceMan; Terraform does not confirm it. " +
			"Because this opens data to outsiders, Terraform owns all of the settings: an attribute left out is SpaceMan's default, and " +
			"a change in the UI is drift, and creating the resource replaces what was set there. Destroying the resource turns inquiries off and restores the defaults, which ends every " +
			"unfinished inquiry. Narrowing also ends the inquiries that could read what is taken away. Import with the space ID.",
		Attributes: map[string]schema.Attribute{
			"id":       idAttr("The space ID."),
			"space_id": requiredReplace("The space."),
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Whether the space takes inquiries (default `false`). Needs `model`, `limits.daily_tokens` and a confirmed account."},
			"max_level": text("The highest disclosure level: `project_summary` (default), `documentation` or `technical_read_only` (source code).",
				def.MaxLevel, stringvalidator.OneOf("project_summary", "documentation", "technical_read_only")),
			"review_mode": text("`held` (default): a person reviews the answers SpaceMan's scan holds. `every`: all of them.", def.ReviewMode,
				stringvalidator.OneOf("held", "every")),
			"model": text("The Claude model. Needed to turn inquiries on.", "", stringvalidator.LengthAtMost(200)),
			"limits": schema.SingleNestedAttribute{Optional: true, Computed: true, Attributes: limits,
				Default: objectdefault.StaticValue(inquiryLimitsValue(def.Limits)), MarkdownDescription: "Bounds; a number left out is SpaceMan's default."},
			"repositories": schema.SetNestedAttribute{Optional: true, Computed: true,
				Default:             setdefault.StaticValue(types.SetValueMust(inquiryRepositoryType, []attr.Value{})),
				Validators:          []validator.Set{setvalidator.SizeAtMost(20)},
				MarkdownDescription: "The repositories of the space that inquiries may read (default none, at most 20).",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"repository_id": schema.StringAttribute{Required: true, MarkdownDescription: "A repository of the space (`spaceman_space_repository`)."},
					"branch":        schema.StringAttribute{Required: true, MarkdownDescription: "The branch read."},
					"public_label": schema.StringAttribute{Required: true, MarkdownDescription: "The name answers and evidence use instead of the repository's; unique.",
						Validators: []validator.String{stringvalidator.RegexMatches(inquiryPublicLabel, "letters, digits, '.', '_' and '-'")}},
					"summary_paths": schema.SetAttribute{Required: true, ElementType: types.StringType,
						MarkdownDescription: "Files and folders readable at every level (`*` and `?` within a name); `[]` for none."},
				}}},
			"extra_text":   text("What the model is told about the project (at most 8,000 characters). An answer can repeat it.", "", stringvalidator.UTF8LengthAtMost(8000)),
			"denied_paths": stringSetAttr("Paths never readable, besides what SpaceMan always denies, such as keys and `.env` files."),
			"public_names": stringSetAttr("Real names, such as the space's, that don't hold an answer for review."),
			"link_hosts": stringSetAttr("Host names an answer may link to (no scheme, port or path).",
				stringvalidator.RegexMatches(inquiryLinkHost, "must be a host name such as docs.example.com")),
		},
	}
}

// ValidateConfig refuses at plan time what SpaceMan would refuse when turning inquiries on.
func (r *inquirySettingsResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var enabled types.Bool
	var model types.String
	var limits types.Object
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("enabled"), &enabled)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("model"), &model)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("limits"), &limits)...)
	if resp.Diagnostics.HasError() || !enabled.ValueBool() {
		return
	}
	if !model.IsUnknown() && model.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(path.Root("model"), "No model", "Turning inquiries on needs model.")
	}
	if limits.IsUnknown() {
		return
	}
	tokens, _ := limits.Attributes()["daily_tokens"].(types.Int64)
	if !tokens.IsUnknown() && tokens.ValueInt64() <= 0 {
		resp.Diagnostics.AddAttributeError(path.Root("limits"), "No daily token allowance",
			"Turning inquiries on needs limits.daily_tokens above 0.")
	}
}

func (r *inquirySettingsResource) input(ctx context.Context, m *inquirySettingsModel, d *diag.Diagnostics) client.InquirySettings {
	in := client.InquirySettings{Enabled: m.Enabled.ValueBool(), MaxLevel: m.MaxLevel.ValueString(), ReviewMode: m.ReviewMode.ValueString(),
		Model: m.Model.ValueString(), ExtraText: m.ExtraText.ValueString(), DeniedPaths: orEmpty(stringSet(ctx, m.DeniedPaths, d)),
		PublicNames: orEmpty(stringSet(ctx, m.PublicNames, d)), LinkHosts: orEmpty(stringSet(ctx, m.LinkHosts, d)),
		Repositories: []client.InquiryRepository{}}
	for _, l := range inquiryLimits {
		v, _ := m.Limits.Attributes()[l.name].(types.Int64)
		*l.get(&in.Limits) = v.ValueInt64()
	}
	var repos []inquiryRepositoryModel
	d.Append(m.Repositories.ElementsAs(ctx, &repos, false)...)
	for _, p := range repos {
		in.Repositories = append(in.Repositories, client.InquiryRepository{RepositoryID: p.RepositoryID.ValueString(),
			Branch: p.Branch.ValueString(), PublicLabel: p.PublicLabel.ValueString(), SummaryPaths: orEmpty(stringSet(ctx, p.SummaryPaths, d))})
	}
	return in
}

func (r *inquirySettingsResource) toModel(s *client.InquirySettings, m *inquirySettingsModel) {
	m.ID = m.SpaceID
	m.Enabled = types.BoolValue(s.Enabled)
	m.MaxLevel = types.StringValue(s.MaxLevel)
	m.ReviewMode = types.StringValue(s.ReviewMode)
	m.Model = types.StringValue(s.Model)
	m.Limits = inquiryLimitsValue(s.Limits)
	repos := make([]attr.Value, 0, len(s.Repositories))
	for _, p := range s.Repositories {
		repos = append(repos, types.ObjectValueMust(inquiryRepositoryType.AttrTypes, map[string]attr.Value{
			"repository_id": types.StringValue(p.RepositoryID), "branch": types.StringValue(p.Branch),
			"public_label": types.StringValue(p.PublicLabel), "summary_paths": setValue(p.SummaryPaths)}))
	}
	m.Repositories = types.SetValueMust(inquiryRepositoryType, repos)
	m.ExtraText = types.StringValue(s.ExtraText)
	m.DeniedPaths = setValue(s.DeniedPaths)
	m.PublicNames = setValue(s.PublicNames)
	m.LinkHosts = setValue(s.LinkHosts)
}

// addError reports a failed call. A 404 for a space that exists is a SpaceMan without inquiries.
func (r *inquirySettingsResource) addError(ctx context.Context, d *diag.Diagnostics, summary, spaceID string, err error) {
	if client.IsNotFound(err) {
		if _, serr := r.c.GetSpace(ctx, spaceID); serr == nil {
			d.AddError(summary, err.Error()+"\n\nThis SpaceMan has no inquiries: the resource "+needsNewerSpaceMan+". Upgrade SpaceMan.")
			return
		}
	}
	addAPIError(d, summary, err)
}

// save writes the settings at version. A refusal to turn on for lack of a confirmed account says who confirms it: that
// refusal is the one whose detail is the account's current problem.
func (r *inquirySettingsResource) save(ctx context.Context, spaceID string, version int64, in client.InquirySettings, d *diag.Diagnostics) (*client.InquirySettings, bool) {
	s, err := r.c.SetInquirySettings(ctx, spaceID, version, in)
	if err == nil {
		return s, true
	}
	var ae *client.APIError
	if in.Enabled && errors.As(err, &ae) && ae.Code == "precondition_failed" {
		if a, aerr := r.c.GetInquiryAccount(ctx, spaceID); aerr == nil && a.Problem != "" && ae.Detail == a.Problem {
			d.AddError("Inquiries need an account confirmed by an installation administrator", err.Error()+
				"\n\nInquiries can't run in this space now: "+a.Problem+"\n\nAn installation administrator chooses and confirms the account "+
				"in SpaceMan; Terraform does not do it. Apply again afterwards, or set enabled = false.")
			return nil, false
		}
	}
	r.addError(ctx, d, "Could not save the inquiry settings", spaceID, err)
	return nil, false
}

func (r *inquirySettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m inquirySettingsModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := r.input(ctx, &m, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	cur, err := r.c.GetInquirySettings(ctx, m.SpaceID.ValueString())
	if err != nil {
		r.addError(ctx, &resp.Diagnostics, "Could not read the inquiry settings", m.SpaceID.ValueString(), err)
		return
	}
	s, ok := r.save(ctx, m.SpaceID.ValueString(), cur.Version, in, &resp.Diagnostics)
	if !ok {
		return
	}
	r.toModel(s, &m)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *inquirySettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var spaceID types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("space_id"), &spaceID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := spaceID.ValueString()
	// The settings of a space that is gone read as never set, so the space decides.
	if _, err := r.c.GetSpace(ctx, id); client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	s, err := r.c.GetInquirySettings(ctx, id)
	if err != nil {
		r.addError(ctx, &resp.Diagnostics, "Could not read the inquiry settings", id, err)
		return
	}
	m := inquirySettingsModel{SpaceID: spaceID}
	r.toModel(s, &m)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *inquirySettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m inquirySettingsModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := r.input(ctx, &m, &resp.Diagnostics)
	version := getVersion(ctx, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	s, ok := r.save(ctx, m.SpaceID.ValueString(), version, in, &resp.Diagnostics)
	if !ok {
		return
	}
	r.toModel(s, &m)
	setVersion(ctx, resp.Private, s.Version, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *inquirySettingsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var spaceID types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("space_id"), &spaceID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := spaceID.ValueString()
	cur, err := r.c.GetInquirySettings(ctx, id)
	if err != nil {
		if _, serr := r.c.GetSpace(ctx, id); !client.IsNotFound(serr) {
			r.addError(ctx, &resp.Diagnostics, "Could not read the inquiry settings", id, err)
		}
		return
	}
	if cur.Version == 0 {
		return // never set
	}
	r.save(ctx, id, cur.Version, defaultInquirySettings(), &resp.Diagnostics)
}

func (r *inquirySettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("space_id"), req.ID)...)
}
