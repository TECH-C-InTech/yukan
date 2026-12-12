resource "google_cloud_scheduler_job" "daily" {
  name      = "yukan-daily-summary"
  region    = var.region
  schedule  = "*/5 19-22 * * *"
  time_zone = "Asia/Tokyo"

  http_target {
    http_method = "POST"
    uri         = "https://run.googleapis.com/v2/${google_cloud_run_v2_job.yukan["prod"].id}:run"

    oauth_token {
      service_account_email = google_service_account.scheduler.email
      scope                 = "https://www.googleapis.com/auth/cloud-platform"
    }
  }

  depends_on = [google_project_service.apis]
}

resource "google_cloud_scheduler_job" "deadline" {
  name      = "yukan-daily-summary-deadline"
  region    = var.region
  schedule  = "0 23 * * *"
  time_zone = "Asia/Tokyo"

  http_target {
    http_method = "POST"
    uri         = "https://run.googleapis.com/v2/${google_cloud_run_v2_job.yukan["prod"].id}:run"

    oauth_token {
      service_account_email = google_service_account.scheduler.email
      scope                 = "https://www.googleapis.com/auth/cloud-platform"
    }
  }

  depends_on = [google_project_service.apis]
}

resource "google_cloud_scheduler_job" "stg" {
  name      = "yukan-daily-summary-stg"
  region    = var.region
  schedule  = "0 19 * * *"
  time_zone = "Asia/Tokyo"
  paused    = true

  http_target {
    http_method = "POST"
    uri         = "https://run.googleapis.com/v2/${google_cloud_run_v2_job.yukan["stg"].id}:run"

    oauth_token {
      service_account_email = google_service_account.scheduler.email
      scope                 = "https://www.googleapis.com/auth/cloud-platform"
    }
  }

  depends_on = [google_project_service.apis]
}
