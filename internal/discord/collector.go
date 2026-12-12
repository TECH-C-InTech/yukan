package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bwmarrin/discordgo"

	"yukan/internal/summary"
)

// Collector fetches recent messages from Discord.
type Collector struct {
	Session    *discordgo.Session
	FetchLimit int
	// MaxConcurrency controls how many channels are fetched in parallel.
	MaxConcurrency int
}

const (
	fallbackNoMessages = "過去24時間のメッセージはありません"
)

type skipReason int

const (
	notSkipped skipReason = iota
	skippedForbidden
	skippedNotFound
)

func skipReasonOf(err error) skipReason {
	var restErr *discordgo.RESTError
	if !errors.As(err, &restErr) || restErr.Response == nil {
		return notSkipped
	}
	switch restErr.Response.StatusCode {
	case http.StatusForbidden:
		return skippedForbidden
	case http.StatusNotFound:
		return skippedNotFound
	default:
		return notSkipped
	}
}

// Collect gathers messages from the target guild within the edition window.
func (c *Collector) Collect(ctx context.Context, guildID, botID string, edition summary.Edition) (summary.CollectorResult, error) {
	var empty summary.CollectorResult

	if guildID == "" {
		return empty, fmt.Errorf("guild id is required")
	}
	if c == nil || c.Session == nil {
		return empty, fmt.Errorf("discord session is not configured")
	}

	baseChannels, err := c.Session.GuildChannels(guildID)
	if err != nil {
		return empty, fmt.Errorf("チャンネル一覧の取得に失敗しました: %w", err)
	}

	var (
		channels    []*discordgo.Channel
		seen        = make(map[string]struct{})
		parentNames = make(map[string]string)
	)

	appendChannel := func(ch *discordgo.Channel) {
		if ch == nil {
			return
		}
		if _, exists := seen[ch.ID]; exists {
			return
		}
		seen[ch.ID] = struct{}{}
		channels = append(channels, ch)
	}

	for _, ch := range baseChannels {
		parentNames[ch.ID] = ch.Name
		appendChannel(ch)
	}

	activeThreads, err := c.Session.GuildThreadsActive(guildID)
	if err != nil {
		return empty, fmt.Errorf("アクティブなスレッド一覧の取得に失敗しました: %w", err)
	}
	if activeThreads != nil {
		for _, th := range activeThreads.Threads {
			appendChannel(th)
		}
	}

	for _, ch := range baseChannels {
		if !isThreadParentChannel(ch.Type) {
			continue
		}
		threads, err := c.Session.ThreadsArchived(ch.ID, nil, 100)
		if err != nil {
			if skipReasonOf(err) == notSkipped {
				return empty, fmt.Errorf("アーカイブ済みスレッド一覧の取得に失敗しました (channel=%s): %w", ch.ID, err)
			}
			slog.InfoContext(ctx, "skipped archived threads of an unreadable channel", "channel_id", ch.ID, "error", err)
			continue
		}
		if threads == nil {
			continue
		}
		for _, th := range threads.Threads {
			if th == nil || th.ThreadMetadata == nil {
				continue
			}
			if th.ThreadMetadata.ArchiveTimestamp.Before(edition.Start) {
				continue
			}
			appendChannel(th)
		}
	}

	memberNames := newNameCache()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make([]*summary.ChannelDigest, len(channels))
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex

	setErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	sem := make(chan struct{}, c.MaxConcurrency)
	var forbiddenCount, notFoundCount atomic.Int32

	for idx, ch := range channels {
		if ch == nil || !isTextChannel(ch.Type) {
			continue
		}

		wg.Add(1)
		go func(index int, channel *discordgo.Channel) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			digest, reason, err := c.collectChannel(ctx, guildID, botID, edition, channel, parentNames, memberNames)
			if err != nil {
				setErr(err)
				cancel()
				return
			}
			switch reason {
			case skippedForbidden:
				forbiddenCount.Add(1)
			case skippedNotFound:
				notFoundCount.Add(1)
			}
			if digest == nil {
				return
			}
			results[index] = digest
		}(idx, ch)
	}

	wg.Wait()

	if firstErr != nil {
		return empty, firstErr
	}

	var (
		digests            []summary.ChannelDigest
		totalCollectedMsgs int
	)

	for _, digest := range results {
		if digest == nil {
			continue
		}
		digests = append(digests, *digest)
		totalCollectedMsgs += len(digest.Messages)
	}

	fallback := fallbackMessage(totalCollectedMsgs)

	return summary.CollectorResult{
		Digests:          digests,
		FallbackText:     fallback,
		TotalMessages:    totalCollectedMsgs,
		SkippedForbidden: int(forbiddenCount.Load()),
		SkippedNotFound:  int(notFoundCount.Load()),
	}, nil
}

