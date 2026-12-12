package summary

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"yukan/internal/notifier"
	"yukan/internal/state"
)

var errNoHighlights = errors.New("no highlights to publish")

const (
	unlockTimeout   = 10 * time.Second
	reconcileMargin = time.Minute
	nonceLength     = 25
)

// Publisher は夕刊のメッセージの投稿と、投稿済みメッセージの取得を抽象化する。
type Publisher interface {
	Post(ctx context.Context, channelID, content string, embed *discordgo.MessageEmbed, nonce string) (messageID string, err error)
	PostedSince(ctx context.Context, channelID, authorID string, since time.Time) ([]*discordgo.Message, error)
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

// Run は夕刊を1回だけ投稿する。投稿済みなら何もせず、途中まで進んでいれば続きから再開する。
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

func (m outgoingMessage) nonce(key string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d", key, m.kind, m.index))
	return hex.EncodeToString(sum[:])[:nonceLength]
}

func (m outgoingMessage) matches(posted *discordgo.Message) bool {
	if m.embed == nil {
		return len(posted.Embeds) == 0 && strings.TrimSpace(posted.Content) == strings.TrimSpace(m.content)
	}
	if len(posted.Embeds) != 1 {
		return false
	}
	got := posted.Embeds[0]
	return strings.TrimSpace(got.Title) == strings.TrimSpace(m.embed.Title) &&
		strings.TrimSpace(got.Description) == strings.TrimSpace(m.embed.Description)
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

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) reconcile(ctx context.Context, req Request, record *state.Record, pending []outgoingMessage) ([]outgoingMessage, error) {
	if req.BotID == "" {
		return nil, fmt.Errorf("bot id is required to reconcile")
	}

	since := req.Edition.End
	if started := record.PostingStartedAt.Add(-reconcileMargin); started.After(since) {
		since = started
	}
	history, err := s.Publisher.PostedSince(ctx, req.ChannelID, req.BotID, since)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(history, func(a, b *discordgo.Message) int {
		return cmp.Or(cmp.Compare(len(a.ID), len(b.ID)), cmp.Compare(a.ID, b.ID))
	})

	taken := make(map[string]bool, len(record.Messages))
	for _, message := range record.Messages {
		taken[message.ID] = true
	}

	var missing []outgoingMessage
	for _, message := range pending {
		found := ""
		for _, posted := range history {
			if !taken[posted.ID] && message.matches(posted) {
				found = posted.ID
				break
			}
		}
		if found == "" {
			missing = append(missing, message)
			continue
		}
		taken[found] = true
		record.Messages = append(record.Messages, state.Message{Kind: message.kind, Index: message.index, ID: found})
	}
	return missing, nil
}

func (s *Service) deliver(ctx context.Context, req Request, key string, record *state.Record, generation int64) (int, error) {
	save := func() error {
		next, err := s.Store.Save(ctx, key, *record, generation)
		if err != nil {
			s.error(ctx, fmt.Sprintf("配信状態を保存できなかったため中断します (status=%s, %s)", record.Status, err))
			return err
		}
		generation = next
		return nil
	}

	pending := pendingMessages(*record)

	switch {
	case record.Status == state.StatusGenerated:
		record.Status = state.StatusPosting
		record.PostingStartedAt = s.now()
		if err := save(); err != nil {
			return 0, err
		}
	case len(pending) > 0:
		missing, err := s.reconcile(ctx, req, record, pending)
		if err != nil {
			s.error(ctx, fmt.Sprintf("前回の実行が投稿の途中で止まっていますが、チャンネルの履歴と照合できなかったため投稿しません (%s)", err))
			return 0, err
		}
		s.info(ctx, fmt.Sprintf("前回の実行が投稿の途中で止まっていたため、チャンネルの履歴と照合しました (投稿済みを確認=%d件, これから投稿=%d件)", len(pending)-len(missing), len(missing)))
		if len(missing) < len(pending) {
			if err := save(); err != nil {
				return 0, err
			}
		}
		pending = missing
	}

	posted := 0
	for _, message := range pending {
		id, err := s.Publisher.Post(ctx, req.ChannelID, message.content, message.embed, message.nonce(key))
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
