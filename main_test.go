package main

import (
	"testing"

	"yukan/internal/config"
)

func testConfig() config.Config {
	return config.Config{
		DefaultTarget: "prod",
		Targets: map[string]config.Target{
			"prod": {GuildID: "g", SourceGuildID: "g", ChannelID: "c-prod"},
			"dev":  {GuildID: "g-dev", SourceGuildID: "sg", ChannelID: "c-dev"},
		},
	}
}

func TestBuildRequestUsesDefaultTarget(t *testing.T) {
	req, err := buildRequest(testConfig(), "", "bot")
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if req.TargetName != "prod" || req.ChannelID != "c-prod" || req.BotID != "bot" {
		t.Errorf("req = %+v", req)
	}
}

func TestBuildRequestUsesSourceGuild(t *testing.T) {
	req, err := buildRequest(testConfig(), "dev", "bot")
	if err != nil {
		t.Fatalf("buildRequest error = %v", err)
	}
	if req.GuildID != "sg" || req.ChannelID != "c-dev" {
		t.Errorf("req = %+v", req)
	}
}

func TestBuildRequestUnknownTarget(t *testing.T) {
	if _, err := buildRequest(testConfig(), "nope", "bot"); err == nil {
		t.Error("unknown target should fail")
	}
}