func fallbackMessage(total int) string {
	if total <= 0 {
		return fallbackNoMessages
	}
	return ""
}

func (c *Collector) collectChannel(ctx context.Context, guildID, botID string, edition summary.Edition, ch *discordgo.Channel, parentNames map[string]string, memberNames *nameCache) (*summary.ChannelDigest, skipReason, error) {
	displayName := channelDisplayName(ch, parentNames)

	collected := make([]summary.MessageDigest, 0, c.FetchLimit)
	beforeID := ""

	for {
		if ctx.Err() != nil {
			return nil, notSkipped, ctx.Err()
		}

		page, err := fetchMessages(ctx, c.Session, ch.ID, c.FetchLimit, beforeID, "")
		if err != nil {
			reason := skipReasonOf(err)
			if reason == notSkipped {
				return nil, notSkipped, fmt.Errorf("チャンネル %s のメッセージの取得に失敗しました: %w", ch.ID, err)
			}
			slog.InfoContext(ctx, "skipped an unreadable channel", "channel_id", ch.ID, "error", err)
			return nil, reason, nil
		}
		if len(page.ids) == 0 {
			break
		}

		reachedOlderThanWindow := false
		for _, msg := range page.messages {
			timestamp := msg.Timestamp
			if timestamp.Before(edition.Start) {
				reachedOlderThanWindow = true
				break
			}
			if !timestamp.Before(edition.End) {
				continue
			}

			if botID != "" && msg.Author != nil && msg.Author.ID == botID {
				continue
			}

			digest := summary.MessageDigest{
				Author:    resolveAuthor(c.Session, guildID, msg, memberNames),
				AvatarURL: userAvatarURL(msg.Author),
				Content:   extractContent(msg),
				Timestamp: timestamp,
				ChannelID: ch.ID,
				Link:      buildMessageLink(guildID, ch.ID, msg.ID),
			}

			collected = append(collected, digest)
		}

		if reachedOlderThanWindow || len(page.ids) < c.FetchLimit {
			break
		}

		beforeID = page.ids[len(page.ids)-1]
	}

	if len(collected) == 0 {
		return nil, notSkipped, nil
	}

	return &summary.ChannelDigest{Name: displayName, Messages: collected}, notSkipped, nil
}

func channelDisplayName(ch *discordgo.Channel, parentNames map[string]string) string {
	if ch == nil {
		return ""
	}
	if isThreadChannel(ch.Type) {
		if parent, ok := parentNames[ch.ParentID]; ok && parent != "" {
			return fmt.Sprintf("%s › %s", parent, ch.Name)
		}
	}
	return ch.Name
}

func resolveAuthor(session *discordgo.Session, guildID string, msg *discordgo.Message, cache *nameCache) string {
	const unknown = "Unknown"
	if msg == nil {
		return unknown
	}

	putAndReturn := func(userID, name string) string {
		if cache != nil && userID != "" && name != "" {
			cache.Set(userID, name)
		}
		return name
	}

	if name := displayNameFromMember(msg.Member); name != "" {
		uid := ""
		if msg.Author != nil {
			uid = msg.Author.ID
		}
		return putAndReturn(uid, name)
	}

	userID := ""
	if msg.Author != nil {
		userID = msg.Author.ID
	}

	if cache != nil && userID != "" {
		if cached, ok := cache.Get(userID); ok && cached != "" {
			return cached
		}
	}

	if session != nil && guildID != "" && userID != "" {
		if member, err := session.GuildMember(guildID, userID); err == nil {
			if name := displayNameFromMember(member); name != "" {
				return putAndReturn(userID, name)
			}
		}
	}

	if msg.Author != nil {
		if name := displayNameFromUser(msg.Author); name != "" {
			return putAndReturn(userID, name)
		}
	}

	if cache != nil && userID != "" {
		cache.Set(userID, unknown)
	}
	return unknown
}

type nameCache struct {
	mu   sync.RWMutex
	data map[string]string
}

func newNameCache() *nameCache {
	return &nameCache{data: make(map[string]string)}
}

func (c *nameCache) Get(key string) (string, bool) {
	if c == nil || key == "" {
		return "", false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	value, ok := c.data[key]
	return value, ok
}

func (c *nameCache) Set(key, value string) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	c.data[key] = value
	c.mu.Unlock()
}

func extractContent(msg *discordgo.Message) string {
	if msg == nil {
		return "(内容なし)"
	}

	content := msg.Content
	if content == "" && len(msg.Attachments) > 0 {
		attachmentNames := make([]string, len(msg.Attachments))
		for i, att := range msg.Attachments {
			attachmentNames[i] = att.Filename
		}
		content = fmt.Sprintf("(添付ファイルあり: %s)", strings.Join(attachmentNames, ", "))
	}
	if content == "" {
		content = "(内容なし)"
	}

	return sanitizeContent(content)
}
