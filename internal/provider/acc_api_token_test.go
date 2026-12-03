package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// Acceptance tests of spaceman_api_token (SpaceMan ADR-0019, ADR-0116). The provider authenticates as a user's
// API token (the root token cannot issue tokens); the tokens it creates are that user's, issued by the provider's token.

type grantMap = map[string]string

// accUserToken creates a user with userGrants (MFA enrolled), signs in and creates an API token with tokenGrants from the
// browser session, so the token has no parent and may issue tokens. It returns the token's secret.
func accUserToken(t *testing.T, userGrants, tokenGrants []grantMap) string {
	t.Helper()
	email, password := "tf-tok-"+suffix()+"@example.com", "pw-"+randHex(16)
	accAPI(t, http.DefaultClient, acc.token, "", http.MethodPost, "/users", map[string]any{
		"email": email, "display_name": "TF token owner", "password": password, "grants": userGrants}, nil)
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	accAPI(t, hc, "", "", http.MethodPost, "/auth/login", map[string]string{"email": email, "password": password}, &me)
	var enroll struct {
		Secret string `json:"secret"`
	}
	accAPI(t, hc, "", me.CSRF, http.MethodPost, "/auth/mfa/enroll", nil, &enroll)
	var confirmed struct {
		Me struct {
			CSRF string `json:"csrf_token"`
		} `json:"me"`
	}
	accAPI(t, hc, "", me.CSRF, http.MethodPost, "/auth/mfa/enroll/confirm", map[string]string{"code": totpCode(t, enroll.Secret, time.Now())}, &confirmed)
	csrf := me.CSRF
	if confirmed.Me.CSRF != "" {
		csrf = confirmed.Me.CSRF
	}
	var verified struct {
		CSRF string `json:"csrf_token"`
	}
	accAPI(t, hc, "", csrf, http.MethodPost, "/auth/mfa/verify", map[string]string{"code": totpCode(t, enroll.Secret, time.Now().Add(30*time.Second))}, &verified)
	if verified.CSRF != "" {
		csrf = verified.CSRF
	}
	var created struct {
		Secret string `json:"secret"`
	}
	accAPI(t, hc, "", csrf, http.MethodPost, "/tokens", map[string]any{"name": "terraform", "never_expires": true, "grants": tokenGrants}, &created)
	if created.Secret == "" {
		t.Fatal("create-api-token returned no secret")
	}
	return created.Secret
}

// accTokenClient returns a client that authenticates with secret.
func accTokenClient(t *testing.T, secret string) *client.Client {
	t.Helper()
	c, err := client.New(acc.endpoint, secret, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// accTokenID returns the ID of the API token secret authenticates as.
func accTokenID(t *testing.T, secret string) string {
	t.Helper()
	me, err := accTokenClient(t, secret).GetMe(context.Background())
	if err != nil {
		t.Fatalf("GET /auth/me: %v", err)
	}
	if me.SessionID == "" {
		t.Fatal("GET /auth/me returned no token ID")
	}
	return me.SessionID
}

func apiTokenHCL(name, grants, extra string) string {
	return fmt.Sprintf(`
resource "spaceman_api_token" "t" {
  name   = %q
  grants = %s
  %s
}
`, name, grants, extra)
}

const (
	viewerAll   = `[{ role = "viewer", domain = "*" }]`
	operatorAll = `[{ role = "operator", domain = "*" }]`
	cbd         = "lifecycle {\n    create_before_destroy = true\n  }"
)

// checkTokenWorks checks that the state's secret authenticates as the state's token, for the provider's user.
func checkTokenWorks(t *testing.T, userID string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		secret, id := stateAttr(s, "spaceman_api_token.t", "token"), stateAttr(s, "spaceman_api_token.t", "id")
		if !strings.HasPrefix(secret, "spaceman_at_") {
			return fmt.Errorf("token has no spaceman_at_ prefix (length %d)", len(secret))
		}
		if hint := stateAttr(s, "spaceman_api_token.t", "hint"); !strings.HasSuffix(secret, hint) || len(hint) != 4 {
			return fmt.Errorf("hint %q is not the secret's last four characters", hint)
		}
		me, err := accTokenClient(t, secret).GetMe(context.Background())
		if err != nil {
			return fmt.Errorf("the new token does not authenticate: %w", err)
		}
		if me.SessionID != id || me.User == nil || me.User.ID != userID {
			return fmt.Errorf("the token authenticates as %s (user %v), want %s for user %s", me.SessionID, me.User, id, userID)
		}
		return nil
	}
}

// checkSecretRefused checks that SpaceMan refuses a (revoked) secret.
func checkSecretRefused(t *testing.T, secret *string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		_, err := accTokenClient(t, *secret).GetMe(context.Background())
		var ae *client.APIError
		if err == nil || !errors.As(err, &ae) || ae.Status != http.StatusUnauthorized {
			return fmt.Errorf("an old secret still authenticates or fails unexpectedly: %w", err)
		}
		return nil
	}
}

