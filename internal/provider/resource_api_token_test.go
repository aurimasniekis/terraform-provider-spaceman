package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

func TestAPITokenReplaces(t *testing.T) {
	days := types.Int64Value
	none := types.Int64Null()
	g := func(role string) types.Set { return tokenGrantsValue([]client.TokenGrant{{Role: role, Domain: "*"}}) }
	model := func(name, role, rotation string, d types.Int64, never bool, secret string) *apiTokenModel {
		m := &apiTokenModel{Name: types.StringValue(name), Grants: g(role), Rotation: types.StringNull(), ExpiresInDays: d,
			NeverExpires: types.BoolValue(never), Token: types.StringNull()}
		if rotation != "" {
			m.Rotation = types.StringValue(rotation)
		}
		if secret != "" {
			m.Token = types.StringValue(secret)
		}
		return m
	}
	const s = "spaceman_at_x"
	cases := []struct {
		name        string
		plan, prior *apiTokenModel
		want        string
	}{
		{"unchanged never", model("a", "viewer", "1", none, true, ""), model("a", "viewer", "1", none, true, s), ""},
		{"unchanged days", model("a", "viewer", "", days(30), false, ""), model("a", "viewer", "", days(30), false, s), ""},
		{"name", model("b", "viewer", "1", none, true, ""), model("a", "viewer", "1", none, true, s), "name"},
		{"grants", model("a", "operator", "1", none, true, ""), model("a", "viewer", "1", none, true, s), "grants"},
		{"rotation", model("a", "viewer", "2", none, true, ""), model("a", "viewer", "1", none, true, s), "rotation"},
		{"rotation added", model("a", "viewer", "1", none, true, ""), model("a", "viewer", "", none, true, s), "rotation"},
		{"rotation removed", model("a", "viewer", "", none, true, ""), model("a", "viewer", "1", none, true, s), "rotation"},
		{"days changed", model("a", "viewer", "", days(60), false, ""), model("a", "viewer", "", days(30), false, s), "expires_in_days"},
		{"to never", model("a", "viewer", "", none, true, ""), model("a", "viewer", "", days(30), false, s), "expires_in_days"},
		{"to expiring", model("a", "viewer", "", days(30), false, ""), model("a", "viewer", "", none, true, s), "expires_in_days"},
		{"unknown days", model("a", "viewer", "", types.Int64Unknown(), false, ""), model("a", "viewer", "", days(30), false, s), "expires_in_days"},
		// An imported token (no secret) adopts rotation and its configured lifetime.
		{"import adopts rotation", model("a", "viewer", "1", none, true, ""), model("a", "viewer", "", none, true, ""), ""},
		{"import adopts days", model("a", "viewer", "", days(30), false, ""), model("a", "viewer", "", none, false, ""), ""},
		{"import never vs expiring", model("a", "viewer", "", none, true, ""), model("a", "viewer", "", none, false, ""), "expires_in_days"},
		{"import then rotation", model("a", "viewer", "2", none, true, ""), model("a", "viewer", "1", none, true, ""), "rotation"},
	}
	for _, c := range cases {
		if got := apiTokenReplaces(c.plan, c.prior); got != c.want {
			t.Errorf("%s: replaces = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestGrantCovered(t *testing.T) {
	held := []client.TokenGrant{{Role: "operator", Domain: "spc_a"}, {Role: "viewer", Domain: "*"}}
	for _, c := range []struct {
		role, domain string
		want         bool
	}{
		{"viewer", "spc_b", true}, {"viewer", "*", true}, {"operator", "spc_a", true}, {"viewer", "spc_a", true},
		{"operator", "spc_b", false}, {"operator", "*", false}, {"admin", "spc_a", false}, {"owner", "spc_a", false},
	} {
		if got := tokenGrantCovered(held, tokenGrant{TokenGrant: client.TokenGrant{Role: c.role, Domain: c.domain}}); got != c.want {
			t.Errorf("%s in %s: covered = %v, want %v", c.role, c.domain, got, c.want)
		}
	}
}

// fakeTokens is a small SpaceMan for /auth/me and the token operations.
type fakeTokens struct {
	mu         sync.Mutex
	root       bool
	userGrants []client.TokenGrant
	sessionID  string
	tokens     []*client.APIToken
	secret     string // the secret POST /tokens returns
	failAll    int    // every request but GET /auth/me fails with this status (echoing the secret in its detail)
	noID       bool   // POST /tokens answers without a token ID
}

func (f *fakeTokens) start(t *testing.T) *apiTokenResource {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		reply := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		p := r.URL.Path
		if f.failAll != 0 && !strings.HasSuffix(p, "/auth/me") {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(f.failAll)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": f.failAll, "code": "internal", "detail": "boom"})
			return
		}
		switch {
		case strings.HasSuffix(p, "/auth/me"):
			me := map[string]any{"root": f.root, "method": "api_token", "session_id": f.sessionID}
			if !f.root {
				gs := make([]map[string]string, 0, len(f.userGrants))
				for _, g := range f.userGrants {
					gs = append(gs, map[string]string{"role": g.Role, "domain": g.Domain})
				}
				me["user"] = map[string]any{"id": "usr_1", "grants": gs}
			}
			reply(200, me)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/tokens"):
			var in client.CreateAPITokenInput
			_ = json.NewDecoder(r.Body).Decode(&in)
			tok := &client.APIToken{ID: "atk_new", Name: in.Name, UserID: "usr_1", Grants: in.Grants, Hint: f.secret[len(f.secret)-4:],
				NeverExpires: in.NeverExpires, ParentTokenID: f.sessionID}
			if f.noID {
				tok.ID = ""
			} else {
				f.tokens = append(f.tokens, tok)
			}
			reply(201, map[string]any{"token": tok, "secret": f.secret})
		case r.Method == http.MethodGet && (strings.HasSuffix(p, "/tokens")):
			reply(200, map[string]any{"items": f.tokens})
		case r.Method == http.MethodDelete:
			reply(200, map[string]any{})
		default:
			reply(404, map[string]any{"status": 404, "code": "not_found"})
		}
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(srv.URL, "spaceman_at_provider", client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return &apiTokenResource{base{c: c}}
}

func apiTokenPlan(t *testing.T, r *apiTokenResource, role string) (tfsdk.Plan, apiTokenModel) {
	t.Helper()
	ctx := context.Background()
	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	m := apiTokenModel{ID: types.StringUnknown(), Name: types.StringValue("svc"), Grants: tokenGrantsValue([]client.TokenGrant{{Role: role, Domain: "*"}}),
		ExpiresInDays: types.Int64Null(), NeverExpires: types.BoolValue(true), Rotation: types.StringValue("1"), Token: types.StringUnknown(),
		Hint: types.StringUnknown(), UserID: types.StringUnknown(), ParentTokenID: types.StringUnknown(), CreatedAt: types.StringUnknown(),
		ExpiresAt: types.StringUnknown()}
	plan := tfsdk.Plan{Schema: sr.Schema}
	if d := plan.Set(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	return plan, m
}

func diagText(d diagnostics) string {
	var b strings.Builder
	for _, x := range d {
		b.WriteString(x.Summary() + "\n" + x.Detail() + "\n")
	}
	return b.String()
}

// The secret is set by Create only, kept as it is by Read, and never appears in a diagnostic or a log line, on the happy
// path or on any error path.
func TestAPITokenSecretOnlyInState(t *testing.T) {
	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &logs)
	secret := "spaceman_at_" + randHex(20)
	f := &fakeTokens{userGrants: []client.TokenGrant{{Role: "admin", Domain: "*"}}, sessionID: "atk_provider", secret: secret}
	r := f.start(t)
	var all diagnostics

	plan, _ := apiTokenPlan(t, r, "viewer")
	cresp := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, &cresp)
	all.Append(cresp.Diagnostics...)
	if cresp.Diagnostics.HasError() {
		t.Fatal(cresp.Diagnostics)
	}
	var got apiTokenModel
	cresp.State.Get(ctx, &got)
	if got.Token.ValueString() != secret || got.ID.ValueString() != "atk_new" || got.ParentTokenID.ValueString() != "atk_provider" {
		t.Fatalf("after create: id %s parent %s, token set = %v", got.ID, got.ParentTokenID, got.Token.ValueString() == secret)
	}

	// Read of an active token keeps the secret; the API never returns it.
	rresp := resource.ReadResponse{State: cresp.State}
	r.Read(ctx, resource.ReadRequest{State: cresp.State}, &rresp)
	all.Append(rresp.Diagnostics...)
	rresp.State.Get(ctx, &got)
	if rresp.Diagnostics.HasError() || got.Token.ValueString() != secret {
		t.Fatalf("read changed the secret or failed: %v", rresp.Diagnostics)
	}

	// Revoked outside Terraform: removed from the state with a warning.
	f.mu.Lock()
	revokedAt := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	f.tokens[0].RevokedAt = &revokedAt
	f.mu.Unlock()
	rresp = resource.ReadResponse{State: cresp.State}
	r.Read(ctx, resource.ReadRequest{State: cresp.State}, &rresp)
	all.Append(rresp.Diagnostics...)
	if !rresp.State.Raw.IsNull() || rresp.Diagnostics.WarningsCount() != 1 {
		t.Fatalf("a revoked token must leave the state with one warning: null=%v %v", rresp.State.Raw.IsNull(), rresp.Diagnostics)
	}

	// Errors: SpaceMan failing every call, and a create answer without an ID.
	f.mu.Lock()
	f.failAll = 500
	f.mu.Unlock()
	rresp = resource.ReadResponse{State: cresp.State}
	r.Read(ctx, resource.ReadRequest{State: cresp.State}, &rresp)
	all.Append(rresp.Diagnostics...)
	dresp := resource.DeleteResponse{}
	r.Delete(ctx, resource.DeleteRequest{State: cresp.State}, &dresp)
	all.Append(dresp.Diagnostics...)
	if !rresp.Diagnostics.HasError() || !dresp.Diagnostics.HasError() {
		t.Fatalf("errors were not reported: read %v delete %v", rresp.Diagnostics, dresp.Diagnostics)
	}
	f.mu.Lock()
	f.failAll, f.noID = 0, true
	f.mu.Unlock()
	cresp = resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, &cresp)
	all.Append(cresp.Diagnostics...)
	if !cresp.Diagnostics.HasError() || !cresp.State.Raw.IsNull() {
		t.Fatalf("an answer without an ID must fail and store nothing: %v", cresp.Diagnostics)
	}

	if strings.Contains(diagText(all), secret) || strings.Contains(diagText(all), secret[len("spaceman_at_"):]) {
		t.Errorf("a diagnostic contains the secret")
	}
	if strings.Contains(logs.String(), secret[len("spaceman_at_"):]) {
		t.Errorf("a log line contains the secret")
	}
}

func TestAPITokenCheckIssuable(t *testing.T) {
	admin := []client.TokenGrant{{Role: "admin", Domain: "*"}}
	viewer := []client.TokenGrant{{Role: "viewer", Domain: "*"}}
	for _, c := range []struct {
		name       string
		root       bool
		user, tok  []client.TokenGrant
		parent     string
		role, want string
	}{
		{"root", true, nil, nil, "", "viewer", "The root token cannot issue API tokens"},
		{"issued by a token", false, admin, admin, "atk_parent", "viewer", "was itself issued by token atk_parent"},
		{"exceeds the user", false, viewer, viewer, "", "operator", "Grant exceeds the provider user's grants"},
		{"exceeds the token", false, admin, viewer, "", "operator", "Grant exceeds the provider token's grants"},
		{"covered", false, admin, viewer, "", "viewer", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeTokens{root: c.root, userGrants: c.user, sessionID: "atk_provider"}
			if !c.root {
				f.tokens = []*client.APIToken{{ID: "atk_provider", Grants: c.tok, ParentTokenID: c.parent}}
			}
			r := f.start(t)
			_, m := apiTokenPlan(t, r, c.role)
			var d diagnostics
			r.checkIssuable(context.Background(), &m, &d)
			if c.want == "" {
				if d.HasError() {
					t.Fatalf("unexpected refusal: %v", d)
				}
				return
			}
			if !d.HasError() || !strings.Contains(diagText(d), c.want) {
				t.Fatalf("diagnostics %q, want %q", diagText(d), c.want)
			}
		})
	}
}

func TestAPITokenCheckIssuableSkipsUnknown(t *testing.T) {
	f := &fakeTokens{userGrants: []client.TokenGrant{{Role: "viewer", Domain: "*"}}, sessionID: "atk_provider",
		tokens: []*client.APIToken{{ID: "atk_provider", Grants: []client.TokenGrant{{Role: "viewer", Domain: "*"}}}}}
	r := f.start(t)
	objWith := func(role, domain types.String, perms types.Set) attr.Value {
		return types.ObjectValueMust(tokenGrantType.AttrTypes, map[string]attr.Value{"role": role, "domain": domain, "permissions": perms})
	}
	obj := func(role, domain types.String) attr.Value {
		return objWith(role, domain, types.SetNull(types.StringType))
	}
	unknown := types.StringUnknown()
	for name, elems := range map[string][]attr.Value{
		"unknown domain": {obj(types.StringValue("operator"), unknown)},
		"unknown role":   {obj(unknown, types.StringValue("spc_new"))},
		"both unknown":   {obj(unknown, unknown)},
		// Permissions unknown until apply: the whole set, or one element of a known set.
		"unknown permissions": {objWith(types.StringValue("operator"), types.StringValue("*"), types.SetUnknown(types.StringType))},
		"unknown permission element": {objWith(types.StringValue("operator"), types.StringValue("*"),
			types.SetValueMust(types.StringType, []attr.Value{unknown}))},
	} {
		_, m := apiTokenPlan(t, r, "viewer")
		m.Grants = types.SetValueMust(tokenGrantType, elems)
		var d diagnostics
		r.checkIssuable(context.Background(), &m, &d)
		if d.HasError() {
			t.Errorf("%s: unknown element refused: %s", name, diagText(d))
		}
	}
	// A known element beside an unknown one is still checked.
	_, m := apiTokenPlan(t, r, "viewer")
	m.Grants = types.SetValueMust(tokenGrantType, []attr.Value{obj(types.StringValue("operator"), types.StringValue("*")), obj(unknown, unknown)})
	var d diagnostics
	r.checkIssuable(context.Background(), &m, &d)
	if !strings.Contains(diagText(d), "Grant exceeds the provider user's grants") {
		t.Errorf("known grant not checked: %s", diagText(d))
	}
}

func TestAPITokenRefusesOwnToken(t *testing.T) {
	ctx := context.Background()
	f := &fakeTokens{userGrants: []client.TokenGrant{{Role: "admin", Domain: "*"}}, sessionID: "atk_provider",
		tokens: []*client.APIToken{{ID: "atk_provider", Name: "own", UserID: "usr_1", NeverExpires: true}}}
	r := f.start(t)
	const want = "Cannot manage the provider's own API token"

	var isr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &isr)
	newImp := func() resource.ImportStateResponse {
		return resource.ImportStateResponse{State: tfsdk.State{Schema: isr.Schema, Raw: tftypes.NewValue(isr.Schema.Type().TerraformType(ctx), nil)}}
	}
	iresp := newImp()
	r.ImportState(ctx, resource.ImportStateRequest{ID: "atk_provider"}, &iresp)
	if !strings.Contains(diagText(iresp.Diagnostics), want) {
		t.Errorf("import: %s", diagText(iresp.Diagnostics))
	}

	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	st := tfsdk.State{Schema: sr.Schema}
	st.Set(ctx, &apiTokenModel{ID: types.StringValue("atk_provider"), Name: types.StringValue("own"), Grants: tokenGrantsValue(nil),
		Rotation: types.StringNull(), ExpiresInDays: types.Int64Null(), NeverExpires: types.BoolValue(true), Token: types.StringNull(),
		Hint: types.StringValue(""), UserID: types.StringValue("usr_1"), ParentTokenID: types.StringValue(""),
		CreatedAt: types.StringValue(""), ExpiresAt: types.StringValue("")})
	rresp := resource.ReadResponse{State: st}
	r.Read(ctx, resource.ReadRequest{State: st}, &rresp)
	if !strings.Contains(diagText(rresp.Diagnostics), want) {
		t.Errorf("read: %s", diagText(rresp.Diagnostics))
	}

	dresp := resource.DeleteResponse{State: st}
	r.Delete(ctx, resource.DeleteRequest{State: st}, &dresp)
	if !strings.Contains(diagText(dresp.Diagnostics), want) {
		t.Errorf("delete: %s", diagText(dresp.Diagnostics))
	}

	// Another token imports fine.
	iresp = newImp()
	r.ImportState(ctx, resource.ImportStateRequest{ID: "atk_other"}, &iresp)
	if iresp.Diagnostics.HasError() {
		t.Errorf("other token refused: %s", diagText(iresp.Diagnostics))
	}
}

