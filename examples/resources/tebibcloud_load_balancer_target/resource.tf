resource "tebibcloud_load_balancer_target" "api" {
  load_balancer_id = tebibcloud_load_balancer.web.id
  target_group_id  = tebibcloud_load_balancer_target_group.api.id
  vm_id            = tebibcloud_vm.api.id
  port             = 9000
}

# An app of the load balancer's VPC instead of a VM: traffic goes to its web process.
resource "tebibcloud_load_balancer_target" "site" {
  load_balancer_id = tebibcloud_load_balancer.web.id
  target_group_id  = tebibcloud_load_balancer_target_group.api.id
  app_id           = tebibcloud_app.site.id
}
