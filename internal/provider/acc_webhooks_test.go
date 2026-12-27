package provider

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/aurimasniekis/terraform-provider-spaceman/internal/client"
)

// requireAPI skips the test when the SpaceMan under test predates the API that probe reads.
func requireAPI(t *testing.T, what string, probe func(context.Context) error) {
	t.Helper()
	testAccPreCheck(t)
	if err := probe(context.Background()); client.IsNotFound(err) {
		t.Skipf("this SpaceMan has no %s", what)
	} else if err != nil {
		t.Fatal(err)
	}
}

func webhookHCL(space, name, extra, grantPath string) string {
	hcl := space + fmt.Sprintf(`
resource "spaceman_webhook_source" "w" {
  name       = %q
  gitlab_url = "https://gitlab.example.com"
%s
}
`, name, extra)
	if grantPath != "" {
		hcl += fmt.Sprintf(`
resource "spaceman_webhook_grant" "g" {
  source_id = spaceman_webhook_source.w.id
  space_id  = spaceman_space.s.id
  path      = %q
}
`, grantPath)
	}
	return hcl
}

// subscriptionHCL is a subscription of the webhook source, on its own events.
func subscriptionHCL(extra string) string {
	return fmt.Sprintf(`
resource "spaceman_event_subscription" "c" {
  space_id      = spaceman_space.s.id
  name          = "confidential"
  connection_id = spaceman_webhook_source.w.id
  depends_on    = [spaceman_webhook_grant.g]
  custom = jsonencode({
    subject   = "evt.gitlab.${spaceman_webhook_source.w.source_key}.webhook.>"
    title     = "GitLab"
    body      = "b"
    variables = []
    filters   = []
  })
  %s
}
`, extra)
}

// TestAccWebhookSource covers the source and its grant: the generated secret, stable plans, an update that keeps the
// secret, both kinds of rotation, import and destroy. The harness's central has a plain http address, so secret_token
// mode is refused.
func TestAccWebhookSource(t *testing.T) {
	requireAPI(t, "webhook sources", func(ctx context.Context) error { _, err := acc.client.ListWebhookSources(ctx); return err })
	sfx := suffix()
	name := "tf-gl-" + sfx
	space := spaceHCL("tf-gl-"+sfx, "Webhooks", "receive", acc.nodeA.ID)
	token := "whsec_" + base64.StdEncoding.EncodeToString([]byte(randHex(16)))
	lists := "  allowed_projects  = [\"platform/\"]\n  allowed_addresses = [\"192.0.2.0/24\"]\n"
	given := lists + fmt.Sprintf("  signing_token_wo         = %q\n  signing_token_wo_version = 2\n", token)
	var first, second string
	secretOf := func(s *terraform.State) string { return stateAttr(s, "spaceman_webhook_source.w", "secret") }
	accSteps(t,
		resource.TestStep{Config: webhookHCL(space, name, "  auth_mode = \"secret_token\"", ""), ExpectError: regexp.MustCompile(`https\s+public\s+address`)},
		resource.TestStep{Config: webhookHCL(space, name, lists, "platform/payments/"), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("spaceman_webhook_source.w", "auth_mode", "signing"),
			resource.TestCheckResourceAttr("spaceman_webhook_source.w", "enabled", "true"),
			resource.TestCheckResourceAttrSet("spaceman_webhook_source.w", "hook_id"),
			resource.TestCheckResourceAttrSet("spaceman_webhook_grant.g", "created_at"),
			func(s *terraform.State) error {
				if first = secretOf(s); !strings.HasPrefix(first, "whsec_") {
					return fmt.Errorf("no generated signing token in the state (length %d)", len(first))
				}
				return nil
			},
		)},
		resource.TestStep{Config: webhookHCL(space, name, lists, "platform/payments/"), PlanOnly: true},
		resource.TestStep{ResourceName: "spaceman_webhook_source.w", ImportState: true, ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"secret"}},
		resource.TestStep{ResourceName: "spaceman_webhook_grant.g", ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: func(s *terraform.State) (string, error) {
				return stateAttr(s, "spaceman_webhook_source.w", "id") + "/" + stateAttr(s, "spaceman_webhook_grant.g", "id"), nil
			}},
		// An ordinary change keeps the secret.
		resource.TestStep{Config: webhookHCL(space, name+"-renamed", lists+"  enabled = false\n", "platform/payments/"), Check: func(s *terraform.State) error {
			if secretOf(s) != first {
				return fmt.Errorf("an update without rotation changed the secret")
			}
			return nil
		}},
		// Raising the version without a token: SpaceMan generates a new one.
		resource.TestStep{Config: webhookHCL(space, name, lists+"  signing_token_wo_version = 1\n  secret_overlap_seconds = 0\n", ""), Check: func(s *terraform.State) error {
			if second = secretOf(s); !strings.HasPrefix(second, "whsec_") || second == first {
				return fmt.Errorf("the rotation did not give a new secret")
			}
			return nil
		}},
		// With a given token nothing secret is in the state.
		resource.TestStep{Config: webhookHCL(space, name, given, ""), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckNoResourceAttr("spaceman_webhook_source.w", "secret"),
			resource.TestCheckNoResourceAttr("spaceman_webhook_source.w", "signing_token_wo"),
			func(s *terraform.State) error {
				for _, r := range s.RootModule().Resources {
					for k, v := range r.Primary.Attributes {
						if v == token {
							return fmt.Errorf("the signing token is in the state (%s)", k)
						}
					}
				}
				return nil
			},
		)},
		resource.TestStep{Config: webhookHCL(space, name, given, ""), PlanOnly: true},
		// include_confidential on a subscription of the source: on, a stable plan, and off again.
		resource.TestStep{Config: webhookHCL(space, name, given, "platform/payments/") + subscriptionHCL("include_confidential = true"),
			Check: resource.TestCheckResourceAttr("spaceman_event_subscription.c", "include_confidential", "true")},
		resource.TestStep{Config: webhookHCL(space, name, given, "platform/payments/") + subscriptionHCL("include_confidential = true"), PlanOnly: true},
		resource.TestStep{Config: webhookHCL(space, name, given, "platform/payments/") + subscriptionHCL(""),
			Check: resource.TestCheckResourceAttr("spaceman_event_subscription.c", "include_confidential", "false")},
	)
	l, err := acc.client.ListWebhookSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range l {
		if strings.HasPrefix(s.Name, name) {
			t.Errorf("source %s left after destroy", s.Name)
		}
	}
}

