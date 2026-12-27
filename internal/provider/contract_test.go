package provider

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// The webhook, inquiry, limit and reserved-slot schemas, and the permission catalog, are kept in step with the SpaceMan
// checkout like the Telegram settings (telegram_contract_test.go). What the OpenAPI document does not carry (the limits'
// keys and bounds, the permissions) is read from SpaceMan's source.

// oaField is what a field of a request body says about its values. Sizes and bounds are pinned here, so a changed one
// fails the test also where only SpaceMan checks it.
type oaField struct {
	Type             string `json:"type"`
	Minimum, Maximum *int64
	MaxLength        *int64   `json:"maxLength"`
	MaxItems         *int64   `json:"maxItems"`
	Enum             []string `json:"enum"`
}

// spec is the expected shape of one field, and the provider attribute that carries it ("": none).
type spec struct {
	attr string
	want oaField
}

func n(v int64) *int64 { return &v }

var (
	str  = oaField{Type: "string"}
	flag = oaField{Type: "boolean"}
	num  = oaField{Type: "integer"}
	obj  = oaField{}
)

func maxLen(v int64) oaField       { return oaField{Type: "string", MaxLength: n(v)} }
func maxItems(v int64) oaField     { return oaField{Type: "array", MaxItems: n(v)} }
func choice(v ...string) oaField   { return oaField{Type: "string", Enum: v} }
func between(lo, hi int64) oaField { return oaField{Type: "integer", Minimum: n(lo), Maximum: n(hi)} }

// bodyFields reads the request body of one operation of the checkout's OpenAPI document.
func bodyFields(t *testing.T, root, method, apiPath string) map[string]oaField {
	t.Helper()
	doc := loadOpenAPIDoc(t)
	op, ok := doc.Paths[apiPath][method]
	if !ok {
		skipOrFail(t, "the SpaceMan checkout has no %s %s", method, apiPath)
	}
	name := strings.TrimPrefix(op.RequestBody.Content["application/json"].Schema.Ref, "#/components/schemas/")
	return componentFields(t, root, name)
}

func componentFields(t *testing.T, root, name string) map[string]oaField {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]oaField{}
	for k, raw := range doc.Components.Schemas[name].Properties {
		if k == "$schema" {
			continue
		}
		var f oaField
		// A nullable field's type is a list; none of the compared bodies has one.
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("%s.%s: %v", name, k, err)
		}
		out[k] = f
	}
	if len(out) == 0 {
		t.Fatalf("the schema %q has no properties", name)
	}
	return out
}

func schemaAttrs(r resource.Resource) map[string]schema.Attribute {
	var rs resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &rs)
	return rs.Schema.Attributes
}

// compareBody checks an API body against the expected fields, and that the provider's validators agree with every bound,
// size and choice of the attribute that carries a field.
func compareBody(t *testing.T, what string, got map[string]oaField, want map[string]spec, attrs map[string]schema.Attribute) {
	t.Helper()
	if g, w := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
		t.Errorf("%s: the API's fields are %v, expected %v", what, g, w)
	}
	for name, s := range want {
		g, ok := got[name]
		if !ok {
			continue
		}
		if !reflect.DeepEqual(g, s.want) {
			gj, _ := json.Marshal(g)
			wj, _ := json.Marshal(s.want)
			t.Errorf("%s.%s: the API says %s, expected %s", what, name, gj, wj)
		}
		if s.attr == "" {
			continue
		}
		a, ok := attrs[s.attr]
		if !ok {
			t.Errorf("%s.%s: the provider has no attribute %s", what, name, s.attr)
			continue
		}
		checkValidators(t, what+"."+name, a, g)
	}
}

func checkValidators(t *testing.T, what string, a schema.Attribute, f oaField) {
	t.Helper()
	switch a := a.(type) {
	case schema.StringAttribute:
		for _, v := range f.Enum {
			if !validateString(a.Validators, v) {
				t.Errorf("%s: %q is allowed by the API but refused here", what, v)
			}
		}
		if f.Enum != nil && validateString(a.Validators, "bogus") {
			t.Errorf("%s: accepts values outside the API's choices %v", what, f.Enum)
		}
		// A string with a format of its own (name, signing token) refuses these probes for that reason.
		if f.MaxLength != nil && validateString(a.Validators, strings.Repeat("a", int(*f.MaxLength)+1)) {
			t.Errorf("%s: accepts more than %d characters", what, *f.MaxLength)
		}
	case schema.SetAttribute:
		if f.MaxItems != nil && validSetSize(a.Validators, *f.MaxItems+1) {
			t.Errorf("%s: accepts more than %d entries", what, *f.MaxItems)
		}
	case schema.SetNestedAttribute:
		if f.MaxItems != nil && validSetSize(a.Validators, *f.MaxItems+1) {
			t.Errorf("%s: accepts more than %d entries", what, *f.MaxItems)
		}
	case schema.Int64Attribute:
		if f.Maximum != nil && (!validateInt(a.Validators, *f.Maximum) || validateInt(a.Validators, *f.Maximum+1)) {
			t.Errorf("%s: validators do not match the API's maximum %d", what, *f.Maximum)
		}
		if f.Minimum != nil && validateInt(a.Validators, *f.Minimum-1) {
			t.Errorf("%s: accepts less than %d", what, *f.Minimum)
		}
	}
}

