resource "tebibcloud_app_domain" "www" {
  app_id   = tebibcloud_app.site.id
  hostname = "www.example.com"
}

# Point a CNAME record at this host until the certificate is issued.
output "www_cname" {
  value = tebibcloud_app_domain.www.cname_target
}
