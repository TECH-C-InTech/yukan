// yukan は Discord サーバーの1日を Gemini で要約して夕刊として投稿するボット。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"cloud.google.com/go/storage"
	"github.com/bwmarrin/discordgo"

	"yukan/internal/config"
	"yukan/internal/discord"
	"yukan/internal/gemini"
	"yukan/internal/logging"
	"yukan/internal/notifier"
	"yukan/internal/state"
	"yukan/internal/summary"
)

const lockTTL = 20 * time.Minute

func main() {
	slog.SetDefault(slog.New(logging.NewHandler()))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		slog.Error("daily summary failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("yukan", flag.ContinueOnError)
	targetFlag := flags.String("target", "", "投稿先のターゲット名 (省略時は YUKAN_DEFAULT_TARGET)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config load failed: %w", err)
	}

	session, err := discordgo.New("Bot " + cfg.DiscordToken)
	if err != nil {
		return fmt.Errorf("failed to create Discord session: %w", err)
	}

	botID, err := discord.BotUserID(session)
	if err != nil {
		return err
	}

	now := time.Now()
	req, err := buildRequest(cfg, *targetFlag, botID, now, executionID(now))
	if err != nil {
		return err
	}

	storageClient, err := storage.NewClient(ctx)
	if err != nil {
		return fmt.Errorf("failed to create Cloud Storage client: %w", err)
	}
	defer func() { _ = storageClient.Close() }()

	store, err := state.NewGCS(storageClient, cfg.StateBucket, lockTTL)
	if err != nil {
		return err
	}

	geminiClient, err := gemini.New(ctx, cfg.GeminiAPIKey)
	if err != nil {
		return err
	}
	if cfg.GeminiModel != "" {
		geminiClient = geminiClient.WithModel(cfg.GeminiModel)
	}

	targetLogChannels := make(map[string]string, len(cfg.Targets))
	for name, target := range cfg.Targets {
		if target.LogChannelID != "" {
			targetLogChannels[name] = target.LogChannelID
		}
	}
	note := &notifier.DiscordNotifier{
		Session:          session,
		ChannelID:        cfg.LogChannelID,
		MaxMessageLength: cfg.Summary.MessageCharBudget,
		TargetChannels:   targetLogChannels,
	}

	service := &summary.Service{
		Collector: &discord.Collector{
			Session:        session,
			FetchLimit:     cfg.Summary.FetchLimit,
			MaxConcurrency: cfg.Summary.MaxConcurrency,
		},
		Summarizer: geminiClient,
		Publisher:  &discord.Publisher{Session: session},
		Store:      store,
		Notifier:   note,
		Config: summary.Config{
			MessageCharBudget: cfg.Summary.MessageCharBudget,
			MaxHighlights:     cfg.Summary.MaxHighlights,
			MaxAttempts:       cfg.Summary.MaxAttempts,
		},
	}

	if _, err := service.Run(ctx, req); err != nil {
		return fmt.Errorf("target %q: %w", req.TargetName, err)
	}
	return nil
}

func executionID(now time.Time) string {
	if id := os.Getenv("CLOUD_RUN_EXECUTION"); id != "" {
		return id
	}
	return fmt.Sprintf("local-%d", now.Unix())
}

func buildRequest(cfg config.Config, targetName, botID string, now time.Time, executionID string) (summary.Request, error) {
	if targetName == "" {
		targetName = cfg.DefaultTarget
	}
	target, ok := cfg.Targets[targetName]
	if !ok {
		return summary.Request{}, fmt.Errorf("unknown target %q", targetName)
	}
	req := summary.Request{
		TargetName: targetName,
		GuildID:    target.SourceGuildID,
		ChannelID:  target.ChannelID,
		BotID:      botID,
		Edition:    summary.EditionAt(now, cfg.Summary.Lookback),
	}
	if target.StatePerExecution {
		req.RunID = executionID
	}
	return req, nil
}
