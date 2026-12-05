package main

import (
	"sort"
	"time"

	"github.com/ggdiam/TarkovPilot/app/internal/api"
	"github.com/ggdiam/TarkovPilot/app/internal/config"
	"github.com/ggdiam/TarkovPilot/app/internal/watcher"
)

// Local logs own the candidate list. Server replies only enrich import readiness.
func mergeQuestSyncScan(scan watcher.QuestHistoryScan, server api.QuestSyncResponse) api.QuestSyncResponse {
	remote := make(map[string]api.QuestSyncProfile)
	if server.Ok {
		for _, profile := range server.Profiles {
			remote[profile.GameMode+":"+profile.ProfileKey] = profile
		}
	}
	result := server
	result.Ok, result.Error = true, ""
	result.Profiles = make([]api.QuestSyncProfile, 0, len(scan.Profiles))
	result.SkippedEvents = scan.SkippedEvents
	result.SourceSince = "2026-01-01T00:00:00Z"
	profiles := append([]watcher.QuestScanProfile(nil), scan.Profiles...)
	lastActivity := func(profile watcher.QuestScanProfile) time.Time {
		if profile.LastPlayedAt.After(profile.LastEventAt) {
			return profile.LastPlayedAt
		}
		return profile.LastEventAt
	}
	sort.SliceStable(profiles, func(i, j int) bool { return lastActivity(profiles[i]).After(lastActivity(profiles[j])) })
	for _, local := range profiles {
		profile, found := remote[local.GameMode+":"+local.ProfileKey]
		profile.ImportAvailable = server.Ok && found && profile.FoundCount == len(local.QuestIds) && profile.TakenCount == len(local.TakenQuestIds)
		profile.ImportError = ""
		if !profile.ImportAvailable {
			profile.ImportError = server.Error
			if profile.ImportError == "" {
				profile.ImportError = "server_update_required"
			}
		}
		profile.ProfileKey, profile.GameMode = local.ProfileKey, local.GameMode
		profile.FoundCount, profile.TakenCount = len(local.QuestIds), len(local.TakenQuestIds)
		profile.FirstEventAt = local.FirstEventAt.Format(time.RFC3339Nano)
		profile.LastEventAt = local.LastEventAt.Format(time.RFC3339Nano)
		result.Profiles = append(result.Profiles, profile)
	}
	return result
}

// Never issue an import for a local-only candidate or after the connection changed.
func (a *App) questImportError(profileKey string) string {
	cfg := config.Get()
	if cfg.HookId == "" || cfg.Host != a.questScanHost || cfg.HookId != a.questScanHook {
		return "connection_required"
	}
	if !a.client.Pro() {
		return "pro_required"
	}
	for _, profile := range a.questScanState.Profiles {
		if profile.ProfileKey == profileKey {
			if profile.ImportAvailable {
				return ""
			}
			return profile.ImportError
		}
	}
	return "profile_not_found"
}
