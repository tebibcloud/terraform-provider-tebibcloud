# An app made elsewhere (the console, the CLI, another configuration).
data "tebibcloud_app" "site" {
  name = "site"
}

output "site_url" {
  value = data.tebibcloud_app.site.url
}
