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

data "google_iam_policy" "editions" {
  binding {
    role    = "roles/storage.objectUser"
    members = [google_service_account.run.member]
  }

  binding {
    role    = "roles/storage.legacyBucketOwner"
    members = ["projectOwner:${var.project_id}"]
  }

  binding {
    role    = "roles/storage.legacyObjectOwner"
    members = ["projectOwner:${var.project_id}"]
  }
}

resource "google_storage_bucket_iam_policy" "editions" {
  bucket      = google_storage_bucket.editions.name
  policy_data = data.google_iam_policy.editions.policy_data
}

removed {
  from = google_storage_bucket_iam_member.run_editions

  lifecycle {
    destroy = false
  }
}