// validSetSize reports whether the size validators accept a set of size addresses.
func validSetSize(vs []validator.Set, size int64) bool {
	l := make([]string, size)
	for i := range l {
		l[i] = "10." + strconv.Itoa(i/65536) + "." + strconv.Itoa(i/256%256) + "." + strconv.Itoa(i%256)
	}
	for _, v := range vs {
		if !strings.Contains(v.Description(context.Background()), "at most") {
			continue
		}
		resp := &validator.SetResponse{}
		v.ValidateSet(context.Background(), validator.SetRequest{Path: path.Root("x"), ConfigValue: setValue(l)}, resp)
		if resp.Diagnostics.HasError() {
			return false
		}
	}
	return true
}

func spacemanRoot(t *testing.T) string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		skipOrFail(t, "no SpaceMan checkout: %v", err)
	}
	return root
}

func TestWebhookSchemasMatchOpenAPI(t *testing.T) {
	root := spacemanRoot(t)
	source := schemaAttrs(newWebhookSourceResource())
	secretSet := map[string]spec{
		"auth_mode":     {"auth_mode", choice("signing", "secret_token")},
		"signing_token": {"signing_token_wo", maxLen(100)},
	}
	create := map[string]spec{
		"name": {"name", maxLen(63)}, "space_id": {"", maxLen(64)}, "gitlab_url": {"gitlab_url", maxLen(500)},
		"enabled": {"enabled", flag}, "allowed_projects": {"allowed_projects", maxItems(200)},
		"allowed_addresses": {"allowed_addresses", maxItems(100)},
	}
	maps.Copy(create, secretSet)
	compareBody(t, "create webhook source", bodyFields(t, root, "post", "/webhook-sources"), create, source)
	update := map[string]spec{}
	for _, k := range []string{"name", "gitlab_url", "enabled", "allowed_projects", "allowed_addresses"} {
		update[k] = create[k]
	}
	compareBody(t, "update webhook source", bodyFields(t, root, "put", "/webhook-sources/{source_id}"), update, source)
	compareBody(t, "change auth mode", bodyFields(t, root, "post", "/webhook-sources/{source_id}/auth-mode"), secretSet, source)
	compareBody(t, "rotate secret", bodyFields(t, root, "post", "/webhook-sources/{source_id}/rotate-secret"), map[string]spec{
		"signing_token": secretSet["signing_token"], "overlap_seconds": {"secret_overlap_seconds", between(0, 604800)},
	}, source)
	compareBody(t, "webhook grant", bodyFields(t, root, "post", "/webhook-sources/{source_id}/grants"), map[string]spec{
		"space_id": {"", maxLen(64)}, "path": {"path", maxLen(500)},
		// 0 is "not pinned", which the provider writes by leaving project_id out.
		"project_id": {"project_id", oaField{Type: "integer", Minimum: n(0)}},
	}, schemaAttrs(newWebhookGrantResource()))
}

