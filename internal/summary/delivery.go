package summary

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"yukan/internal/notifier"
	"yukan/internal/state"
)

var (
	errNoHighlights      = errors.New("no highlights to publish")
	errPostingIncomplete = errors.New("previous execution stopped while posting")
)

const unlockTimeout = 10 * time.Second

// Publisher は夕刊のメッセージ1件の投稿を抽象化する。
type Publisher interface {
	Post(ctx context.Context, channelID, content string, embed *discordgo.MessageEmbed) (messageID string, err error)
}

// EditionStore は夕刊の配信状態とロックの保存先を抽象化する。
type EditionStore interface {
	Lock(ctx context.Context, key string) (unlock func(context.Context) error, ok bool, err error)
	Load(ctx context.Context, key string) (record *state.Record, generation int64, err error)
	Save(ctx context.Context, key string, record state.Record, generation int64) (int64, error)
}

func (r Request) stateKey() string {
	key := r.TargetName + "/" + r.Edition.date()
	if r.RunID != "" {
		key += "/" + r.RunID
	}
	return key
}

// Run は夕刊を1回だけ投稿する。投稿済みなら何もせず、要約済みなら保存した要約から再開する。
func (s *Service) Run(ctx context.Context, req Request) (Result, error) {
	ctx = notifier.WithTarget(ctx, req.TargetName)
	result := Result{WorkflowStart: time.Now()}

	if s.Store == nil {
		return result, fmt.Errorf("state store is not configured")
	}
	if s.Publisher == nil {
		return result, fmt.Errorf("publisher is not configured")
	}
	if req.Edition.End.IsZero() {
		return result, fmt.Errorf("edition is required")
	}

	key := req.stateKey()
	unlock, ok, err := s.Store.Lock(ctx, key)
	if err != nil {
		s.error(ctx, fmt.Sprintf("配信状態のロックを取れなかったため投稿しません (%s)", err))
		return result, err
	}
	if !ok {
		slog.InfoContext(ctx, "another execution holds the lock; nothing to do", "key", key)
		return result, nil
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
		defer cancel()
		if err := unlock(unlockCtx); err != nil {
			slog.ErrorContext(ctx, "failed to release lock", "key", key, "error", err)
		}
	}()

	record, generation, err := s.Store.Load(ctx, key)
	if err != nil {
		s.error(ctx, fmt.Sprintf("配信状態を読めなかったため投稿しません (%s)", err))
		return result, err
	}

	if record == nil {
		result, err = s.Generate(ctx, req)
		if err != nil {
			return result, err
		}
		if !result.Publishable {
			if result.MessageCount == 0 {
				s.info(ctx, fmt.Sprintf("対象期間のメッセージが無いため投稿しません (target=%s)", req.TargetName))
				return result, nil
			}
			s.error(ctx, fmt.Sprintf("ハイライトが無いため投稿しませんでした (target=%s channel=%s)", req.TargetName, req.ChannelID))
			return result, errNoHighlights
		}
		record = &state.Record{
			Status:  state.StatusGenerated,
			Summary: state.Summary{Content: strings.TrimSpace(result.Content), Embeds: result.Embeds},
		}
		generation, err = s.Store.Save(ctx, key, *record, 0)
		if err != nil {
			s.error(ctx, fmt.Sprintf("要約を保存できなかったため投稿しません (%s)", err))
			return result, err
		}
	}

	switch record.Status {
	case state.StatusPosted:
		slog.InfoContext(ctx, "edition already posted; nothing to do", "key", key)
		return result, nil
	case state.StatusGenerated, state.StatusPosting:
	default:
		s.error(ctx, fmt.Sprintf("配信状態が不明な値のため投稿しません (status=%s)", record.Status))
		return result, fmt.Errorf("unknown edition status %q", record.Status)
	}

	posted, err := s.deliver(ctx, req, key, record, generation)
	if err != nil {
		return result, err
	}
	result.Posted = true
	s.info(ctx, fmt.Sprintf("出力送信完了 (target=%s channel=%s, 今回の投稿=%d件, 累計%s)", req.TargetName, req.ChannelID, posted, formatDuration(time.Since(result.WorkflowStart))))
	return result, nil
}

type outgoingMessage struct {
	kind    string
	index   int
	content string
	embed   *discordgo.MessageEmbed
}

func pendingMessages(record state.Record) []outgoingMessage {
	recorded := make(map[string]bool, len(record.Messages))
	for _, message := range record.Messages {
		recorded[fmt.Sprintf("%s/%d", message.Kind, message.Index)] = true
	}

	var pending []outgoingMessage
	if record.Summary.Content != "" && !recorded[state.KindHeader+"/0"] {
		pending = append(pending, outgoingMessage{kind: state.KindHeader, content: record.Summary.Content})
	}
	for index, embed := range record.Summary.Embeds {
		if embed == nil || recorded[fmt.Sprintf("%s/%d", state.KindEmbed, index)] {
			continue
		}
		pending = append(pending, outgoingMessage{kind: state.KindEmbed, index: index, embed: embed})
	}
	return pending
}

func (s *Service) deliver(ctx context.Context, req Request, key string, record *state.Record, generation int64) (int, error) {
	pending := pendingMessages(*record)

	if record.Status == state.StatusPosting && len(pending) > 0 {
		s.error(ctx, fmt.Sprintf("前回の実行が投稿の途中で止まっています。どこまで投稿できたか分からないため投稿しません (記録済み=%d件, 未記録=%d件, target=%s channel=%s)", len(record.Messages), len(pending), req.TargetName, req.ChannelID))
		return 0, errPostingIncomplete
	}

	save := func() error {
		next, err := s.Store.Save(ctx, key, *record, generation)
		if err != nil {
			s.error(ctx, fmt.Sprintf("配信状態を保存できなかったため中断します (status=%s, %s)", record.Status, err))
			return err
		}
		generation = next
		return nil
	}

	if record.Status == state.StatusGenerated {
		record.Status = state.StatusPosting
		if err := save(); err != nil {
			return 0, err
		}
	}

	posted := 0
	for _, message := range pending {
		id, err := s.Publisher.Post(ctx, req.ChannelID, message.content, message.embed)
		if err != nil {
			s.error(ctx, fmt.Sprintf("夕刊の投稿に失敗しました (%s)", err))
			return posted, err
		}
		posted++
		record.Messages = append(record.Messages, state.Message{Kind: message.kind, Index: message.index, ID: id})
		if err := save(); err != nil {
			return posted, err
		}
	}

	record.Status = state.StatusPosted
	if err := save(); err != nil {
		return posted, err
	}
	return posted, nil
}
