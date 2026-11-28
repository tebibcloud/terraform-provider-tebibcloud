package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/tebibcloud/terraform-provider-tebibcloud/internal/mockapi"
)

func appConfig(srv *mockapi.Server, body string) string {
	return mockProvider(srv) + fmt.Sprintf(`
resource "tebibcloud_app" "site" {
  name = "site"
%s
}
`, body)
}

func appID(srv *mockapi.Server) string {
	// Find returns the object's path; the tests want the bare id.
	path := srv.Find("/projects/p-test/apps", "name", "site")
	return path[strings.LastIndex(path, "/")+1:]
}

// TestAppLifecycle starts from an image with all three processes and an environment, then changes
// a process in place, removes the worker, swaps variables and deploys another image. Every step
// also checks that nothing is left to plan, which catches nested computed attributes that come
// back different from the plan.
func TestAppLifecycle(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		CheckDestroy: func(*terraform.State) error {
			if srv.Count("/projects/p-test/apps") != 0 {
				return fmt.Errorf("apps left")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `
  image = "nginx:1.27"
  web = {
    size     = "s"
    replicas = 2
    port     = 80
  }
  worker = {
    command = ["./worker", "--queue", "default"]
  }
  cron = {
    schedule = "*/15 * * * *"
    command  = ["./cleanup"]
  }
  env = {
    LOG_LEVEL = "info"
    TOKEN     = "s3cret"
  }
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "state", "active"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "image", "nginx:1.27"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.size", "s"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.replicas", "2"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.port", "80"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "worker.size", "xs"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "worker.command.#", "3"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "cron.schedule", "*/15 * * * *"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "cron.concurrency_policy", "forbid"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "env.%", "2"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "release", "1"),
					resource.TestCheckResourceAttrSet("tebibcloud_app.site", "url"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "github_repo"),
				),
			},
			{
				Config: appConfig(srv, `
  image = "nginx:1.28"
  web = {
    size     = "m"
    replicas = 3
    port     = 80
  }
  cron = {
    schedule = "0 * * * *"
    command  = ["./cleanup"]
  }
  env = {
    LOG_LEVEL = "debug"
    REGION    = "neo"
  }
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "image", "nginx:1.28"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.size", "m"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.replicas", "3"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "worker.size"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "cron.schedule", "0 * * * *"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "env.%", "2"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "env.LOG_LEVEL", "debug"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "env.TOKEN"),
					func(*terraform.State) error {
						env := srv.AppEnv(appID(srv))
						if len(env) != 2 || env["LOG_LEVEL"] != "debug" || env["REGION"] != "neo" {
							return fmt.Errorf("env on the API: %v", env)
						}
						if o := srv.Object("/projects/p-test/apps/" + appID(srv)); o["image"] != "nginx:1.28" {
							return fmt.Errorf("the new image was not deployed: %v", o["image"])
						}
						return nil
					},
				),
			},
			{
				// A process with no config can't be left behind: dropping cron removes it.
				Config: appConfig(srv, `
  image = "nginx:1.28"
  web = {
    size     = "m"
    replicas = 3
    port     = 80
  }
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "cron.schedule"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "env.%"),
				),
			},
			{
				ResourceName: "tebibcloud_app.site", ImportState: true, ImportStateVerify: true,
				// The API never returns variable values.
				ImportStateVerifyIgnore: []string{"timeouts", "env", "status_message"},
			},
		},
	})
}

// TestAppWithDefaults leaves everything to the platform: the web process and its attributes are
// computed, and the follow-up plan must be empty.
func TestAppWithDefaults(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `  image = "nginx:1.27"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.size", "xs"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.replicas", "1"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.autoscale", "false"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "worker.size"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "env.%"),
				),
			},
			{
				// Only the description changes: the computed web attributes and the release stay as
				// they were, in the plan and after the apply, and no process call is made.
				PreConfig: func() { srv.ResetCalls() },
				Config: appConfig(srv, `
  image       = "nginx:1.27"
  description = "the site"
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("tebibcloud_app.site", tfjsonpath.New("release"), knownvalue.Int64Exact(1)),
					plancheck.ExpectKnownValue("tebibcloud_app.site", tfjsonpath.New("web").AtMapKey("size"), knownvalue.StringExact("xs")),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "description", "the site"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "release", "1"),
					func(*terraform.State) error {
						for _, c := range srv.Calls() {
							if strings.Contains(c, "/processes/") || strings.Contains(c, "/env") || strings.Contains(c, "/deployments") {
								return fmt.Errorf("a release-making call was sent: %s", c)
							}
						}
						return nil
					},
				),
			},
		},
	})
}

func TestAppAutoscale(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `
  image = "nginx:1.27"
  web = {
    replicas = 2
  }
`),
				Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "web.replicas", "2"),
			},
			{
				Config: appConfig(srv, `
  image = "nginx:1.27"
  web = {
    autoscale        = true
    min_replicas     = 1
    max_replicas     = 4
    autoscale_metric = "memory"
    autoscale_target = 80
  }
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.autoscale", "true"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.max_replicas", "4"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "web.autoscale_metric", "memory"),
				),
			},
		},
	})
}

