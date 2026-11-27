# An app from a container image: a web process, a worker and a scheduled job.
resource "tebibcloud_app" "site" {
  name  = "site"
  image = "nginx:1.27"

  web = {
    size     = "s"
    replicas = 2
    port     = 80
  }

  worker = {
    command = ["./worker", "--queue", "default"]
    size    = "xs"
  }

  cron = {
    schedule = "*/15 * * * *"
    command  = ["./cleanup"]
  }

  # Sensitive; the API never returns the values.
  env = {
    LOG_LEVEL = "info"
    API_TOKEN = var.api_token
  }
}

# An app built from a GitHub repository on every push to the branch.
resource "tebibcloud_app" "api" {
  name            = "api"
  github_repo     = "acme/api"
  github_branch   = "main"
  github_root_dir = "services/api"
}

output "site_url" {
  value = tebibcloud_app.site.url
}
