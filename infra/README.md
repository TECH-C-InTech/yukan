# infra

yukan の GCP インフラ (Cloud Run Jobs / Cloud Scheduler / Cloud Storage / Secret Manager / Artifact Registry / IAM / WIF) を Terraform で管理する。

## 運用フロー

- **PR を出す** → `terraform-plan` ワークフローが plan を実行し、tfcmt が結果を PR コメントに貼る
- **main にマージ** → `terraform-apply` ワークフローが自動 apply する
- ローカルからの `terraform apply` はブートストラップ時以外は原則行わない

## 構成の要点

| 項目 | 内容 |
| --- | --- |
| state | `gs://yukan-discord-bot-tfstate` (バージョニング有効、**手動作成・Terraform 管理外**) |
| 認証 | GitHub Actions → WIF (`github` プール)。`TECH-C-InTech/yukan` 以外のリポジトリは attribute_condition で拒否。plan SA はこのリポジトリのどの ref からでも、deployer と apply の SA は `refs/heads/main` からだけなりすませる |
| SA 分離 | plan: `yukan-tfaction-plan@` (viewer + バケットの設定と権限の読み取り) / apply: `yukan-tfaction-apply@` (editor + projectIamAdmin + storage.admin など) / CD: `yukan-deployer@` / ランタイム: `yukan-run@` (シークレットの参照と、状態用バケットの読み書きのみ) / Scheduler: `yukan-scheduler@` |
| Cloud Run Jobs | `discord-yukan` (prod ターゲット) + `discord-yukan-stg` (dev ターゲット)。`max_retries = 0`、`timeout = 900s`。イメージは CD が `jobs update` で更新し、Terraform は無視する |
| Scheduler | `yukan-daily-summary` が 19:00・19:10・19:30 JST に、`yukan-daily-summary-retry` が 20:00・21:00・22:00・23:00 JST に `discord-yukan` を起動する。投稿済みなら何もせず終わるので、19:00 に失敗した日だけ後の起動がやり直しになる。23:00 が最後の1回で、失敗したら断念として通知する。`yukan-daily-summary-stg` は一時停止したまま置き、起動経路の確認に使う。どれも `yukan-scheduler@` の OAuth アクセストークンで `jobs:run` を呼ぶ |
| Cloud Storage | `yukan-discord-bot-editions` に夕刊の配信状態を保存する。非公開 (公開アクセス防止を強制)、90日で削除。オブジェクトを読み書きできるのは `yukan-run@` とプロジェクトのオーナーだけ (バケット作成時に付く閲覧者・編集者向けの既定の権限は、authoritative な policy で外している) |
| 監視 | Cloud Monitoring が、本番 Job の実行の失敗と、Scheduler のエラーをメールで通知する。通知先のアドレスは GitHub Actions の Secrets の `ALERT_EMAIL` から渡す (リポジトリには書かない)。Gemini の応答時間は、ログベースの指標 `yukan/gemini_duration_seconds` に残す |
| invoker | Job の `roles/run.invoker` は `yukan-scheduler@` のみ (authoritative binding)。手動実行はプロジェクトのオーナー権限で行う |

## stg Job の手動実行

stg Job を実行すると、夕刊は dev ターゲットに投稿される。

```bash
gcloud run jobs execute discord-yukan-stg --region asia-northeast1 --project yukan-discord-bot --wait
```

Scheduler からの起動経路まで確かめたいときは、stg の Scheduler を使う。一時停止中は手動実行もできないため、再開 → 実行 → 一時停止の順に行う:

```bash
gcloud scheduler jobs resume yukan-daily-summary-stg --location asia-northeast1 --project yukan-discord-bot
gcloud scheduler jobs run yukan-daily-summary-stg --location asia-northeast1 --project yukan-discord-bot
gcloud scheduler jobs pause yukan-daily-summary-stg --location asia-northeast1 --project yukan-discord-bot
```

## 通知が来たとき

| 通知 | 届く場所 | 意味と対応 |
| --- | --- | --- |
| 「配信が遅れています」 | Discord のログチャンネル | 19:10 を過ぎても投稿できていない。19:30 と、20:00〜23:00 の毎時に自動でやり直すので、まずは待つ。直前のエラーの通知で原因 (Gemini、Discord、Cloud Storage) を確かめる |
| 「遅れて配信しました」 | Discord のログチャンネル | 自動で回復した。対応は不要。原因だけ確かめておく |
| 「配信できませんでした」 | Discord のログチャンネル | 23:00 の最後の実行も失敗した。原因を直してから `gcloud run jobs execute discord-yukan --region asia-northeast1 --project yukan-discord-bot --wait` で手動実行する。翌日の 19:00 より前なら、その日の夕刊として投稿される |
| 「本番 Job の実行が失敗した」 | メール | Job が失敗で終わった (メモリ不足やタイムアウトで強制終了された場合も含む)。Cloud Run の実行のログを見る。23:00 までは、次の起動で自動でやり直す |
| 「Scheduler が Job を起動できなかった」 | メール | Job が起動していないので、Discord には何も出ない。Scheduler のログでエラーを確かめる (権限、宛先の誤り)。直るまでは上のコマンドで手動実行する |

Scheduler そのものが止まっている場合 (一時停止、削除) は、どの通知も届かない。Scheduler は Terraform で管理しているので、`terraform plan` に差分が出ていないかで確かめる。

## 配信状態の確認と直し方

```bash
gcloud storage cat gs://yukan-discord-bot-editions/editions/prod/<YYYY-MM-DD>.json
gcloud storage ls gs://yukan-discord-bot-editions/locks/prod/
```