func TestAPITokenGrantsValueNormalizes(t *testing.T) {
	ctx := context.Background()
	// SpaceMan echoes a whole-role grant without permissions and a scoped one sorted: both compare equal to the plan.
	got := tokenGrantsValue([]client.TokenGrant{{Role: "operator", Domain: "*", Permissions: []string{"inbox:read_own", "inbox:write"}}, {Role: "viewer", Domain: "spc_a"}})
	var ms []tokenGrantModel
	if d := got.ElementsAs(ctx, &ms, false); d.HasError() {
		t.Fatal(d)
	}
	nulls := 0
	for _, m := range ms {
		if m.Permissions.IsNull() {
			nulls++
		}
	}
	if len(ms) != 2 || nulls != 1 {
		t.Fatalf("grants %v: want one whole-role grant (null permissions) and one scoped", got)
	}
	// The planned value is a set, so its order does not matter, and it is read back sorted.
	planned := readTokenGrants(ctx, got, &diagnostics{})
	for _, g := range planned {
		if g.Role == "operator" && strings.Join(g.Permissions, ",") != "inbox:read_own,inbox:write" {
			t.Errorf("permissions %v", g.Permissions)
		}
	}
	a := tokenGrantsValue([]client.TokenGrant{{Role: "operator", Domain: "*", Permissions: []string{"inbox:write", "inbox:read_own"}}})
	b := tokenGrantsValue([]client.TokenGrant{{Role: "operator", Domain: "*", Permissions: []string{"inbox:read_own", "inbox:write"}}})
	if !a.Equal(b) {
		t.Errorf("sets differ by order: %v vs %v", a, b)
	}
}

