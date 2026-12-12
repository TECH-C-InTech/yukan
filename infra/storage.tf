resource "google_storage_bucket" "editions" {
  name     = "${var.project_id}-editions"
  location = var.region

  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"

  soft_delete_policy {
    retention_duration_seconds = 0
  }

  lifecycle_rule {
    condition {
      age = 90
    }
    action {
      type = "Delete"
    }
  }

  depends_on = [google_project_service.apis]
}

resource "google_storage_bucket_iam_member" "run_editions" {
  bucket = google_storage_bucket.editions.name
  role   = "roles/storage.objectUser"
  member = google_service_account.run.member
}