func notEqualAttr(res, key string, old *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		if got := stateAttr(s, res, key); got == *old {
			return fmt.Errorf("%s.%s did not change (%s)", res, key, got)
		}
		return nil
	}
}

// TestAccAPIToken covers create (the secret works, the provider's token is the parent), no drift, rotation with
// create_before_destroy (new token first, old one revoked), a token revoked outside Terraform (created again), an expiry
// change (replaced), import by ID without the secret, and revoke on destroy.
func TestAccAPIToken(t *testing.T) {
	testAccPreCheck(t)
	secret := accUserToken(t, []grantMap{{"role": "admin", "domain": "*"}}, []grantMap{{"role": "admin", "domain": "*"}})
	t.Setenv(EnvToken, secret)
	providerTokenID := accTokenID(t, secret)
	me, err := accTokenClient(t, secret).GetMe(context.Background())
	if err != nil || me.User == nil {
		t.Fatalf("GET /auth/me: %v", err)
	}
	userID := me.User.ID
	name := "tf-svc-" + suffix()
	var id1, id2, id3, id4, sec1, sec2 string
	accCase(t, checkTokenRevoked(t, &id4),
		resource.TestStep{
			Config: apiTokenHCL(name, operatorAll, `rotation = "1"`+"\n  "+cbd),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectSensitiveValue("spaceman_api_token.t", tfjsonpath.New("token")),
				plancheck.ExpectKnownValue("spaceman_api_token.t", tfjsonpath.New("never_expires"), knownvalue.Bool(true)),
			}},
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("spaceman_api_token.t", "name", name),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.#", "1"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.0.role", "operator"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.0.domain", "*"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "never_expires", "true"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "expires_at", ""),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "user_id", userID),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "parent_token_id", providerTokenID),
				resource.TestMatchResourceAttr("spaceman_api_token.t", "id", regexp.MustCompile(`^atk_`)),
				resource.TestCheckResourceAttrSet("spaceman_api_token.t", "created_at"),
				checkTokenWorks(t, userID),
				recordAttr("spaceman_api_token.t", "id", &id1),
				recordAttr("spaceman_api_token.t", "token", &sec1),
			),
		},
		// Read never changes anything: the same configuration plans nothing.
		resource.TestStep{Config: apiTokenHCL(name, operatorAll, `rotation = "1"`+"\n  "+cbd), PlanOnly: true},
		// Rotation replaces it, the new token first; the old one is revoked and its secret refused.
		resource.TestStep{
			Config: apiTokenHCL(name, operatorAll, `rotation = "2"`+"\n  "+cbd),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionCreateBeforeDestroy),
					plancheck.ExpectUnknownValue("spaceman_api_token.t", tfjsonpath.New("token")),
				},
				PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
			Check: resource.ComposeAggregateTestCheckFunc(
				notEqualAttr("spaceman_api_token.t", "id", &id1),
				notEqualAttr("spaceman_api_token.t", "token", &sec1),
				checkTokenWorks(t, userID),
				checkTokenRevoked(t, &id1),
				checkSecretRefused(t, &sec1),
				recordAttr("spaceman_api_token.t", "id", &id2),
				recordAttr("spaceman_api_token.t", "token", &sec2),
			),
		},
		// A token revoked outside Terraform leaves the state at refresh, so the plan creates it again.
		resource.TestStep{
			PreConfig: func() {
				if _, err := accTokenClient(t, secret).RevokeMyAPIToken(context.Background(), id2); err != nil {
					t.Fatalf("revoke: %v", err)
				}
			},
			Config:             apiTokenHCL(name, operatorAll, `rotation = "2"`+"\n  "+cbd),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		resource.TestStep{
			Config: apiTokenHCL(name, operatorAll, `rotation = "2"`+"\n  "+cbd),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionCreate)}},
			Check: resource.ComposeAggregateTestCheckFunc(
				notEqualAttr("spaceman_api_token.t", "id", &id2),
				checkTokenWorks(t, userID),
				checkSecretRefused(t, &sec2),
				recordAttr("spaceman_api_token.t", "id", &id3),
			),
		},
		// A lifetime change replaces it too.
		resource.TestStep{
			Config: apiTokenHCL(name, viewerAll, "rotation = \"2\"\n  expires_in_days = 30\n  "+cbd),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionCreateBeforeDestroy)}},
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("spaceman_api_token.t", "never_expires", "false"),
				resource.TestCheckResourceAttrSet("spaceman_api_token.t", "expires_at"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.0.role", "viewer"),
				checkTokenWorks(t, userID),
				checkTokenRevoked(t, &id3),
				recordAttr("spaceman_api_token.t", "id", &id4),
			),
		},
		// Import by ID adopts the metadata only: no secret.
		resource.TestStep{
			ResourceName: "spaceman_api_token.t", ImportState: true, ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"token", "rotation", "expires_in_days"},
			ImportStateCheck: func(is []*terraform.InstanceState) error {
				if len(is) != 1 {
					return fmt.Errorf("imported %d instances", len(is))
				}
				if v := is[0].Attributes["token"]; v != "" {
					return fmt.Errorf("an import adopted a secret (length %d)", len(v))
				}
				return nil
			},
		},
	)
}

