package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ggdiam/TarkovPilot/app/internal/api"
	"github.com/ggdiam/TarkovPilot/app/internal/config"
	"github.com/ggdiam/TarkovPilot/app/internal/watcher"
)

func localQuestScan() watcher.QuestHistoryScan {
	return watcher.QuestHistoryScan{SkippedEvents: 2, Profiles: []watcher.QuestScanProfile{
		{ProfileKey: "completed", GameMode: "PVP", QuestIds: []string{"done"}, FirstEventAt: time.Unix(100, 0), LastEventAt: time.Unix(200, 0)},
		{ProfileKey: "fresh", GameMode: "PVE", TakenQuestIds: []string{"taken"}, FirstEventAt: time.Unix(300, 0), LastEventAt: time.Unix(300, 0)},
	}}
}

func TestLocalQuestCandidatesSurviveOldServer(t *testing.T) {
	scan := localQuestScan()
	server := api.QuestSyncResponse{Ok: true, Profiles: []api.QuestSyncProfile{
		{ProfileKey: "completed", GameMode: "PVP", FoundCount: 1, MatchedCount: 1, LinkedCharUID: "target"},
		{ProfileKey: "stale", GameMode: "PVE", FoundCount: 5},
	}}
	got := mergeQuestSyncScan(scan, server)
	if !got.Ok || len(got.Profiles) != 2 || got.SkippedEvents != 2 {
		t.Fatalf("local candidates lost: %#v", got)
	}
	if !got.Profiles[1].ImportAvailable || got.Profiles[1].LinkedCharUID != "target" {
		t.Fatal("compatible completed import was disabled")
	}
	fresh := got.Profiles[0]
	if fresh.ProfileKey != "fresh" || fresh.FoundCount != 0 || fresh.TakenCount != 1 || fresh.ImportAvailable || fresh.ImportError != "server_update_required" {
		t.Fatalf("fresh profile was hidden or enabled: %#v", fresh)
	}
	server.ImportResult = &api.QuestImportResult{CharUID: "target", ImportedCount: 1}
	afterImport := mergeQuestSyncScan(scan, server)
	if len(afterImport.Profiles) != 2 || afterImport.Profiles[0].ImportAvailable || afterImport.ImportResult == nil {
		t.Fatal("importing another character discarded local candidates")
	}
}

func TestLocalQuestCandidatesSurviveUnavailableServer(t *testing.T) {
	for _, code := range []string{"network_error", "connection_required", "pro_required", "bad_key"} {
		got := mergeQuestSyncScan(localQuestScan(), questSyncFailure(code))
		if !got.Ok || got.Error != "" || len(got.Profiles) != 2 {
			t.Fatalf("%s hides local scan: %#v", code, got)
		}
		for _, profile := range got.Profiles {
			if profile.ImportAvailable || profile.ImportError != code {
				t.Fatalf("%s enables import: %#v", code, profile)
			}
		}
	}
}

func TestQuestCandidatesRecentPlayerFirst(t *testing.T) {
	scan := localQuestScan()
	scan.Profiles[0].LastPlayedAt = time.Unix(400, 0)
	got := mergeQuestSyncScan(scan, questSyncFailure("network_error"))
	if got.Profiles[0].ProfileKey != "completed" {
		t.Fatal("recent play without quest updates must sort first")
	}
	scan.Profiles[0].LastPlayedAt = time.Time{}
	got = mergeQuestSyncScan(scan, questSyncFailure("network_error"))
	if got.Profiles[0].ProfileKey != "fresh" {
		t.Fatal("missing play time must fall back to last quest event")
	}
	if scan.Profiles[0].ProfileKey != "completed" {
		t.Fatal("sorting mutated the source scan")
	}
}

func TestLocalQuestImportRequiresFullServerSnapshot(t *testing.T) {
	scan := localQuestScan()
	for _, test := range []struct {
		name, mode  string
		done, taken int
		available   bool
	}{
		{"compatible", "PVE", 0, 1, true},
		{"missing taken support", "PVE", 0, 0, false},
		{"stale completions", "PVE", 3, 1, false},
		{"wrong mode", "PVP", 0, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := api.QuestSyncResponse{Ok: true, Profiles: []api.QuestSyncProfile{
				{ProfileKey: "fresh", GameMode: test.mode, FoundCount: test.done, TakenCount: test.taken, TakenMatchedCount: 1},
			}}
			got := mergeQuestSyncScan(scan, server).Profiles[0]
			if got.ImportAvailable != test.available || got.FoundCount != 0 || got.TakenCount != 1 {
				t.Fatalf("unexpected merge: %#v", got)
			}
		})
	}
}

type questSyncRoundTrip func(*http.Request) (*http.Response, error)

func (fn questSyncRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestLocalOnlyCandidateCannotCallImportBindings(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	previousSettings := config.Get()
	t.Cleanup(func() { config.Update(func(cfg *config.Settings) { *cfg = previousSettings }) })
	config.Update(func(cfg *config.Settings) { cfg.HookId, cfg.Host = "offline-key", "offline.invalid" })
	previousTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	requests := 0
	http.DefaultTransport = questSyncRoundTrip(func(req *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"pro":true}`)), Header: make(http.Header)}, nil
	})
	a := &App{client: api.NewClient(func() string { return config.Get().HookId }, func() string { return config.Get().Host }),
		questScanHost: "offline.invalid", questScanHook: "offline-key"}
	if _, err := a.client.SendStatus(api.AppStatus{}); err != nil {
		t.Fatal(err)
	}
	a.questScanState = mergeQuestSyncScan(localQuestScan(), api.QuestSyncResponse{Ok: true})
	before := requests
	if got := a.ImportQuestProfile("fresh", "target"); got.Ok || got.Error != "server_update_required" {
		t.Fatalf("local-only import accepted: %#v", got)
	}
	if got := a.CreateQuestCharacterAndImport("fresh", "Bear"); got.Ok || got.Error != "server_update_required" {
		t.Fatalf("local-only create accepted: %#v", got)
	}
	if requests != before {
		t.Fatal("disabled import made an HTTP request")
	}
	a.questScanState.Profiles[0].ImportAvailable = true
	config.Update(func(cfg *config.Settings) { cfg.Host = "other.invalid" })
	if got := a.ImportQuestProfile("fresh", "target"); got.Ok || got.Error != "connection_required" {
		t.Fatal("a previous connection's scan remained importable")
	}
}
