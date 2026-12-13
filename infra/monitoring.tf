variable "alert_email" {
  description = "Cloud Monitoring の通知を受け取るメールアドレス (GitHub Actions の Secrets の ALERT_EMAIL から渡す)"
  type        = string
  sensitive   = true

  validation {
    condition     = can(regex("^[^@[:space:]]+@[^@[:space:]]+$", var.alert_email))
    error_message = "alert_email にメールアドレスが渡されていません。GitHub Actions の Secrets に ALERT_EMAIL があるか確かめてください。"
  }
}

resource "google_monitoring_notification_channel" "admin_email" {
  display_name = "yukan 管理者"
  type         = "email"

  labels = {
    email_address = var.alert_email
  }

  depends_on = [google_project_service.apis]
}

resource "google_monitoring_alert_policy" "job_failed" {
  display_name = "yukan: 本番 Job の実行が失敗した"
  combiner     = "OR"
  severity     = "ERROR"

  conditions {
    display_name = "discord-yukan に失敗した実行がある"

    condition_threshold {
      filter          = "resource.type = \"cloud_run_job\" AND resource.labels.job_name = \"${google_cloud_run_v2_job.yukan["prod"].name}\" AND metric.type = \"run.googleapis.com/job/completed_execution_count\" AND metric.labels.result = \"failed\""
      comparison      = "COMPARISON_GT"
      threshold_value = 0
      duration        = "0s"

      aggregations {
        alignment_period   = "300s"
        per_series_aligner = "ALIGN_SUM"
      }

      trigger {
        count = 1
      }
    }
  }

  alert_strategy {
    auto_close = "3600s"
  }

  documentation {
    mime_type = "text/markdown"
    content   = "本番の夕刊 Job (`discord-yukan`) の実行が失敗しました。23:00 までは、次の起動 (19:10・19:30・20:00 以降の毎時) で自動でやり直します。対応手順は infra/README.md の「通知が来たとき」を参照してください。"
  }

  notification_channels = [google_monitoring_notification_channel.admin_email.name]
}

resource "google_monitoring_alert_policy" "scheduler_failed" {
  display_name = "yukan: Scheduler が Job を起動できなかった"
  combiner     = "OR"
  severity     = "ERROR"

  conditions {
    display_name = "Cloud Scheduler のエラーログ"

    condition_matched_log {
      filter = "resource.type=\"cloud_scheduler_job\" AND severity>=ERROR"
    }
  }

  alert_strategy {
    auto_close = "3600s"

    notification_rate_limit {
      period = "3600s"
    }
  }

  documentation {
    mime_type = "text/markdown"
    content   = "Cloud Scheduler が夕刊 Job を起動できませんでした。Job は動いていないので、Discord のログチャンネルには何も出ません。対応手順は infra/README.md の「通知が来たとき」を参照してください。"
  }

  notification_channels = [google_monitoring_notification_channel.admin_email.name]
}

resource "google_logging_metric" "gemini_duration" {
  name            = "yukan/gemini_duration_seconds"
  description     = "Gemini の1回の呼び出しにかかった時間"
  filter          = "resource.type=\"cloud_run_job\" AND jsonPayload.message=\"gemini call finished\""
  value_extractor = "EXTRACT(jsonPayload.duration_seconds)"

  label_extractors = {
    job = "EXTRACT(resource.labels.job_name)"
  }

  metric_descriptor {
    metric_kind = "DELTA"
    value_type  = "DISTRIBUTION"
    unit        = "s"

    labels {
      key        = "job"
      value_type = "STRING"
    }
  }

  bucket_options {
    exponential_buckets {
      num_finite_buckets = 12
      growth_factor      = 2
      scale              = 0.5
    }
  }
}