func TestInquirySchemasMatchOpenAPI(t *testing.T) {
	root := spacemanRoot(t)
	attrs := schemaAttrs(newInquirySettingsResource())
	levels := choice("project_summary", "documentation", "technical_read_only")
	compareBody(t, "inquiry settings", bodyFields(t, root, "put", "/spaces/{space_id}/inquiry-settings"), map[string]spec{
		"enabled": {"enabled", flag}, "max_level": {"max_level", levels}, "review_mode": {"review_mode", choice("held", "every")},
		"model": {"model", maxLen(200)}, "limits": {"limits", obj}, "repositories": {"repositories", maxItems(20)},
		"extra_text": {"extra_text", str}, "denied_paths": {"denied_paths", maxItems(200)},
		"public_names": {"public_names", maxItems(200)}, "link_hosts": {"link_hosts", maxItems(200)},
	}, attrs)
	limits, repos := attrs["limits"].(schema.SingleNestedAttribute), attrs["repositories"].(schema.SetNestedAttribute)
	wantLimits := map[string]spec{}
	for _, l := range inquiryLimits {
		wantLimits[l.name] = spec{l.name, num}
	}
	compareBody(t, "inquiry limits", componentFields(t, root, "InquiriesLimits"), wantLimits, limits.Attributes)
	compareBody(t, "inquiry repository", componentFields(t, root, "InquiriesRepository"), map[string]spec{
		"repository_id": {"repository_id", str}, "branch": {"branch", str}, "public_label": {"public_label", str},
		"summary_paths": {"summary_paths", oaField{Type: "array"}},
	}, repos.NestedObject.Attributes)
}

func TestSlotReservationMatchesOpenAPI(t *testing.T) {
	root := spacemanRoot(t)
	attrs := schemaAttrs(newSlotReservationResource())
	got := bodyFields(t, root, "put", "/nodes/{node_id}/slots/{space_id}")
	// The API's 0 removes the reservation, which the resource does by being destroyed.
	compareBody(t, "set reservation", got, map[string]spec{"reserved_slots": {"", between(0, maxReservedSlots)}}, attrs)
	a := attrs["reserved_slots"].(schema.Int64Attribute)
	if validateInt(a.Validators, 0) || !validateInt(a.Validators, 1) || !validateInt(a.Validators, maxReservedSlots) ||
		validateInt(a.Validators, maxReservedSlots+1) {
		t.Errorf("reserved_slots must accept 1..%d", maxReservedSlots)
	}
	// What the client reads of the answer exists in it.
	for name, v := range map[string]any{"LimitsNodeSlots": client.NodeSlots{}, "LimitsNodeSlotSpace": client.NodeSlotSpace{}} {
		fields := componentNames(t, root, name)
		rt := reflect.TypeOf(v)
		for i := range rt.NumField() {
			if tag := rt.Field(i).Tag.Get("json"); !slices.Contains(fields, tag) {
				t.Errorf("%s has no field %q", name, tag)
			}
		}
	}
}

func componentNames(t *testing.T, root, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc oaDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return slices.Collect(maps.Keys(doc.Components.Schemas[name].Properties))
}

// parseGo parses one file of the checkout.
func parseGo(t *testing.T, root string, file ...string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(append([]string{root}, file...)...), nil, 0)
	if err != nil {
		skipOrFail(t, "the SpaceMan source: %v", err)
	}
	return f
}

// packageValues are the expressions the package-level constants and variables of f are declared with.
func packageValues(f *ast.File) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range g.Specs {
			if v, ok := s.(*ast.ValueSpec); ok {
				for i, name := range v.Names {
					if i < len(v.Values) {
						out[name.Name] = v.Values[i]
					}
				}
			}
		}
	}
	return out
}

// intValue evaluates a constant integer expression; names are the constants of an imported package.
func intValue(t *testing.T, e ast.Expr, names map[string]ast.Expr) constant.Value {
	t.Helper()
	switch e := e.(type) {
	case *ast.BasicLit:
		return constant.MakeFromLiteral(e.Value, e.Kind, 0)
	case *ast.BinaryExpr:
		x, y := intValue(t, e.X, names), intValue(t, e.Y, names)
		if e.Op == token.SHL {
			s, _ := constant.Uint64Val(y)
			return constant.Shift(x, e.Op, uint(s))
		}
		return constant.BinaryOp(x, e.Op, y)
	case *ast.SelectorExpr:
		if v, ok := names[e.Sel.Name]; ok {
			return intValue(t, v, names)
		}
	}
	t.Fatalf("cannot evaluate %T", e)
	return nil
}

// limitsNotOffered are SpaceMan's limits that spaceman_space_limits has no attribute for. A limit SpaceMan adds fails
// the test until it is offered or listed here.
var limitsNotOffered = []string{
	"max_top_level_tasks", // spaceman_space_queue_policy
	"control_watchdog_minutes", "control_watchdog_nudges", "control_watchdog_restart", "notice_while_working",
	"worker_start_watchdog_minutes", "worker_idle_watchdog_minutes", "usage_limit_switch_back",
	"usage_limit_failure_retry_after_minutes", "event_wait_max_minutes", "event_waits_per_instance", "event_waits_per_space",
}

