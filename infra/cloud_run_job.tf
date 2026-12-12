variable "summary_targets" {
  description = "YUKAN_SUMMARY_TARGETS に渡す投稿先定義"
  type = map(object({
    guild_id            = string
    source_guild_id     = string
    channel_id          = string
    log_channel_id      = string
    state_per_execution = optional(bool, false)
  }))
  default = {
    prod = {
      guild_id        = "1239827951667908668"
      source_guild_id = "1239827951667908668"
      channel_id      = "1418904371579719710"
      log_channel_id  = "1430142792314650764"
    }
    dev = {
      guild_id            = "1239827951667908668"
      source_guild_id     = "1239827951667908668"
      channel_id          = "1578637997547458652"
      log_channel_id      = "1578796847080677507"
      state_per_execution = true
    }
  }
}

locals {
  jobs = {
    prod = {
      name           = "discord-yukan"
      default_target = "prod"
    }
    stg = {
      name           = "discord-yukan-stg"
      default_target = "dev"
    }
  }
}

resource "google_cloud_run_v2_job" "yukan" {
  for_each = local.jobs

  name     = each.value.name
  location = var.region

  deletion_protection = each.key == "prod"

  template {
    task_count = 1

    template {
      service_account = google_service_account.run.email
      timeout         = "900s"
      max_retries     = 0

      containers {
        image = "us-docker.pkg.dev/cloudrun/container/job:latest"

        resources {
          limits = {
            cpu    = "1000m"
            memory = "512Mi"
          }
        }

        env {
          name = "DISCORD_BOT_TOKEN"
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.discord_bot_token.secret_id
              version = "latest"
            }
          }
        }

        env {
          name = "GEMINI_API_KEY"
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.gemini_api_key.secret_id
              version = "latest"
            }
          }
        }

        env {
          name  = "YUKAN_DEFAULT_TARGET"
          value = each.value.default_target
        }

        env {
          name  = "YUKAN_SUMMARY_TARGETS"
          value = jsonencode(var.summary_targets)
        }

        env {
          name  = "YUKAN_STATE_BUCKET"
          value = google_storage_bucket.editions.name
        }
      }
    }
  }

  lifecycle {
    ignore_changes = [
      template[0].template[0].containers[0].image,
      client,
      client_version,
    ]
  }

  depends_on = [
    google_project_service.apis,
    google_secret_manager_secret_iam_member.run_secret_access,
  ]
}