// TestAccWebhookConfidentialFollow covers what include_confidential does with follow = "latest": publishing a new
// template version leaves the subscription on its version, and turning the flag off moves it to the latest one.
// ignore_changes keeps the starting version in the plan, so that only SpaceMan could move the subscription.
func TestAccWebhookConfidentialFollow(t *testing.T) {
	requireAPI(t, "webhook sources", func(ctx context.Context) error { _, err := acc.client.ListWebhookSources(ctx); return err })
	sfx := suffix()
	space := spaceHCL("tf-glf-"+sfx, "Webhooks", "receive", acc.nodeA.ID)
	hcl := func(title string, confidential bool) string {
		return webhookHCL(space, "tf-glf-"+sfx, "", "platform/payments/") + fmt.Sprintf(`
resource "spaceman_event_template" "t" {
  slug = "tf-glf-%s"
  name = "Follow"
  definition = jsonencode({
    subject   = "evt.gitlab.${spaceman_webhook_source.w.source_key}.webhook.>"
    title     = %q
    body      = "b"
    variables = []
    filters   = []
  })
}

resource "spaceman_event_subscription" "c" {
  space_id             = spaceman_space.s.id
  name                 = "followed"
  connection_id        = spaceman_webhook_source.w.id
  template_version_id  = spaceman_event_template.t.latest_version_id
  follow               = "latest"
  include_confidential = %t
  depends_on           = [spaceman_webhook_grant.g]

  lifecycle {
    ignore_changes = [template_version_id]
  }
}
`, sfx, title, confidential)
	}
	var first string
	// onVersion checks the version SpaceMan has the subscription on against the one it started on.
	onVersion := func(moved bool) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			sub, err := acc.client.GetSubscription(context.Background(), stateAttr(s, "spaceman_event_subscription.c", "space_id"), stateAttr(s, "spaceman_event_subscription.c", "id"))
			if err != nil {
				return err
			}
			want := first
			if moved {
				want = stateAttr(s, "spaceman_event_template.t", "latest_version_id")
			}
			if sub.Template == nil || sub.Template.VersionID != want {
				return fmt.Errorf("subscription template %+v, want version %s", sub.Template, want)
			}
			return nil
		}
	}
	accSteps(t,
		resource.TestStep{Config: hcl("one", true), Check: func(s *terraform.State) error {
			first = stateAttr(s, "spaceman_event_template.t", "latest_version_id")
			return nil
		}},
		resource.TestStep{Config: hcl("two", true), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("spaceman_event_template.t", "latest_version", "2"), onVersion(false))},
		resource.TestStep{Config: hcl("two", true), PlanOnly: true},
		resource.TestStep{Config: hcl("two", false), Check: onVersion(true)},
		resource.TestStep{Config: hcl("two", false), PlanOnly: true},
	)
}
