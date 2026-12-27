package provider

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func inquiryHCL(slug, nodeID, settings string) string {
	return spaceHCL(slug, "Inquiries", "answer", nodeID) + fmt.Sprintf(`
resource "spaceman_space_inquiry_settings" "i" {
  space_id = spaceman_space.s.id
%s
}
`, settings)
}

// TestAccInquirySettings covers the settings while off (the harness connects no node, so no account can be
// confirmed): defaults, stable plans, an update, import, drift, the refusal to turn on and the reset on destroy.
func TestAccInquirySettings(t *testing.T) {
	// The inquiry API came with the same release as the webhook sources, whose list is a probe without a space.
	requireAPI(t, "inquiries", func(ctx context.Context) error { _, err := acc.client.ListWebhookSources(ctx); return err })
	slug := "tf-inq-" + suffix()
	set := "  max_level = \"documentation\"\n  denied_paths = [\"private\"]\n  limits = { daily = 5, daily_tokens = 1000 }\n"
	var spaceID string
	accSteps(t,
		resource.TestStep{Config: inquiryHCL(slug, acc.nodeA.ID, "  enabled = true"), PlanOnly: true,
			ExpectError: regexp.MustCompile(`needs\s+model`)},
		resource.TestStep{Config: inquiryHCL(slug, acc.nodeA.ID, set), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("spaceman_space_inquiry_settings.i", "enabled", "false"),
			resource.TestCheckResourceAttr("spaceman_space_inquiry_settings.i", "review_mode", "held"),
			resource.TestCheckResourceAttr("spaceman_space_inquiry_settings.i", "limits.daily", "5"),
			resource.TestCheckResourceAttr("spaceman_space_inquiry_settings.i", "limits.reads", "80"),
			func(s *terraform.State) error { spaceID = stateAttr(s, "spaceman_space.s", "id"); return nil },
		)},
		resource.TestStep{Config: inquiryHCL(slug, acc.nodeA.ID, set), PlanOnly: true},
		resource.TestStep{ResourceName: "spaceman_space_inquiry_settings.i", ImportState: true, ImportStateVerify: true},
		resource.TestStep{
			Config:      inquiryHCL(slug, acc.nodeA.ID, set+"  enabled = true\n  model = \"claude-sonnet-5-6\"\n"),
			ExpectError: regexp.MustCompile(`confirmed\s+by\s+an\s+installation\s+administrator`),
		},
		// An edit elsewhere is drift, also of an attribute the configuration leaves out.
		resource.TestStep{
			PreConfig: func() {
				cur, err := acc.client.GetInquirySettings(context.Background(), spaceID)
				if err != nil {
					t.Fatal(err)
				}
				cur.ExtraText = "edited in the UI"
				if _, err := acc.client.SetInquirySettings(context.Background(), spaceID, cur.Version, *cur); err != nil {
					t.Fatal(err)
				}
			},
			Config: inquiryHCL(slug, acc.nodeA.ID, set), PlanOnly: true, ExpectNonEmptyPlan: true,
		},
		resource.TestStep{Config: inquiryHCL(slug, acc.nodeA.ID, set)},
		// Destroy restores the defaults.
		resource.TestStep{Config: spaceHCL(slug, "Inquiries", "answer", acc.nodeA.ID), Check: func(*terraform.State) error {
			cur, err := acc.client.GetInquirySettings(context.Background(), spaceID)
			if err != nil {
				return err
			}
			want := defaultInquirySettings()
			if cur.Enabled || cur.MaxLevel != want.MaxLevel || cur.Limits != want.Limits || len(cur.DeniedPaths) != 0 {
				return fmt.Errorf("settings after destroy: %+v", cur)
			}
			return nil
		}},
	)
}