func TestAppFromGithub(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `
  github_repo     = "acme/api"
  github_root_dir = "services/api"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "github_repo", "acme/api"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "github_branch", "main"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "github_root_dir", "services/api"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "auto_deploy", "true"),
					resource.TestCheckNoResourceAttr("tebibcloud_app.site", "image"),
				),
			},
			{
				Config: appConfig(srv, `
  github_repo     = "acme/api"
  github_root_dir = "services/api"
  github_branch   = "release"
  auto_deploy     = false
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "github_branch", "release"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "auto_deploy", "false"),
				),
			},
			{
				// Another repository is another app.
				Config: appConfig(srv, `  github_repo = "acme/other"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionDestroyBeforeCreate),
				}},
			},
		},
	})
}

// An app that has had several releases and is then replaced starts again at release 1: the plan
// must not carry the old number over.
func TestAppReplacedStartsAtReleaseOne(t *testing.T) {
	srv := newMock(t)
	cfg := func(repo, env string) string {
		return appConfig(srv, fmt.Sprintf(`
  github_repo = %q
  env = {
    A = %q
  }
`, repo, env))
	}
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: cfg("acme/api", "1"), Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "release", "1")},
			{Config: cfg("acme/api", "2"), Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "release", "2")},
			{Config: cfg("acme/api", "3"), Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "release", "3")},
			{
				Config: cfg("acme/other", "3"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionDestroyBeforeCreate),
					plancheck.ExpectUnknownValue("tebibcloud_app.site", tfjsonpath.New("release")),
				}},
				Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "release", "1"),
			},
		},
	})
}

func TestAppNeedsExactlyOneSource(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: appConfig(srv, ``), ExpectError: regexpMust(`image`), PlanOnly: true},
			{
				Config: appConfig(srv, `
  image       = "nginx"
  github_repo = "acme/api"
`),
				ExpectError: regexpMust(`image`), PlanOnly: true,
			},
		},
	})
}

func TestAppCronWithoutAScheduleIsRefused(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `
  image = "nginx"
  cron = {
    command = ["./job"]
  }
`),
				ExpectError: regexpMust(`schedule`),
			},
		},
	})
}

func TestAppRefusesBadValuesAtPlan(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `
  image = "nginx"
  web = {
    size = "xxl"
  }
`),
				ExpectError: regexpMust(`size`), PlanOnly: true,
			},
		},
	})
}

// A variable removed behind Terraform's back is put back; one added there is left alone.
func TestAppEnvDriftOnRemoval(t *testing.T) {
	srv := newMock(t)
	cfg := appConfig(srv, `
  image = "nginx"
  env = {
    A = "1"
    B = "2"
  }
`)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig: func() {
					id := appID(srv)
					srv.Mutate("/projects/p-test/apps/"+id, func(o map[string]any) { o["env_keys"] = []any{"A"} })
				},
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionUpdate),
				}},
				Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "env.%", "2"),
			},
		},
	})
}

func TestAppDataSource(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `
  image = "nginx:1.27"
  worker = {
    command = ["./w"]
  }
  env = {
    A = "1"
  }
`) + `
data "tebibcloud_app" "by_name" {
  name = tebibcloud_app.site.name
}

data "tebibcloud_app" "by_id" {
  id = tebibcloud_app.site.id
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.tebibcloud_app.by_name", "source", "image"),
					resource.TestCheckResourceAttr("data.tebibcloud_app.by_name", "image", "nginx:1.27"),
					resource.TestCheckResourceAttr("data.tebibcloud_app.by_name", "processes.#", "2"),
					resource.TestCheckResourceAttr("data.tebibcloud_app.by_name", "env_keys.#", "1"),
					resource.TestCheckResourceAttr("data.tebibcloud_app.by_name", "env_keys.0", "A"),
					resource.TestCheckResourceAttr("data.tebibcloud_app.by_name", "domains.#", "1"),
					resource.TestCheckResourceAttrPair("data.tebibcloud_app.by_id", "id", "tebibcloud_app.site", "id"),
					resource.TestCheckResourceAttrPair("data.tebibcloud_app.by_id", "url", "tebibcloud_app.site", "url"),
				),
			},
		},
	})
}

