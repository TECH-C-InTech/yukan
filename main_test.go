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
			"dev":  {GuildID: "g-dev", SourceGuildID: "sg", ChannelID: "c-dev", StatePerExecution: true},
		},
	}
}

func TestBuildRequestUsesDefaultTarget(t *testing.T) {
	req, err := buildRequest(testConfig(), "", "bot", testNow, "exec-1")
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if req.TargetName != "prod" || req.ChannelID != "c-prod" || req.BotID != "bot" {
		t.Errorf("req = %+v", req)
	}
}

func TestBuildRequestUsesSourceGuild(t *testing.T) {
	req, err := buildRequest(testConfig(), "dev", "bot", testNow, "exec-1")
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if req.GuildID != "sg" || req.ChannelID != "c-dev" {
		t.Errorf("req = %+v", req)
	}
}

func TestBuildRequestSetsEdition(t *testing.T) {
	req, err := buildRequest(testConfig(), "", "bot", testNow, "exec-1")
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

func TestBuildRequestRunID(t *testing.T) {
	tests := []struct {
		target string
		want   string
	}{
		{"prod", ""},
		{"dev", "exec-1"},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			req, err := buildRequest(testConfig(), tt.target, "bot", testNow, "exec-1")
			if err != nil {
				t.Fatalf("buildRequest error = %v", err)
			}
			if req.RunID != tt.want {
				t.Errorf("RunID = %q, want %q", req.RunID, tt.want)
			}
		})
	}
}

func TestExecutionID(t *testing.T) {
	t.Setenv("CLOUD_RUN_EXECUTION", "discord-yukan-stg-abcde")
	if got := executionID(testNow); got != "discord-yukan-stg-abcde" {
		t.Errorf("executionID = %q", got)
	}

	t.Setenv("CLOUD_RUN_EXECUTION", "")
	if got, want := executionID(testNow), "local-1797069605"; got != want {
		t.Errorf("executionID = %q, want %q", got, want)
	}
}

func TestBuildRequestUnknownTarget(t *testing.T) {
	if _, err := buildRequest(testConfig(), "nope", "bot", testNow, "exec-1"); err == nil {
		t.Error("unknown target should fail")
	}
}
