package config

import (
	"path/filepath"
	"testing"
)

func TestDevBuildConfiguration(t *testing.T) {
	previousDevHost, previousSettings := DevHost, Get()
	t.Cleanup(func() { DevHost = previousDevHost; mu.Lock(); settings = previousSettings; mu.Unlock() })
	t.Setenv("APPDATA", t.TempDir())
	DevHost = ""
	releaseDir := dir()
	if IsDev() || AppName() != "TarkovPilot" || WebsiteURL("tarkov-market.ru") != "https://tarkov-market.ru" {
		t.Fatal("release configuration changed")
	}
	DevHost = "localhost:3000"
	cfg := Load()
	if !IsDev() || cfg.Host != DevHost || AppName() != "TarkovPilot-dev" || dir() == releaseDir {
		t.Fatal("dev settings are not isolated")
	}
	if WebsiteURL("tarkov-market.com") != "http://localhost:3000" || filepath.Base(dir()) != "TarkovPilot-dev" {
		t.Fatal("dev traffic can use the release host")
	}
	Update(func(cfg *Settings) { cfg.Host = "tarkov-market.ru"; cfg.Lang = "ru"; cfg.HookId = "local-key" })
	cfg = Load()
	if cfg.Host != "localhost:3000" || cfg.Lang != "ru" || cfg.HookId != "local-key" {
		t.Fatal("region switch or reload lost the dev target")
	}
}
