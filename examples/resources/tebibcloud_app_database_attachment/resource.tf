resource "tebibcloud_database" "app" {
  name = "app"
  plan = "b1.small"
}

# The app gets a DATABASE_URL variable.
resource "tebibcloud_app_database_attachment" "site" {
  app_id      = tebibcloud_app.site.id
  database_id = tebibcloud_database.app.id
  password    = tebibcloud_database.app.password
}
