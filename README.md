# Yukan

Yukan は Discord サーバー内の 24 時間分 (前日 19:00〜当日 19:00、JST) のメッセージを収集し、Gemini API を使って夕刊ダイジェストを生成・投稿する自動化ボットです。  
Cloud Run Jobs として1回実行するごとに、決まったチャンネルへハイライトを届けて終了します。

## アーキテクチャ概要
```
Cloud Scheduler ──► Cloud Run Job (1回実行して終了)
                               │
                               ▼
                  summary.Service
                    ├─ collector (Discord API)
                    ├─ prompt builder
                    ├─ Gemini client
                    └─ presenter (embeds, fallback)
                               │
                               ├─ notifier (Discord log)
                               └─ Discord投稿
```

## セットアップ
1. [mise](https://mise.jdx.dev/) を用意し、`mise install` で Go と aqua を、`aqua i` で開発用 CLI ツールをインストールします。
2. Discord Bot Token・Gemini API Key を取得し、Secret Manager などに保存します。
3. 環境変数を設定してローカルで実行します(`.env` ファイルの自動読み込みは無いため、`export` するか direnv などを利用してください):
   ```bash
   export DISCORD_BOT_TOKEN=xxxx
   export GEMINI_API_KEY=yyyy
   export YUKAN_STATE_BUCKET=yukan-discord-bot-editions
   gcloud auth application-default login
   make run
   ```
   `make run` は dev ターゲット向けの夕刊を1回投稿して終了します。ターゲットは `-target` 引数で指定し、省略すると `YUKAN_DEFAULT_TARGET` を使います。
4. 投稿したら終了コード 0、失敗したら 1 で終わります。対象期間のメッセージが0件のときは投稿せず 0 で終わります。

## 夕刊の日付と集計期間
夕刊は「直近に過ぎた 19:00 (JST)」を締めとし、そこまでの 24 時間を集計します。いつ実行しても同じ期間になります。

| 実行した時刻 (JST) | 対象の夕刊 |
| --- | --- |
| 19:00 以降 | 当日の夕刊 (前日 19:00〜当日 19:00) |
| 19:00 より前 | 前日の夕刊 (前々日 19:00〜前日 19:00) |

## 配信状態
その日の夕刊をどこまで処理したかを Cloud Storage に保存し、何回実行しても投稿が1回になるようにしています。

| 実行開始時の状態 | 動き |
| --- | --- |
| なし / `pending` (未着手) | 収集 → 要約 → 投稿 |
| `generated` (要約済み) | Gemini を呼ばず、保存した要約で投稿する |
| `posting` (投稿の途中) | チャンネルの履歴と照合し、記録が無い分のうち投稿済みのものは記録だけして、足りない分だけを投稿する。履歴を取得できなければ投稿せず失敗として終了し、ログチャンネルに通知する |
| `posted` (投稿済み) | 何もせず正常終了する |
| 他の実行がロックを持っている | 何もせず正常終了する |

- 状態は `editions/{target}/{日付}.json`、ロックは `locks/{target}/{日付}` に置きます。ロックは20分で期限が切れます
- dev ターゲットは `state_per_execution` が `true` で、実行ごとに別の状態を使います (何回でも投稿される)
- 投稿には、状態のキーとメッセージの番号から作った `nonce` を付けます。数分以内に同じメッセージを送り直しても、Discord が重複を防ぎます
- 照合では、Bot 自身が投稿を始めた後に投稿した、内容が一致するメッセージを「投稿済み」と見なします。記録済みのメッセージが消されていても、投稿し直しません
- バケットに繋がらないときは投稿しません。止まったときの直し方は [infra/README.md](infra/README.md) を参照

## 遅れたときの動き
19:00 に投稿できなかった夕刊は、次の起動でやり直します。

| 時刻 (JST) | 動き |
| --- | --- |
| 19:10 以降の起動で、まだ投稿されていない | ログチャンネルに「配信が遅れています」と通知する (1回だけ) |
| 19:10 以降に投稿できた | 夕刊の見出しに「※ 通常より遅れて配信しました」と添え、ログチャンネルに「遅れて配信しました」と通知する |
| 23:00 以降の実行が失敗した | ログチャンネルに「配信できませんでした」と通知する (1回だけ) |

`state_per_execution` が `true` のターゲット (dev) は、定時の配信ではないので遅れを判定しません。

## 主要環境変数
| 変数 | 必須 | 説明 |
| --- | --- | --- |
| `DISCORD_BOT_TOKEN` | ✅ | Discord Bot のトークン |
| `GEMINI_API_KEY` | ✅ | Gemini API キー |
| `GEMINI_MODEL` |  | 使用するモデル (例: `gemini-2.5-flash`) |
| `YUKAN_LOG_CHANNEL_ID` |  | ログ通知先 Discord チャンネル ID |
| `YUKAN_STATE_BUCKET` | ✅ | 配信状態を保存する Cloud Storage のバケット名 |
| `YUKAN_DEFAULT_TARGET` |  | `-target` 省略時に使うターゲット名 (既定: `prod`) |
| `YUKAN_SUMMARY_TARGETS` | ✅ | `{"prod":{"guild_id":"...","channel_id":"..."},"dev":{...,"state_per_execution":true}}` の JSON (本番値は `infra/` の Terraform が注入) |
| `YUKAN_SUMMARY_LOOKBACK_HOURS` |  | 集計期間の長さ。締めの 19:00 から何時間さかのぼるか (既定 24) |
| `YUKAN_SUMMARY_FETCH_LIMIT` |  | チャンネルごとのページングサイズ (既定 100) |
| `YUKAN_SUMMARY_MESSAGE_BUDGET` |  | 見出しメッセージ最大文字数 (既定 1800) |
| `YUKAN_SUMMARY_MAX_HIGHLIGHTS` |  | Gemini に要求する最大ハイライト数 (既定 3) |
| `YUKAN_SUMMARY_MAX_ATTEMPTS` |  | Gemini 呼び出しリトライ回数 (既定 5) |
| `YUKAN_SUMMARY_MAX_CONCURRENCY` |  | チャンネル収集の並列数 |

## デプロイ
デプロイは GitHub Actions で行います。手元からの `make deploy` は廃止しました。

- main にマージすると `deploy` ワークフローが次の順に動きます
  1. `smoke-test`: SHA タグ付きイメージをビルドし、stg Job (`discord-yukan-stg`) のイメージを更新して実行します。dev ターゲットに夕刊が1回投稿されます
  2. `deploy-prod`: `smoke-test` が成功したときだけ、本番 Job (`discord-yukan`) のイメージを更新します
- `smoke-test` が失敗したときは本番 Job は前のイメージのままです。Gemini の障害など、コード以外が原因なら復旧後に `deploy` を再実行します
- `infra/**` や `.github/**`、Markdown だけの変更ではデプロイは動きません。必要なら `workflow_dispatch` で手動実行します
- 不具合時は直前の SHA タグのイメージで `gcloud run jobs update discord-yukan --image <IMAGE>` を実行して戻します
- 本番の前に確かめたい場合は、stg Job を実行すると dev ターゲットに投稿されます (手順は [infra/README.md](infra/README.md) を参照)

インフラ (Cloud Run Jobs / Scheduler / IAM / Secret Manager) は `infra/` の Terraform + tfaction で管理しています。詳細は [infra/README.md](infra/README.md) を参照。

## フロー図

```mermaid
flowchart LR
    subgraph gcp [GCP Project]
        SM[Secret Manager]
        AR[Artifact Registry]
        Job[Cloud Run Job]
        Sched[Cloud Scheduler]
    end

    GHA[GitHub Actions]

    subgraph external [外部]
        Discord[Discord API]
        GeminiAPI[Gemini API]
    end

    GHA -->|build / push| AR
    GHA -->|jobs update| Job
    AR --> Job
    SM --> Job
    Sched -->|jobs:run 19:00 JST| Job
    Job --> Discord
    Job --> GeminiAPI
```