// TestAccAPITokenImport imports a token created outside Terraform: the plan adopts rotation and the configured lifetime
// in place (no replacement), the secret stays empty, and a rotation then issues a secret. Destroy revokes it.
func TestAccAPITokenImport(t *testing.T) {
	testAccPreCheck(t)
	secret := accUserToken(t, []grantMap{{"role": "admin", "domain": "*"}}, []grantMap{{"role": "admin", "domain": "*"}})
	t.Setenv(EnvToken, secret)
	name := "tf-imp-" + suffix()
	created, err := accTokenClient(t, secret).CreateAPIToken(context.Background(), client.CreateAPITokenInput{Name: name,
		Grants: []client.TokenGrant{{Role: "viewer", Domain: "*"}}, ExpiresInDays: 30})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	outside := created.Token.ID
	var rotated string
	cfg := func(rotation string) string {
		return fmt.Sprintf("import {\n  to = spaceman_api_token.t\n  id = %q\n}\n", outside) +
			apiTokenHCL(name, viewerAll, fmt.Sprintf("rotation = %q\n  expires_in_days = 30", rotation))
	}
	accCase(t, checkTokenRevoked(t, &rotated),
		resource.TestStep{
			Config: cfg("1"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionUpdate)},
				PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("spaceman_api_token.t", "id", outside),
				resource.TestCheckNoResourceAttr("spaceman_api_token.t", "token"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "never_expires", "false"),
				resource.TestCheckResourceAttrSet("spaceman_api_token.t", "expires_at"),
			),
		},
		resource.TestStep{
			Config: cfg("2"),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionDestroyBeforeCreate)}},
			Check: resource.ComposeAggregateTestCheckFunc(
				notEqualAttr("spaceman_api_token.t", "id", &outside),
				resource.TestMatchResourceAttr("spaceman_api_token.t", "token", regexp.MustCompile(`^spaceman_at_`)),
				checkTokenRevoked(t, &outside),
				recordAttr("spaceman_api_token.t", "id", &rotated),
			),
		},
	)
}

// TestAccAPITokenRefusals checks the plan-time refusals: the root token, a provider token issued by a token, and a
// grant the provider's user or token does not cover. Nothing is created.
func TestAccAPITokenRefusals(t *testing.T) {
	testAccPreCheck(t)
	name := "tf-ref-" + suffix()
	plan := func(secret, grants, want string) resource.TestStep {
		return resource.TestStep{
			PreConfig:   func() { t.Setenv(EnvToken, secret) },
			Config:      apiTokenHCL(name, grants, ""),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(want),
		}
	}
	adminUser := accUserToken(t, []grantMap{{"role": "admin", "domain": "*"}}, []grantMap{{"role": "viewer", "domain": "*"}})
	viewerUser := accUserToken(t, []grantMap{{"role": "viewer", "domain": "*"}}, []grantMap{{"role": "viewer", "domain": "*"}})
	full := accUserToken(t, []grantMap{{"role": "admin", "domain": "*"}}, []grantMap{{"role": "admin", "domain": "*"}})
	child, err := accTokenClient(t, full).CreateAPIToken(context.Background(), client.CreateAPITokenInput{Name: "child",
		Grants: []client.TokenGrant{{Role: "admin", Domain: "*"}}, NeverExpires: true})
	if err != nil {
		t.Fatalf("create child token: %v", err)
	}
	accSteps(t,
		plan(acc.token, viewerAll, `The root token cannot issue API tokens`),
		plan(child.Secret, viewerAll, `(?s)The provider's token cannot issue API tokens.*was itself issued by token`),
		plan(viewerUser, operatorAll, `(?s)Grant exceeds the provider user's grants.*operator in \*`),
		plan(adminUser, operatorAll, `(?s)Grant exceeds the provider token's grants.*operator in \*`),
		// Covered grants plan cleanly.
		resource.TestStep{PreConfig: func() { t.Setenv(EnvToken, adminUser) }, Config: apiTokenHCL(name, viewerAll, ""),
			PlanOnly: true, ExpectNonEmptyPlan: true},
	)
	all, err := acc.client.ListAllAPITokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range all {
		if tok.Name == name {
			t.Fatalf("a refused plan created token %s", tok.ID)
		}
	}
}