| 起きたこと | 直し方 |
| --- | --- |
| `posting` のまま止まった | 次の実行がチャンネルの履歴と照合して、足りない分だけ投稿する。待てないときは Job を手動実行する |
| 「チャンネルの履歴と照合できなかった」と通知された | Discord の障害や権限 (メッセージ履歴の閲覧) を確かめてから Job を手動実行する。それでも直らなければ、夕刊チャンネルを見て、全部投稿されていれば状態の `status` を `posted` に書き換えて上書きする |
| ロックが残っていて実行が何もしない | 20分待てば次の実行が奪う。急ぐときは、実行中の execution が無いことを確かめてからロックのオブジェクトを消す |

状態を書き換えるときは、手元に保存して編集し、`gcloud storage cp` で上書きする。

## ロールバック

**1日に複数回の起動は、配信状態を使うコード (#62 以降) とセットでしか使えない。** 状態を知らない古いイメージが何度も起動されると、起動のたびに投稿する。

| 戻したいもの | やること |
| --- | --- |
| やり直しの起動だけをやめる | `yukan-daily-summary` の `schedule` を `0 19 * * *` に戻し、`yukan-daily-summary-retry` を消す PR を出す。急ぐときは、先に `gcloud scheduler jobs pause yukan-daily-summary-retry` で一時停止する (19:10 と 19:30 の起動は残る) |
| アプリを #62 より前のイメージに戻す | **先に** Scheduler を上のとおり戻してから、イメージを戻す |
| アプリを #62 以降のイメージに戻す | イメージだけ戻せばよい |

アプリの不具合時は、Job のイメージを直前の SHA タグに戻す。イメージのタグは main のマージコミットの SHA (フル桁) なので、今のイメージを確かめてから、その1つ前にデプロイされたマージコミットを選ぶ:

```bash
gcloud run jobs describe discord-yukan --region asia-northeast1 --project yukan-discord-bot --format='value(spec.template.spec.template.spec.containers[0].image)'
gcloud artifacts docker images list asia-northeast1-docker.pkg.dev/yukan-discord-bot/yukan-bot/discord-yukan --include-tags --filter='tags:*' --sort-by=~UPDATE_TIME --limit 5 --format='table(tags,updateTime)'
gcloud run jobs update discord-yukan --image asia-northeast1-docker.pkg.dev/yukan-discord-bot/yukan-bot/discord-yukan:<SHA> --region asia-northeast1 --project yukan-discord-bot
```

その日の夕刊が出ていなければ、戻した後に `gcloud run jobs execute discord-yukan --region asia-northeast1 --project yukan-discord-bot --wait` で手動実行する。

インフラは該当 PR を revert してマージすれば tfaction が逆向きに apply する。

## ブートストラップ (再構築時のみ)

1. state バケット作成: `gcloud storage buckets create gs://yukan-discord-bot-tfstate --location asia-northeast1 --uniform-bucket-level-access` + バージョニング有効化
2. `terraform init`
3. 既存リソースがあれば import (再作成させない):
   ```bash
   terraform import google_artifact_registry_repository.yukan projects/yukan-discord-bot/locations/asia-northeast1/repositories/yukan-bot
   terraform import google_secret_manager_secret.discord_bot_token projects/yukan-discord-bot/secrets/discord-bot-token
   terraform import google_secret_manager_secret.gemini_api_key projects/yukan-discord-bot/secrets/gemini-api-key
   terraform import 'google_cloud_run_v2_job.yukan["prod"]' projects/yukan-discord-bot/locations/asia-northeast1/jobs/discord-yukan
   terraform import 'google_cloud_run_v2_job.yukan["stg"]' projects/yukan-discord-bot/locations/asia-northeast1/jobs/discord-yukan-stg
   ```
4. `terraform plan` が意図した差分だけになるまで調整 → apply
5. シークレットの値は Terraform 管理外。投入は `gcloud secrets versions add`

## ハマりどころメモ (tfaction)

- 各 working directory に `tfaction.yaml` (マーカー) が必要
- `target_groups[].working_directory` は末尾スラッシュなしで書く
- tfaction v2 は GCP 認証を自動実行しない → setup の outputs を使って `google-github-actions/auth` を挟む
- action 名は `plan` / `apply`
- `available_providers` に使用プロバイダの登録が必要
- `.terraform.lock.hcl` は `terraform providers lock -platform=...` で全プラットフォーム分をコミットしておく (CI からの push 権限が不要になる)
- **plan ワークフローの完了前にマージしない** — apply は PR の plan 結果 (Artifact) をそのまま適用するため、plan 未完了でマージすると `Artifact not found` で落ちる。必須チェックの `plan-status` が plan の完了を待つ (plan が要らない PR では skipped を成功として返す)
- 作成に失敗して tainted になった Cloud Run サービスは `deletion_protection` の鶏卵問題で replace できない → `terraform untaint` して in-place 更新に切り替える
- **インフラの PR は1本ずつマージし、apply の完了を待ってから次の PR を Update branch する** — apply は PR で作った plan をそのまま適用するため、main が先に進んだ古い plan は stale として拒否される。アプリだけの PR はこの制限なくマージしてよい
- plan と apply が同時に走っても、`-lock-timeout=10m` で state のロックが空くのを待つ
- WIF のなりすまし権限を変えると apply SA 自身が使えなくなり得る。壊したときはプロジェクトのオーナーがローカルから `terraform apply` して直す
- apply SA へのロール付与とそのロールを使う操作を同じ apply に入れると IAM 伝播ラグで失敗する → 次の PR で再適用すれば通る
