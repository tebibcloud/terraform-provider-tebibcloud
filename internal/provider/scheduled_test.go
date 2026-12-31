package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/tebibcloud/terraform-provider-tebibcloud/internal/mockapi"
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
	srv.Settle = 6 // once placed it is "creating" for a few reads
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
					resource.TestCheckResourceAttrSet("tebibcloud_database.app", "password"),
					func(*terraform.State) error {
						if n := srv.Count("/projects/p-test/databases"); n != 1 {
							return fmt.Errorf("%d databases", n)
						}
						return nil
					},
				),
			},
			// Too early: the API refuses to open a database that still waits.
			{Config: config, ExpectError: regexp.MustCompile(`still\s+scheduled`)},
			{
				// It has room now, and is still being made when this run reads it.
				PreConfig: srv.Place,
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_database.app", plancheck.ResourceActionUpdate),
					plancheck.ExpectUnknownValue("tebibcloud_database.app", tfjsonpath.New("state")),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_database.app", "state", "active"),
					resource.TestCheckResourceAttr("tebibcloud_database.app", "public_enabled", "true"),
					resource.TestCheckResourceAttrSet("tebibcloud_database.app", "password"),
				),
			},
		},
	})
}

// everyKind is one resource of each kind that can wait in "scheduled", plus an internal load
// balancer, which never gets a public address. A change of description updates them all.
func everyKind(srv *mockapi.Server, createTimeout, description string, volumeSize int) string {
	common := fmt.Sprintf(`
  description = %q
  timeouts {
    create = %q
  }
`, description, createTimeout)
	return mockProvider(srv) + fmt.Sprintf(`
resource "tebibcloud_vpc" "x" {
  name = "x"
  cidr = "10.1.0.0/16"
  %[1]s
}

resource "tebibcloud_volume" "x" {
  name     = "x"
  size_gib = %[2]d
  %[1]s
}

resource "tebibcloud_vm" "x" {
  name          = "x"
  image         = "ubuntu-24.04"
  instance_type = "b1.small"
  %[1]s
}

resource "tebibcloud_public_ip" "x" {
  name = "x"
  %[1]s
}

resource "tebibcloud_load_balancer" "x" {
  name = "x"
  %[1]s
}

resource "tebibcloud_load_balancer" "internal" {
  name   = "internal"
  scheme = "internal"
  %[1]s
}

resource "tebibcloud_database" "x" {
  name = "x"
  %[1]s
}

resource "tebibcloud_app" "x" {
  name  = "x"
  image = "nginx"
  %[1]s
}
`, common, volumeSize)
}

var everyKindAddresses = []string{
	"tebibcloud_vpc.x", "tebibcloud_volume.x", "tebibcloud_vm.x", "tebibcloud_public_ip.x",
	"tebibcloud_load_balancer.x", "tebibcloud_load_balancer.internal", "tebibcloud_database.x", "tebibcloud_app.x",
}

// A change planned while a resource is starting: what the platform fills in or moves at the start
// is unknown in the plan. If the plan kept the old value, Terraform would fail the apply with
// "Provider produced inconsistent result after apply".
func TestScheduledChangeWhileStarting(t *testing.T) {
	srv := newMock(t)
	srv.Settle = 6 // once placed they are "creating" for a few reads
	checks := []plancheck.PlanCheck{
		plancheck.ExpectUnknownValue("tebibcloud_public_ip.x", tfjsonpath.New("address")),
		plancheck.ExpectUnknownValue("tebibcloud_load_balancer.x", tfjsonpath.New("public_address")),
		plancheck.ExpectUnknownValue("tebibcloud_vm.x", tfjsonpath.New("current_power_state")),
		plancheck.ExpectUnknownValue("tebibcloud_vm.x", tfjsonpath.New("guest_agent")),
		plancheck.ExpectUnknownValue("tebibcloud_app.x", tfjsonpath.New("release")),
	}
	waiting := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr("tebibcloud_public_ip.x", "address", ""),
		resource.TestCheckNoResourceAttr("tebibcloud_load_balancer.x", "public_address"),
		resource.TestCheckNoResourceAttr("tebibcloud_app.x", "release"),
	}
	started := []resource.TestCheckFunc{
		resource.TestMatchResourceAttr("tebibcloud_public_ip.x", "address", regexp.MustCompile(`^203\.`)),
		resource.TestMatchResourceAttr("tebibcloud_load_balancer.x", "public_address", regexp.MustCompile(`^203\.`)),
		resource.TestCheckNoResourceAttr("tebibcloud_load_balancer.internal", "public_address"),
		resource.TestCheckResourceAttr("tebibcloud_vm.x", "current_power_state", "running"),
		resource.TestCheckResourceAttr("tebibcloud_vm.x", "guest_agent", "true"),
		resource.TestCheckResourceAttr("tebibcloud_app.x", "release", "1"),
		resource.TestCheckResourceAttr("tebibcloud_volume.x", "size_gib", "20"),
	}
	for _, addr := range everyKindAddresses {
		checks = append(checks,
			plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
			plancheck.ExpectUnknownValue(addr, tfjsonpath.New("state")))
		waiting = append(waiting, resource.TestCheckResourceAttr(addr, "state", "scheduled"))
		started = append(started, resource.TestCheckResourceAttr(addr, "state", "active"))
	}
	unitTest(t, resource.TestCase{Steps: []resource.TestStep{
		{
			PreConfig: func() {
				for _, c := range []string{"vpcs", "volumes", "vms", "public-ips", "load-balancers", "databases", "apps"} {
					srv.HoldScheduled(c)
				}
			},
			Config: everyKind(srv, "1s", "before", 10),
			Check:  resource.ComposeAggregateTestCheckFunc(waiting...),
		},
		{
			// Still waiting: the change is accepted and it waits on.
			Config: everyKind(srv, "1s", "waiting", 10),
			Check:  resource.ComposeAggregateTestCheckFunc(waiting...),
		},
		{
			PreConfig:        srv.Place,
			Config:           everyKind(srv, "1s", "after", 20),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: checks},
			Check:            resource.ComposeAggregateTestCheckFunc(started...),
		},
	}})
}

// The plan of an active resource still shows these values: nothing new is "known after apply",
// which would also make whatever refers to them look changed.
func TestActiveChangeKeepsKnownValues(t *testing.T) {
	srv := newMock(t)
	known := func(addr, attr string, v knownvalue.Check) plancheck.PlanCheck {
		return plancheck.ExpectKnownValue(addr, tfjsonpath.New(attr), v)
	}
	checks := []plancheck.PlanCheck{
		known("tebibcloud_public_ip.x", "address", knownvalue.NotNull()),
		known("tebibcloud_load_balancer.x", "public_address", knownvalue.NotNull()),
		known("tebibcloud_load_balancer.internal", "public_address", knownvalue.Null()),
		known("tebibcloud_vm.x", "current_power_state", knownvalue.StringExact("running")),
		known("tebibcloud_vm.x", "guest_agent", knownvalue.Bool(true)),
		known("tebibcloud_vm.x", "restart_required", knownvalue.Bool(false)),
		known("tebibcloud_app.x", "release", knownvalue.Int64Exact(1)),
	}
	for _, addr := range everyKindAddresses {
		checks = append(checks,
			plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
			known(addr, "state", knownvalue.StringExact("active")))
	}
	unitTest(t, resource.TestCase{Steps: []resource.TestStep{
		{Config: everyKind(srv, "1m", "before", 10)},
		{Config: everyKind(srv, "1m", "before", 10), ConfigPlanChecks: resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		{Config: everyKind(srv, "1m", "after", 20), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: checks}},
	}})
}
