package discord

import (
	"context"
	"fmt"

	"github.com/bwmarrin/discordgo"
)

// Publisher は夕刊メッセージの Discord への投稿を担う。
type Publisher struct {
	Session *discordgo.Session
}

// Post は本文または embed 1件のメッセージを投稿し、メッセージ ID を返す。
func (p *Publisher) Post(ctx context.Context, channelID, content string, embed *discordgo.MessageEmbed) (string, error) {
	if p == nil || p.Session == nil {
		return "", fmt.Errorf("publisher is not configured")
	}
	message := &discordgo.MessageSend{Content: content}
	if embed != nil {
		message.Embeds = []*discordgo.MessageEmbed{embed}
	}
	posted, err := p.Session.ChannelMessageSendComplex(channelID, message, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("failed to post message: %w", err)
	}
	return posted.ID, nil
}
