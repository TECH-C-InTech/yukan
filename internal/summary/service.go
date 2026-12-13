// Package summary は Discord メッセージの収集・要約・夕刊メッセージの組み立てを担う。
package summary

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"
	"unicode/utf8"

	"yukan/internal/notifier"
)

// MessageCollector は要約対象メッセージの収集を抽象化する (テストでフェイクを注入する)。
type MessageCollector interface {
	Collect(ctx context.Context, guildID, botID string, edition Edition) (CollectorResult, error)
}

// Service coordinates collectors, LLMs, and presenters to build summaries.
type Service struct {
	Collector  MessageCollector
	Summarizer Summarizer
	Publisher  Publisher
	Store      EditionStore
	Notifier   notifier.Notifier
	Config     Config

	// Oddity は info 通知に 👁️👁️ を添えるかを決める。nil なら 1/20 の乱数
	Oddity func() bool

	// Backoff はリトライ間隔を決める。nil なら指数バックオフ (テストでゼロを注入する)
	Backoff func(attempt int) time.Duration

	Now func() time.Time
}

// Generate produces a summary result for the target guild.
func (s *Service) Generate(ctx context.Context, req Request) (Result, error) {
	result := Result{WorkflowStart: time.Now()}

	if req.GuildID == "" {
		return result, fmt.Errorf("guild id is required")
	}
	if req.Edition.End.IsZero() {
		return result, fmt.Errorf("edition is required")
	}
	if s == nil || s.Collector == nil {
		return result, fmt.Errorf("collector is not configured")
	}

	workflowStart := result.WorkflowStart
	s.info(ctx, fmt.Sprintf("トリガー開始 (target=%s, 夕刊=%s)", req.TargetName, req.Edition.date()))
	s.info(ctx, "メッセージ取得開始")

	collectorResult, err := s.Collector.Collect(ctx, req.GuildID, req.BotID, req.Edition)
	if err != nil {
		s.error(ctx, fmt.Sprintf("メッセージ取得失敗 (%s)", err))
		return result, err
	}

	s.info(ctx, fmt.Sprintf("メッセージ取得終了 (チャンネル=%d, メッセージ=%d, 所要%s)", len(collectorResult.Digests), collectorResult.TotalMessages, formatDuration(time.Since(workflowStart))))
	if collectorResult.SkippedForbidden > 0 || collectorResult.SkippedNotFound > 0 {
		s.info(ctx, fmt.Sprintf("読めないチャンネルをスキップしました (権限がない=%d件, チャンネルが無い=%d件)", collectorResult.SkippedForbidden, collectorResult.SkippedNotFound))
	}

	finalMessage := collectorResult.FallbackText
	var highlights []Highlight

	if len(collectorResult.Digests) > 0 && s.Summarizer != nil {
		summaryCtx := ctx
		if summaryCtx == nil {
			summaryCtx = context.Background()
		}

		prompt := buildSummaryPrompt(collectorResult.Digests, s.Config.MaxHighlights, req.Edition.End.Sub(req.Edition.Start))
		if prompt == "" {
			s.info(ctx, "Gemini呼び出しスキップ (プロンプトなし)")
		} else {
			maxAttempts := s.Config.MaxAttempts
			var lastRawResponse string
			attempted := 0
			for attempt := 1; attempt <= maxAttempts && summaryCtx.Err() == nil; attempt++ {
				if attempt > 1 {
					backoff := s.Backoff
					if backoff == nil {
						backoff = retryBackoff
					}
					select {
					case <-time.After(backoff(attempt)):
					case <-summaryCtx.Done():
						continue
					}
				}
				s.info(ctx, fmt.Sprintf("Gemini呼び出し開始 (%d/%d)", attempt, maxAttempts))
				geminiStart := time.Now()
				raw, err := s.Summarizer.Summarize(summaryCtx, prompt)
				geminiElapsed := time.Since(geminiStart)
				s.info(ctx, fmt.Sprintf("Gemini呼び出し終了 (%d/%d, 所要%s)", attempt, maxAttempts, formatDuration(geminiElapsed)))
				slog.InfoContext(ctx, "gemini call finished", "attempt", attempt, "duration_seconds", geminiElapsed.Seconds(), "succeeded", err == nil)
				attempted = attempt
				if err != nil {
					lastRawResponse = err.Error()
					if isPermanent(err) {
						s.error(ctx, fmt.Sprintf("Geminiハイライト生成が失敗しました。やり直しても直らないエラーのため再試行しません (%d/%d)\n%s", attempt, maxAttempts, lastRawResponse))
						break
					}
					s.error(ctx, fmt.Sprintf("Geminiハイライト生成が失敗しました (%d/%d)\n%s", attempt, maxAttempts, lastRawResponse))
					continue
				}
				summaryHighlights, err := ParseHighlights(raw)
				if err != nil {
					lastRawResponse = raw
					s.error(ctx, fmt.Sprintf("Geminiハイライトの解析に失敗したため再試行します (%d/%d)\n%s", attempt, maxAttempts, raw))
					continue
				}
				highlights = summaryHighlights
				finalMessage = composeFinalMessage(highlights, collectorResult.FallbackText, s.Config.MessageCharBudget, req.Edition)
				slog.InfoContext(ctx, "gemini attempt succeeded", "attempt", attempt, "max_attempts", maxAttempts, "highlights", len(highlights))
				break
			}
			if len(highlights) == 0 {
				message := fmt.Sprintf("Geminiハイライト生成が%d回失敗しました", attempted)
				if raw := strings.TrimSpace(lastRawResponse); raw != "" {
					message = fmt.Sprintf("%s\n%s", message, raw)
				}
				s.error(ctx, message)
			}
		}
	} else {
		s.info(ctx, fmt.Sprintf("Gemini呼び出しスキップ (メッセージ=%d)", collectorResult.TotalMessages))
	}

	s.info(ctx, fmt.Sprintf("結果生成完了 (ハイライト=%d)", len(highlights)))

	finalMessage = strings.TrimSpace(finalMessage)
	if finalMessage == "" {
		finalMessage = strings.TrimSpace(collectorResult.FallbackText)
	}
	if finalMessage != "" {
		finalMessage = truncateRunes(finalMessage, s.Config.MessageCharBudget)
	}

	content, embeds := BuildSummaryMessage(finalMessage, highlights, collectorResult.Digests)

	result.Content = content
	result.Embeds = embeds
	result.Highlights = highlights
	result.MessageCount = collectorResult.TotalMessages
	result.Publishable = len(embeds) > 0

	s.info(ctx, fmt.Sprintf("出力準備完了 (文字数=%d, 累計%s)", utf8.RuneCountInString(result.Content), formatDuration(time.Since(workflowStart))))

	return result, nil
}