const requesterGrants = `[{
    role        = "operator"
    domain      = "*"
    permissions = ["queue:read_own", "inbox:write", "inbox:read_own"]
  }]`

// TestAccAPITokenPermissions creates a token whose grant is narrowed to permissions (SpaceMan 0.1.23, ADR-0117): the
// requester's set. SpaceMan echoes the list sorted, which must not show as drift; a change of the list replaces the token;
// the token works for what it holds and not for what it does not; and the plan-time check refuses what SpaceMan would.
func TestAccAPITokenPermissions(t *testing.T) {
	testAccPreCheck(t)
	secret := accUserToken(t, []grantMap{{"role": "admin", "domain": "*"}}, []grantMap{{"role": "admin", "domain": "*"}})
	t.Setenv(EnvToken, secret)
	name := "tf-perm-" + suffix()
	var id1 string
	accCase(t, checkTokenRevoked(t, &id1),
		resource.TestStep{
			Config: apiTokenHCL(name, requesterGrants, cbd),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.#", "1"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.0.role", "operator"),
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.0.permissions.#", "3"),
				resource.TestCheckTypeSetElemAttr("spaceman_api_token.t", "grants.0.permissions.*", "inbox:write"),
				resource.TestCheckTypeSetElemAttr("spaceman_api_token.t", "grants.0.permissions.*", "inbox:read_own"),
				resource.TestCheckTypeSetElemAttr("spaceman_api_token.t", "grants.0.permissions.*", "queue:read_own"),
				func(s *terraform.State) error {
					toks, err := accTokenClient(t, secret).ListMyAPITokens(context.Background())
					if err != nil {
						return err
					}
					id := stateAttr(s, "spaceman_api_token.t", "id")
					for _, tok := range toks {
						if tok.ID == id {
							if len(tok.Grants) != 1 || strings.Join(tok.Grants[0].Permissions, ",") != "inbox:read_own,inbox:write,queue:read_own" {
								return fmt.Errorf("SpaceMan stores grants %+v, want the sorted requester's set", tok.Grants)
							}
							return nil
						}
					}
					return fmt.Errorf("token %s not found", id)
				},
				recordAttr("spaceman_api_token.t", "id", &id1),
			),
		},
		// SpaceMan echoes the list sorted and without the whole-role form: the same configuration plans nothing.
		resource.TestStep{Config: apiTokenHCL(name, requesterGrants, cbd), PlanOnly: true},
		// A different order is the same set.
		resource.TestStep{Config: apiTokenHCL(name, strings.Replace(requesterGrants, `"queue:read_own", "inbox:write", "inbox:read_own"`, `"inbox:read_own", "queue:read_own", "inbox:write"`, 1), cbd), PlanOnly: true},
		// Changing the permissions replaces the token.
		resource.TestStep{
			Config: apiTokenHCL(name, `[{ role = "operator", domain = "*", permissions = ["inbox:write", "inbox:read_own"] }]`, cbd),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionCreateBeforeDestroy)},
				PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("spaceman_api_token.t", "grants.0.permissions.#", "2"),
				notEqualAttr("spaceman_api_token.t", "id", &id1),
			),
		},
		// Dropping the list widens to the whole role: also a replacement.
		resource.TestStep{
			Config: apiTokenHCL(name, operatorAll, cbd),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("spaceman_api_token.t", plancheck.ResourceActionCreateBeforeDestroy)}},
			Check: resource.TestCheckNoResourceAttr("spaceman_api_token.t", "grants.0.permissions.#"),
		},
		// The plan-time check refuses what SpaceMan would refuse (422) and what the provider's user lacks.
		resource.TestStep{
			Config:      apiTokenHCL(name, `[{ role = "viewer", domain = "*", permissions = ["inbox:write"] }]`, ""),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`(?s)Invalid permissions in grant.*not\s+held\s+by\s+the\s+role\s+viewer`),
		},
		resource.TestStep{
			Config:      apiTokenHCL(name, `[{ role = "operator", domain = "*", permissions = [] }]`, ""),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`(?s)permissions.*(at least 1|1 and 32)`),
		},
		// Destroy runs with the last configuration, so end on a valid one.
		resource.TestStep{Config: apiTokenHCL(name, operatorAll, cbd), PlanOnly: true},
	)
}