func TestAppDataSourceNotFound(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: mockProvider(srv) + `
data "tebibcloud_app" "none" {
  name = "nope"
}
`,
				ExpectError: regexpMust(`no app matches`),
			},
		},
	})
}

// -- database attachment -------------------------------------------------------------------------

func attachmentConfig(srv *mockapi.Server) string {
	return appConfig(srv, `  image = "nginx:1.27"`) + `
resource "tebibcloud_database" "app" {
  name = "app"
}

resource "tebibcloud_app_database_attachment" "site" {
  app_id      = tebibcloud_app.site.id
  database_id = tebibcloud_database.app.id
  password    = tebibcloud_database.app.password
}
`
}

func TestAppDatabaseAttachment(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: attachmentConfig(srv),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("tebibcloud_app_database_attachment.site", "id", "tebibcloud_app.site", "id"),
					resource.TestCheckResourceAttrPair("tebibcloud_app_database_attachment.site", "database_id", "tebibcloud_database.app", "id"),
					resource.TestCheckNoResourceAttr("tebibcloud_app_database_attachment.site", "password"),
					func(*terraform.State) error {
						env := srv.AppEnv(appID(srv))
						if _, ok := env["DATABASE_URL"]; !ok {
							return fmt.Errorf("the app has no DATABASE_URL: %v", env)
						}
						return nil
					},
				),
			},
			{
				// The app resource sees the database it did not attach, and no env drift.
				Config: attachmentConfig(srv),
				Check:  resource.TestCheckResourceAttrPair("tebibcloud_app.site", "database_id", "tebibcloud_database.app", "id"),
			},
			{
				ResourceName: "tebibcloud_app_database_attachment.site", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
			{
				// Without the attachment the app has no database again.
				Config: appConfig(srv, `  image = "nginx:1.27"`) + `
resource "tebibcloud_database" "app" {
  name = "app"
}
`,
				Check: func(*terraform.State) error {
					if _, ok := srv.AppEnv(appID(srv))["DATABASE_URL"]; ok {
						return fmt.Errorf("DATABASE_URL is still set")
					}
					return nil
				},
			},
		},
	})
}

func TestAppDatabaseAttachmentToAMissingDatabaseIsRefused(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `  image = "nginx:1.27"`) + `
resource "tebibcloud_app_database_attachment" "site" {
  app_id      = tebibcloud_app.site.id
  database_id = "pgdb-nope"
  password    = "x"
}
`,
				ExpectError: regexpMust(`database not found`),
			},
		},
	})
}

// -- domain --------------------------------------------------------------------------------------

func domainConfig(srv *mockapi.Server, hosts ...string) string {
	out := appConfig(srv, `  image = "nginx:1.27"`)
	for i, h := range hosts {
		out += fmt.Sprintf(`
resource "tebibcloud_app_domain" "d%d" {
  app_id   = tebibcloud_app.site.id
  hostname = %q
}
`, i, h)
	}
	return out
}

func TestAppDomain(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: domainConfig(srv, "www.example.com"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app_domain.d0", "hostname", "www.example.com"),
					resource.TestCheckResourceAttr("tebibcloud_app_domain.d0", "kind", "custom"),
					resource.TestCheckResourceAttr("tebibcloud_app_domain.d0", "status", "pending"),
					resource.TestCheckResourceAttr("tebibcloud_app_domain.d0", "verified", "false"),
					resource.TestCheckResourceAttr("tebibcloud_app_domain.d0", "cname_target", "site.app.example"),
				),
			},
			{
				// Another name: the first one goes, the second comes.
				Config: domainConfig(srv, "www.example.com", "shop.example.com"),
				Check:  resource.TestCheckResourceAttr("tebibcloud_app_domain.d1", "hostname", "shop.example.com"),
			},
			{
				ResourceName: "tebibcloud_app_domain.d1", ImportState: true, ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					d := s.RootModule().Resources["tebibcloud_app_domain.d1"].Primary
					return d.Attributes["app_id"] + "/" + d.ID, nil
				},
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
			{
				Config: domainConfig(srv),
				Check: func(*terraform.State) error {
					app := srv.Object("/projects/p-test/apps/" + appID(srv))
					if n := len(app["domains"].([]any)); n != 1 {
						return fmt.Errorf("domains left: %d", n)
					}
					return nil
				},
			},
		},
	})
}

