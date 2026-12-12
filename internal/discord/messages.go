package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/bwmarrin/discordgo"
)

type messagePage struct {
	messages []*discordgo.Message
	ids      []string
}

func fetchMessages(ctx context.Context, session *discordgo.Session, channelID string, limit int, beforeID, afterID string) (messagePage, error) {
	endpoint := discordgo.EndpointChannelMessages(channelID)
	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	if beforeID != "" {
		query.Set("before", beforeID)
	}
	if afterID != "" {
		query.Set("after", afterID)
	}

	body, err := session.RequestWithBucketID(http.MethodGet, endpoint+"?"+query.Encode(), nil, endpoint, discordgo.WithContext(ctx))
	if err != nil {
		return messagePage{}, err
	}

	var raws []json.RawMessage
	if err := json.Unmarshal(body, &raws); err != nil {
		return messagePage{}, fmt.Errorf("failed to decode message list: %w", err)
	}

	page := messagePage{ids: make([]string, 0, len(raws))}
	for _, raw := range raws {
		var head struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &head); err != nil || head.ID == "" {
			return messagePage{}, fmt.Errorf("message without id in channel %s", channelID)
		}
		page.ids = append(page.ids, head.ID)

		message, err := decodeMessage(raw)
		if err != nil {
			slog.WarnContext(ctx, "skipped a message that could not be decoded", "channel_id", channelID, "message_id", head.ID, "error", err)
			continue
		}
		page.messages = append(page.messages, message)
	}
	return page, nil
}

func decodeMessage(raw json.RawMessage) (*discordgo.Message, error) {
	var message discordgo.Message
	firstErr := json.Unmarshal(raw, &message)
	if firstErr == nil {
		return &message, nil
	}

	stripped, err := stripComponents(raw)
	if err != nil {
		return nil, firstErr
	}
	var retried discordgo.Message
	if err := json.Unmarshal(stripped, &retried); err != nil {
		return nil, firstErr
	}
	return &retried, nil
}

func stripComponents(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	removeKey(value, "components")
	return json.Marshal(value)
}

func removeKey(value any, key string) {
	switch typed := value.(type) {
	case map[string]any:
		delete(typed, key)
		for _, child := range typed {
			removeKey(child, key)
		}
	case []any:
		for _, child := range typed {
			removeKey(child, key)
		}
	}
}