// TestAccAPITokenPermissionsRefused: the provider's user (a viewer) cannot hand out inbox:write, whole or narrowed.
func TestAccAPITokenPermissionsRefused(t *testing.T) {
	testAccPreCheck(t)
	viewerUser := accUserToken(t, []grantMap{{"role": "viewer", "domain": "*"}}, []grantMap{{"role": "viewer", "domain": "*"}})
	t.Setenv(EnvToken, viewerUser)
	name := "tf-permref-" + suffix()
	accSteps(t,
		resource.TestStep{Config: apiTokenHCL(name, requesterGrants, ""), PlanOnly: true,
			ExpectError: regexp.MustCompile(`(?s)Grant exceeds the provider user's grants.*inbox:write`)},
		// The viewer role holds the own-item reads, so those alone are covered.
		resource.TestStep{
			Config:   apiTokenHCL(name, `[{ role = "viewer", domain = "*", permissions = ["inbox:read_own", "queue:read_own"] }]`, ""),
			PlanOnly: true, ExpectNonEmptyPlan: true},
	)
}

// TestAccAPITokenSecretNotLogged runs create, rotation, an out-of-band revocation (a warning diagnostic) and destroy
// with every log at TRACE (Terraform CLI, the provider's tflog sink and Go's log package), then checks that no secret
// the provider handled appears in any log, nor in central's log.
func TestAccAPITokenSecretNotLogged(t *testing.T) {
	testAccPreCheck(t)
	dir := t.TempDir()
	t.Setenv("TF_LOG", "TRACE")
	t.Setenv("TF_ACC_LOG", "TRACE")
	t.Setenv("TF_LOG_PATH_MASK", filepath.Join(dir, "%s.log"))
	secret := accUserToken(t, []grantMap{{"role": "admin", "domain": "*"}}, []grantMap{{"role": "admin", "domain": "*"}})
	t.Setenv(EnvToken, secret)
	name := "tf-log-" + suffix()
	var secrets []string
	var id string
	keep := func(s *terraform.State) error {
		v := stateAttr(s, "spaceman_api_token.t", "token")
		if !strings.HasPrefix(v, "spaceman_at_") {
			return fmt.Errorf("no secret in the state")
		}
		secrets, id = append(secrets, v), stateAttr(s, "spaceman_api_token.t", "id")
		return nil
	}
	accCase(t, nil,
		resource.TestStep{Config: apiTokenHCL(name, viewerAll, `rotation = "1"`), Check: keep},
		resource.TestStep{Config: apiTokenHCL(name, viewerAll, `rotation = "2"`), Check: keep},
		resource.TestStep{
			PreConfig: func() {
				if _, err := accTokenClient(t, secret).RevokeMyAPIToken(context.Background(), id); err != nil {
					t.Fatalf("revoke: %v", err)
				}
			},
			Config: apiTokenHCL(name, viewerAll, `rotation = "2"`), Check: keep,
		},
	)
	if len(secrets) != 3 {
		t.Fatalf("recorded %d secrets, want 3", len(secrets))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	if acc.centralLog != "" {
		files = append(files, acc.centralLog)
	}
	var logged int
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		logged += len(b)
		for i, s := range secrets {
			if strings.Contains(string(b), s) {
				t.Errorf("secret %d (created by the provider) appears in %s", i+1, filepath.Base(f))
			}
		}
		if strings.Contains(string(b), secret) {
			t.Errorf("the provider's own token appears in %s", filepath.Base(f))
		}
	}
	t.Logf("scanned %d bytes of logs in %d files", logged, len(files))
	if !strings.Contains(strings.Join(readAll(t, files), ""), "spaceman_api_token") {
		t.Fatalf("the trace logs (%d bytes in %d files) do not mention the resource: logging was not enabled", logged, len(files))
	}
}

func readAll(t *testing.T, files []string) []string {
	t.Helper()
	out := make([]string, 0, len(files))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}