func TestTokenGrantCoveredScoped(t *testing.T) {
	g := func(role, domain string, perms ...string) client.TokenGrant {
		return client.TokenGrant{Role: role, Domain: domain, Permissions: perms}
	}
	want := func(role, domain string, perms ...string) tokenGrant {
		return tokenGrant{TokenGrant: g(role, domain, perms...)}
	}
	requester := []string{"inbox:write", "inbox:read_own", "queue:read_own"}
	cases := []struct {
		name string
		held []client.TokenGrant
		want tokenGrant
		ok   bool
	}{
		{"operator * covers the requester's set", []client.TokenGrant{g("operator", "*")}, want("operator", "*", requester...), true},
		{"admin covers it", []client.TokenGrant{g("admin", "*")}, want("operator", "*", requester...), true},
		{"operator in a space does not cover *", []client.TokenGrant{g("operator", "spc_a")}, want("operator", "*", requester...), false},
		{"operator in a space covers that space", []client.TokenGrant{g("operator", "spc_a")}, want("operator", "spc_a", requester...), true},
		{"viewer lacks inbox:write", []client.TokenGrant{g("viewer", "*")}, want("operator", "*", requester...), false},
		{"viewer holds the own reads", []client.TokenGrant{g("viewer", "*")}, want("viewer", "*", "inbox:read_own", "queue:read_own"), true},
		{"a narrowed holder covers the same list", []client.TokenGrant{g("operator", "*", requester...)}, want("operator", "*", requester...), true},
		{"a narrowed holder lacking one does not", []client.TokenGrant{g("operator", "*", "inbox:write")}, want("operator", "*", requester...), false},
		{"two narrowed holders together hold both", []client.TokenGrant{g("operator", "*", "inbox:write"), g("viewer", "*", "inbox:read_own", "queue:read_own")}, want("operator", "*", requester...), true},
		{"a narrowed holder never covers a whole role", []client.TokenGrant{g("operator", "*", requester...)}, want("viewer", "*"), false},
		{"unknown names are left to SpaceMan", []client.TokenGrant{g("viewer", "*")}, want("operator", "*", "future:thing"), true},
	}
	for _, c := range cases {
		if got := tokenGrantCovered(c.held, c.want); got != c.ok {
			t.Errorf("%s: covered = %v, want %v", c.name, got, c.ok)
		}
	}
}