func TestAppDomainTakenIsRefused(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      domainConfig(srv, "www.example.com", "www.example.com"),
				ExpectError: regexpMust(`already served`),
			},
		},
	})
}

func TestAppDomainImportIDIsChecked(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: domainConfig(srv, "www.example.com")},
			{
				ResourceName: "tebibcloud_app_domain.d0", ImportState: true, ImportStateId: "just-one-part",
				ExpectError: regexpMust(`Invalid import ID`),
			},
		},
	})
}

// TestAppVPCAndSubnet: both default to the VPC's, and changing either replaces the app.
func TestAppVPCAndSubnet(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: appConfig(srv, `image = "nginx"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("tebibcloud_app.site", "vpc_id", "vpc-1"),
					resource.TestCheckResourceAttr("tebibcloud_app.site", "subnet_id", "subnet-1"),
				),
			},
			{
				Config: appConfig(srv, `image = "nginx"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionNoop),
				}},
			},
			{
				Config: appConfig(srv, `
  image     = "nginx"
  vpc_id    = "vpc-1"
  subnet_id = "subnet-2"
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_app.site", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: resource.TestCheckResourceAttr("tebibcloud_app.site", "subnet_id", "subnet-2"),
			},
		},
	})
}

func TestAppDataSourceShowsVPCAndSubnet(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{{
			Config: appConfig(srv, `image = "nginx"`) + `
data "tebibcloud_app" "site" {
  name       = "site"
  depends_on = [tebibcloud_app.site]
}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.tebibcloud_app.site", "vpc_id", "vpc-1"),
				resource.TestCheckResourceAttr("data.tebibcloud_app.site", "subnet_id", "subnet-1"),
			),
		}},
	})
}

func lbTargetConfig(srv *mockapi.Server, target string) string {
	return mockProvider(srv) + `
resource "tebibcloud_app" "site" {
  name  = "site"
  image = "nginx"
}

resource "tebibcloud_load_balancer" "web" {
  name = "web"
}

resource "tebibcloud_load_balancer_target_group" "web" {
  load_balancer_id = tebibcloud_load_balancer.web.id
  name             = "web"
  port             = 80
}

resource "tebibcloud_load_balancer_target" "t" {
  load_balancer_id = tebibcloud_load_balancer.web.id
  target_group_id  = tebibcloud_load_balancer_target_group.web.id
` + target + `
}
`
}

// TestLoadBalancerTargetIsAnApp: an app is a target by app_id, and exactly one of vm_id and
// app_id is accepted.
func TestLoadBalancerTargetIsAnApp(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      lbTargetConfig(srv, ``),
				ExpectError: regexpMust(`vm_id|app_id`), PlanOnly: true,
			},
			{
				Config:      lbTargetConfig(srv, "vm_id = \"vm-1\"\napp_id = tebibcloud_app.site.id"),
				ExpectError: regexpMust(`vm_id|app_id`), PlanOnly: true,
			},
			{
				Config: lbTargetConfig(srv, `app_id = tebibcloud_app.site.id`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("tebibcloud_load_balancer_target.t", "app_id", "tebibcloud_app.site", "id"),
					resource.TestCheckNoResourceAttr("tebibcloud_load_balancer_target.t", "vm_id"),
					resource.TestCheckResourceAttr("tebibcloud_load_balancer_target.t", "effective_port", "80"),
				),
			},
			{
				Config: lbTargetConfig(srv, `app_id = tebibcloud_app.site.id`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("tebibcloud_load_balancer_target.t", plancheck.ResourceActionNoop),
				}},
			},
		},
	})
}

// The mock the tests above stand on refuses an app that doesn't exist.
func TestMockRefusesAnUnknownAppTarget(t *testing.T) {
	srv := newMock(t)
	unitTest(t, resource.TestCase{
		Steps: []resource.TestStep{{
			Config:      lbTargetConfig(srv, `app_id = "app-missing"`),
			ExpectError: regexpMust(`App app-missing not found`),
		}},
	})
}
