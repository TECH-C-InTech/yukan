package main

import (
	"testing"
	"time"

	"yukan/internal/config"
)

var testNow = time.Date(2026, 12, 12, 10, 0, 5, 0, time.UTC)

func testConfig() config.Config {
	return config.Config{
		Summary:       config.SummaryConfig{Lookback: 24 * time.Hour},
		DefaultTarget: "prod",
		Targets: map[string]config.Target{
			"prod": {GuildID: "g", SourceGuildID: "g", ChannelID: "c-prod"},
			"dev":  {GuildID: "g-dev", SourceGuildID: "sg", ChannelID: "c-dev"},
		},
	}
}

func TestBuildRequestUsesDefaultTarget(t *testing.T) {
	req, err := buildRequest(testConfig(), "", "bot", testNow)
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if req.TargetName != "prod" || req.ChannelID != "c-prod" || req.BotID != "bot" {
		t.Errorf("req = %+v", req)
	}
}

func TestBuildRequestUsesSourceGuild(t *testing.T) {
	req, err := buildRequest(testConfig(), "dev", "bot", testNow)
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if req.GuildID != "sg" || req.ChannelID != "c-dev" {
		t.Errorf("req = %+v", req)
	}
}

func TestBuildRequestSetsEdition(t *testing.T) {
	req, err := buildRequest(testConfig(), "", "bot", testNow)
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if want := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC); !req.Edition.End.Equal(want) {
		t.Errorf("edition end = %s, want %s", req.Edition.End, want)
	}
	if got := req.Edition.End.Sub(req.Edition.Start); got != 24*time.Hour {
		t.Errorf("edition length = %s, want 24h", got)
	}
}

func TestBuildRequestUnknownTarget(t *testing.T) {
	if _, err := buildRequest(testConfig(), "nope", "bot", testNow); err == nil {
		t.Error("unknown target should fail")
	}
}