func TestScopeProblem(t *testing.T) {
	for _, c := range []struct {
		g    tokenGrant
		want string
	}{
		{tokenGrant{TokenGrant: client.TokenGrant{Role: "operator", Domain: "*", Permissions: []string{"inbox:write", "inbox:read_own", "queue:read_own"}}}, ""},
		{tokenGrant{TokenGrant: client.TokenGrant{Role: "viewer", Domain: "*", Permissions: []string{"inbox:write"}}}, "not held by the role viewer"},
		{tokenGrant{TokenGrant: client.TokenGrant{Role: "admin", Domain: "spc_a", Permissions: []string{"user:write"}}}, "only effective in the domain"},
		{tokenGrant{TokenGrant: client.TokenGrant{Role: "viewer", Domain: "*", Permissions: []string{"nope:nope"}}}, ""},
	} {
		if got := scopeProblem(c.g); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.g, got, c.want)
		}
	}
}

// A scoped grant is checked at plan time against the provider user's and token's grants, as SpaceMan 0.1.23 does.
func TestAPITokenCheckIssuableScoped(t *testing.T) {
	ctx := context.Background()
	operator := []client.TokenGrant{{Role: "operator", Domain: "*"}}
	viewer := []client.TokenGrant{{Role: "viewer", Domain: "*"}}
	scoped := []client.TokenGrant{{Role: "operator", Domain: "*", Permissions: []string{"inbox:write", "inbox:read_own", "queue:read_own"}}}
	for _, c := range []struct {
		name      string
		user, tok []client.TokenGrant
		grants    []client.TokenGrant
		want      string
	}{
		{"covered by user and token", operator, operator, scoped, ""},
		{"user lacks inbox:write", viewer, operator, scoped, "Grant exceeds the provider user's grants"},
		{"token lacks inbox:write", operator, viewer, scoped, "Grant exceeds the provider token's grants"},
		{"token is itself scoped, narrower", operator, []client.TokenGrant{{Role: "operator", Domain: "*", Permissions: []string{"inbox:write"}}}, scoped, "Grant exceeds the provider token's grants"},
		{"role cannot hold the permission", operator, operator, []client.TokenGrant{{Role: "viewer", Domain: "*", Permissions: []string{"inbox:write"}}}, "Invalid permissions in grant"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeTokens{userGrants: c.user, sessionID: "atk_provider", tokens: []*client.APIToken{{ID: "atk_provider", Grants: c.tok}}}
			r := f.start(t)
			_, m := apiTokenPlan(t, r, "viewer")
			m.Grants = tokenGrantsValue(c.grants)
			var d diagnostics
			r.checkIssuable(ctx, &m, &d)
			if c.want == "" {
				if d.HasError() {
					t.Fatalf("unexpected refusal: %s", diagText(d))
				}
				return
			}
			if !strings.Contains(diagText(d), c.want) {
				t.Fatalf("diagnostics %q, want %q", diagText(d), c.want)
			}
		})
	}
}

func TestAPITokenReplacesOnPermissions(t *testing.T) {
	m := func(perms ...string) *apiTokenModel {
		return &apiTokenModel{Name: types.StringValue("a"), Rotation: types.StringNull(), ExpiresInDays: types.Int64Null(), NeverExpires: types.BoolValue(true),
			Token: types.StringValue("spaceman_at_x"), Grants: tokenGrantsValue([]client.TokenGrant{{Role: "operator", Domain: "*", Permissions: perms}})}
	}
	if got := apiTokenReplaces(m("inbox:write", "inbox:read_own"), m("inbox:read_own", "inbox:write")); got != "" {
		t.Errorf("same permissions in another order replace: %q", got)
	}
	if got := apiTokenReplaces(m("inbox:write"), m("inbox:write", "inbox:read_own")); got != "grants" {
		t.Errorf("changed permissions: replaces = %q, want grants", got)
	}
	if got := apiTokenReplaces(m("inbox:write"), m()); got != "grants" {
		t.Errorf("narrowing a whole role: replaces = %q, want grants", got)
	}
}