// info はログ (Cloud Logging) と運用者向け Discord 通知の両方に流す。
func (s *Service) info(ctx context.Context, message string) {
	slog.InfoContext(ctx, message)
	if s != nil && s.Notifier != nil {
		s.Notifier.Info(ctx, message)

		oddity := s.Oddity
		if oddity == nil {
			oddity = defaultOddity
		}
		if oddity() {
			s.Notifier.Info(ctx, "👁️👁️")
		}
	}
}

func isPermanent(err error) bool {
	var permanent interface{ Permanent() bool }
	return errors.As(err, &permanent) && permanent.Permanent()
}

// retryBackoff は 2 回目以降のリトライ間隔 (指数バックオフ + ジッター) を返す。
func retryBackoff(attempt int) time.Duration {
	base := 2 * time.Second << (attempt - 2) // 2s, 4s, 8s, ...
	if base > 30*time.Second {
		base = 30 * time.Second
	}
	jitter := time.Duration(rand.Int64N(int64(base / 4))) //nolint:gosec // リトライ分散用の乱数で暗号用途ではない
	return base + jitter
}

func defaultOddity() bool {
	return rand.IntN(20) == 0 //nolint:gosec // 演出用の乱数で暗号用途ではない
}

func (s *Service) error(ctx context.Context, message string) {
	slog.ErrorContext(ctx, message)
	if s != nil && s.Notifier != nil {
		s.Notifier.Error(ctx, message)
	}
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}
