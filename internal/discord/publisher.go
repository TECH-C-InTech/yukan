package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	discordEpochMillis = 1420070400000
	historyPageSize    = 100
	maxHistoryPages    = 10
)

// Publisher は夕刊メッセージの Discord への投稿を担う。
type Publisher struct {
	Session *discordgo.Session
}

type messagePayload struct {
	Content      string                    `json:"content,omitempty"`
	Embeds       []*discordgo.MessageEmbed `json:"embeds,omitempty"`
	Nonce        string                    `json:"nonce"`
	EnforceNonce bool                      `json:"enforce_nonce"`
}

// Post は本文または embed 1件のメッセージを nonce 付きで投稿し、メッセージ ID を返す。
func (p *Publisher) Post(ctx context.Context, channelID, content string, embed *discordgo.MessageEmbed, nonce string) (string, error) {
	if p == nil || p.Session == nil {
		return "", fmt.Errorf("publisher is not configured")
	}
	payload := messagePayload{Content: content, Nonce: nonce, EnforceNonce: true}
	if embed != nil {
		payload.Embeds = []*discordgo.MessageEmbed{embed}
	}

	endpoint := discordgo.EndpointChannelMessages(channelID)
	var body []byte
	err := retry(ctx, postAttempts, postBackoff, func() error {
		var err error
		body, err = p.Session.RequestWithBucketID(http.MethodPost, endpoint, payload, endpoint, discordgo.WithContext(ctx), discordgo.WithRestRetries(0))
		return err
	})
	if err != nil {
		return "", fmt.Errorf("failed to post message: %w", err)
	}
	var posted discordgo.Message
	if err := json.Unmarshal(body, &posted); err != nil {
		return "", fmt.Errorf("failed to decode posted message: %w", err)
	}
	if posted.ID == "" {
		return "", fmt.Errorf("posted message has no id")
	}
	return posted.ID, nil
}

// PostedSince は since 以降に authorID がチャンネルへ投稿したメッセージを返す。
func (p *Publisher) PostedSince(ctx context.Context, channelID, authorID string, since time.Time) ([]*discordgo.Message, error) {
	if p == nil || p.Session == nil {
		return nil, fmt.Errorf("publisher is not configured")
	}

	after := snowflakeAt(since)
	var posted []*discordgo.Message
	for range maxHistoryPages {
		page, err := fetchMessages(ctx, p.Session, channelID, historyPageSize, "", strconv.FormatUint(after, 10))
		if err != nil {
			return nil, fmt.Errorf("failed to fetch channel history: %w", err)
		}
		for _, rawID := range page.ids {
			id, err := strconv.ParseUint(rawID, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("unexpected message id %q: %w", rawID, err)
			}
			after = max(after, id)
		}
		for _, message := range page.messages {
			if message.Author != nil && message.Author.ID == authorID {
				posted = append(posted, message)
			}
		}
		if len(page.ids) < historyPageSize {
			return posted, nil
		}
	}
	return nil, fmt.Errorf("more than %d messages since %s; cannot reconcile", maxHistoryPages*historyPageSize, since.Format(time.RFC3339))
}

func snowflakeAt(t time.Time) uint64 {
	millis := t.UnixMilli() - discordEpochMillis
	if millis < 0 {
		return 0
	}
	return uint64(millis) << 22
}
