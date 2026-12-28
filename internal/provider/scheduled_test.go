package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// A create that times out while still scheduled is a warning: the resource stays in the state,
// untainted, and the next run does not replace it. The VPC goes through simple.go.
func TestScheduledCreateTimeoutKeepsTheResource(t *testing.T) {
	srv := newMock(t)
	config := mockProvider(srv) + `
resource "tebibcloud_volume" "data" {
  name     = "data"
  size_gib = 10
  timeouts {
    create = "1s"
  }
}

resource "tebibcloud_vpc" "main" {
  name = "main"
  cidr = "10.1.0.0/16"
  timeouts {
    create = "1s"
  }
}
`
	noChange := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction("tebibcloud_volume.data", plancheck.ResourceActionNoop),
		plancheck.ExpectResourceAction("tebibcloud_vpc.main", plancheck.ResourceActionNoop),
	}}
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				PreConfig: func() { srv.HoldScheduled("volumes"); srv.HoldScheduled("vpcs") },
				Config:    config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_volume.data", "state", "scheduled"),
					resource.TestCheckResourceAttr("tebibcloud_vpc.main", "state", "scheduled"),
				),
			},
			{Config: config, ConfigPlanChecks: noChange},
			{PreConfig: srv.Place, Config: config, ConfigPlanChecks: noChange},
		},
	})
}

// A waiting database asked to be public keeps the planned values at create (with a warning);
// the run after it has started opens it.
func TestScheduledDatabaseOpensOnALaterRun(t *testing.T) {
	srv := newMock(t)
	config := databaseConfig(srv, `
  public_enabled = true
  allow_list     = ["203.0.113.0/24"]
  timeouts {
    create = "1s"
  }
`)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				PreConfig: func() { srv.HoldScheduled("databases") },
				Config:    config,
				// The refresh reads that public access is still closed.
				ExpectNonEmptyPlan: true,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_database.app", "state", "scheduled"),
					resource.TestCheckResourceAttr("tebibcloud_database.app", "public_enabled", "true"),
					func(*terraform.State) error {
						if n := srv.Count("/projects/p-test/databases"); n != 1 {
							return fmt.Errorf("%d databases", n)
						}
						return nil
					},
				),
			},
			{
				PreConfig: srv.Place,
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_database.app", plancheck.ResourceActionUpdate),
				}},
				Check: resource.TestCheckResourceAttr("tebibcloud_database.app", "public_enabled", "true"),
			},
		},
	})
}