func TestSpaceLimitsMatchSpaceMan(t *testing.T) {
	root := spacemanRoot(t)
	attrs := schemaAttrs(newSpaceLimitsResource())
	compareBody(t, "space limits", bodyFields(t, root, "put", "/spaces/{space_id}/limits"), map[string]spec{
		"on_lower": {"on_lower", choice("drain", "stop")}, "values": {"", oaField{Type: "object"}},
	}, attrs)

	sizes := packageValues(parseGo(t, root, "internal", "proto", "termsize.go"))
	lit, ok := packageValues(parseGo(t, root, "internal", "config", "validate.go"))["LimitRanges"].(*ast.CompositeLit)
	if !ok {
		t.Fatal("config.LimitRanges is not a literal")
	}
	ranges := map[string][2]int64{}
	for _, el := range lit.Elts {
		kv := el.(*ast.KeyValueExpr)
		var r [2]int64
		for i, e := range kv.Value.(*ast.CompositeLit).Elts {
			r[i], _ = constant.Int64Val(intValue(t, e, sizes))
		}
		ranges[constant.StringVal(constant.MakeFromLiteral(kv.Key.(*ast.BasicLit).Value, token.STRING, 0))] = r
	}

	offered := map[string]bool{}
	for _, l := range spaceLimitAttrs {
		offered[l.key] = true
		if _, ok := ranges[l.key]; !ok {
			t.Errorf("%s: SpaceMan has no such limit", l.key)
		}
	}
	for k := range ranges {
		if !offered[k] && !slices.Contains(limitsNotOffered, k) {
			t.Errorf("%s: a limit of SpaceMan that is neither offered nor listed in limitsNotOffered", k)
		}
	}
	floors := map[string]string{"terminal_cols": "TerminalMinCols", "terminal_rows": "TerminalMinRows"}
	for k, check := range limitChecks {
		r, v := ranges[k], []validator.Int64{check}
		lo := r[0]
		// The terminal sizes take 0 (the node's default) or a size from their floor up.
		if name := floors[k]; name != "" {
			lo, _ = constant.Int64Val(intValue(t, sizes[name], sizes))
			if !validateInt(v, 0) {
				t.Errorf("%s: refuses 0", k)
			}
		}
		if !validateInt(v, lo) || !validateInt(v, r[1]) || validateInt(v, lo-1) && lo-1 != 0 || validateInt(v, r[1]+1) {
			t.Errorf("%s: validator does not match SpaceMan's range %d..%d", k, lo, r[1])
		}
	}
}

// The plan-time check of an API token's grants mirrors SpaceMan's permission catalog.
func TestPermissionCatalogMatchesSpaceMan(t *testing.T) {
	values := packageValues(parseGo(t, spacemanRoot(t), "internal", "authz", "policy.go"))
	names, global := map[string]string{}, map[string]bool{}
	for ident, e := range values {
		call, ok := e.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			continue
		}
		fn, ok := call.Fun.(*ast.Ident)
		if !ok || fn.Name != "perm" && fn.Name != "global" {
			continue
		}
		obj, act := call.Args[0].(*ast.BasicLit), call.Args[1].(*ast.BasicLit)
		names[ident] = strings.Trim(obj.Value, `"`) + ":" + strings.Trim(act.Value, `"`)
		global[names[ident]] = fn.Name == "global"
	}
	want := map[string]permissionInfo{}
	for _, name := range names {
		want[name] = permissionInfo{role: "admin", globalOnly: global[name]}
	}
	roles, ok := values["rolePermissions"].(*ast.CompositeLit)
	if !ok {
		t.Fatal("authz.rolePermissions is not a literal")
	}
	for _, el := range roles.Elts {
		kv := el.(*ast.KeyValueExpr)
		role := strings.ToLower(strings.TrimPrefix(kv.Key.(*ast.Ident).Name, "Role"))
		for _, p := range kv.Value.(*ast.CompositeLit).Elts {
			name := names[p.(*ast.Ident).Name]
			want[name] = permissionInfo{role: role, globalOnly: global[name]}
		}
	}
	if len(want) < 50 {
		t.Fatalf("only %d permissions found in authz", len(want))
	}
	for name, w := range want {
		if got, ok := permissionCatalog[name]; !ok || got != w {
			t.Errorf("%s: %+v here (known %v), %+v in SpaceMan", name, got, ok, w)
		}
	}
	for name := range permissionCatalog {
		if _, ok := want[name]; !ok {
			t.Errorf("%s: SpaceMan has no such permission", name)
		}
	}
}
