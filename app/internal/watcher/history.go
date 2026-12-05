package watcher

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	questStartedStatus  = "10"
	questFailedStatus   = "11"
	questCompleteStatus = "12"
)

var (
	logFolderYearRe        = regexp.MustCompile(`^log_(\d{4})\.`)
	profileIdRe            = regexp.MustCompile(`(?i)(?:CompleteSelectedProfile\s+ProfileId:|profileStatus.*?Profileid:\s*)\s*([0-9a-f]{24})`)
	gatewayModeRe          = regexp.MustCompile(`(?i)https://gw-(pvp-season|pve|pvp)\.`)
	questIdRe              = regexp.MustCompile(`^[0-9a-f]{24}$`)
	profileResetResponseRe = regexp.MustCompile(`(?i)<--- Response HTTPS,.*?URL:\s*https://gw-(pvp-season|pve|pvp)\.[^/\s]+/client/(prestige/obtain|game/profile/create),(.*)$`)
)

// QuestScanProfile is an anonymized EFT profile with completed and taken quests found in logs.
type QuestScanProfile struct {
	ProfileKey    string    `json:"profileKey"`
	GameMode      string    `json:"gameMode"`
	QuestIds      []string  `json:"questIds"`
	TakenQuestIds []string  `json:"takenQuestIds"`
	FirstEventAt  time.Time `json:"firstEventAt"`
	LastEventAt   time.Time `json:"lastEventAt"`
	// Local display order only; this timestamp is not sent to the website.
	LastPlayedAt time.Time `json:"-"`
}

// QuestHistoryScan contains only anonymized data safe to send to the website.
type QuestHistoryScan struct {
	Profiles      []QuestScanProfile `json:"profiles"`
	SkippedEvents int                `json:"skippedEvents"`
}

type historyEventKind int

const (
	historyMode historyEventKind = iota
	historyProfile
	historyReset
	historyCreate
	historyQuest
)

type historyEvent struct {
	at     time.Time
	kind   historyEventKind
	value  string
	status string
}

type questHistoryEvent struct {
	at         time.Time
	profileKey string
	gameMode   string
	questId    string
	status     string
}

type questHistoryReset struct {
	at         time.Time
	profileKey string
	gameMode   string
}

type questHistoryActivity struct {
	at         time.Time
	profileKey string
	gameMode   string
}

type profileModes map[string]map[string]struct{}

// ScanQuestHistory scans EFT sessions without exposing the raw EFT profile id.
func ScanQuestHistory(logsFolder string, since time.Time) (QuestHistoryScan, error) {
	entries, err := os.ReadDir(logsFolder)
	if err != nil {
		return QuestHistoryScan{}, err
	}

	var completions []questHistoryEvent
	var resets []questHistoryReset
	var activities []questHistoryActivity
	knownModes := profileModes{}
	for _, entry := range entries {
		if !entry.IsDir() || !sessionCanContainDate(entry.Name(), since) {
			continue
		}
		events, err := scanHistorySession(filepath.Join(logsFolder, entry.Name()), since)
		if err != nil {
			continue
		}
		sessionCompletions, sessionResets, sessionActivities := correlateSessionEvents(events, knownModes)
		completions = append(completions, sessionCompletions...)
		resets = append(resets, sessionResets...)
		activities = append(activities, sessionActivities...)
	}

	result := buildQuestHistoryScan(completions, knownModes, resets)
	lastPlayed := map[string]time.Time{}
	for _, activity := range activities {
		mode := activity.gameMode
		if mode == "" && len(knownModes[activity.profileKey]) == 1 {
			for inferred := range knownModes[activity.profileKey] {
				mode = inferred
			}
		}
		key := mode + ":" + activity.profileKey
		if activity.at.After(lastPlayed[key]) {
			lastPlayed[key] = activity.at
		}
	}
	for i := range result.Profiles {
		profile := &result.Profiles[i]
		profile.LastPlayedAt = lastPlayed[profile.GameMode+":"+profile.ProfileKey]
	}
	return result, nil
}

func sessionCanContainDate(name string, since time.Time) bool {
	match := logFolderYearRe.FindStringSubmatch(name)
	if match == nil {
		return false
	}
	return match[1] >= since.Format("2006")
}

func scanHistorySession(folder string, since time.Time) ([]historyEvent, error) {
	var events []historyEvent
	foundFiles := false

	for _, spec := range []struct {
		pattern string
		parse   func(string, time.Time) ([]historyEvent, error)
	}{
		{"*application_*.log", scanStateLog},
		{"*backend_*.log", scanStateLog},
		{"*push-notifications_*.log", scanQuestLog},
	} {
		paths, _ := filepath.Glob(filepath.Join(folder, spec.pattern))
		for _, path := range paths {
			foundFiles = true
			fileEvents, err := spec.parse(path, since)
			if err == nil {
				events = append(events, fileEvents...)
			}
		}
	}

	if !foundFiles {
		return nil, errors.New("no supported log files")
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].at.Equal(events[j].at) {
			return events[i].kind < events[j].kind
		}
		return events[i].at.Before(events[j].at)
	})
	return events, nil
}

func scanStateLog(path string, since time.Time) ([]historyEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var events []historyEvent
	var resetAt time.Time
	var resetMode string
	var resetKind historyEventKind
	var responseLines []string
	flushReset := func() {
		if !resetAt.IsZero() && profileResetResponseSucceeded(strings.Join(responseLines, "\n")) {
			events = append(events, historyEvent{at: resetAt, kind: resetKind, value: resetMode})
		}
		resetAt = time.Time{}
		responseLines = nil
	}
	scanner := newLogScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		at, ok := parseLogTime(line)
		if !ok {
			if !resetAt.IsZero() {
				responseLines = append(responseLines, line)
			}
			continue
		}
		flushReset()
		if at.Before(since) {
			continue
		}
		if match := profileResetResponseRe.FindStringSubmatch(line); match != nil && !strings.Contains(strings.ToLower(line), "exception") {
			resetAt, resetMode = at, normalizeGameMode(match[1])
			resetKind = historyReset
			if strings.EqualFold(match[2], "game/profile/create") {
				resetKind = historyCreate
			}
			body := ""
			if index := strings.Index(strings.ToLower(match[3]), "responsetext:"); index >= 0 {
				body = match[3][index+len("responsetext:"):]
			}
			responseLines = append(responseLines, body)
		}
		if match := gatewayModeRe.FindStringSubmatch(line); match != nil {
			events = append(events, historyEvent{at: at, kind: historyMode, value: normalizeGameMode(match[1])})
		}
		if match := profileIdRe.FindStringSubmatch(line); match != nil {
			events = append(events, historyEvent{at: at, kind: historyProfile, value: hashProfileId(match[1])})
		}
	}
	flushReset()
	return events, scanner.Err()
}

func profileResetResponseSucceeded(body string) bool {
	body = strings.TrimSpace(body)
	// EFT normally omits response bodies; the completed response is the boundary.
	if body == "" {
		return true
	}
	var response map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &response) != nil || response == nil {
		return false
	}
	for _, field := range []string{"err", "error", "errmsg"} {
		if raw, ok := response[field]; ok {
			value := strings.TrimSpace(string(raw))
			if value != "0" && value != `"0"` && value != "null" && value != "false" && value != `""` {
				return false
			}
		}
	}
	return true
}

func scanQuestLog(path string, since time.Time) ([]historyEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var events []historyEvent
	scanner := newLogScanner(f)
	var notificationAt time.Time
	var jsonLines []string

	flush := func() {
		if notificationAt.IsZero() || notificationAt.Before(since) || len(jsonLines) == 0 {
			notificationAt = time.Time{}
			jsonLines = nil
			return
		}
		var rec pushNotification
		if json.Unmarshal([]byte(strings.Join(jsonLines, "\n")), &rec) == nil {
			status := statusToString(rec.Message.Type)
			questId := strings.ToLower(strings.SplitN(rec.Message.TemplateId, " ", 2)[0])
			if questIdRe.MatchString(questId) && (status == questStartedStatus || status == questFailedStatus || status == questCompleteStatus) {
				events = append(events, historyEvent{at: notificationAt, kind: historyQuest, value: questId, status: status})
			}
		}
		notificationAt = time.Time{}
		jsonLines = nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if at, ok := parseLogTime(line); ok {
			flush()
			if strings.Contains(line, taskSubstring) {
				notificationAt = at
			}
			continue
		}
		if !notificationAt.IsZero() {
			jsonLines = append(jsonLines, line)
		}
	}
	flush()
	return events, scanner.Err()
}

func newLogScanner(f *os.File) *bufio.Scanner {
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	return scanner
}

func parseLogTime(line string) (time.Time, bool) {
	stamp := lineStartWithDateRe.FindString(line)
	if stamp == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05.000", "2006-01-02 3:04:05.000"} {
		if parsed, err := time.ParseInLocation(layout, stamp, time.Local); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func correlateSessionEvents(events []historyEvent, knownModes profileModes) ([]questHistoryEvent, []questHistoryReset, []questHistoryActivity) {
	profilesInSession := map[string]struct{}{}
	for _, event := range events {
		if event.kind == historyProfile {
			profilesInSession[event.value] = struct{}{}
		}
	}

	var onlyProfile string
	if len(profilesInSession) == 1 {
		for profileKey := range profilesInSession {
			onlyProfile = profileKey
		}
	}

	var currentProfile, currentMode string
	var completions []questHistoryEvent
	var resets []questHistoryReset
	var activities []questHistoryActivity
	for index, event := range events {
		switch event.kind {
		case historyMode:
			currentMode = event.value
			rememberProfileMode(knownModes, currentProfile, currentMode)
		case historyProfile:
			currentProfile = event.value
			rememberProfileMode(knownModes, currentProfile, currentMode)
			activities = append(activities, questHistoryActivity{at: event.at, profileKey: currentProfile, gameMode: currentMode})
		case historyReset:
			profileKey := currentProfile
			if profileKey == "" {
				profileKey = onlyProfile
			}
			if profileKey != "" {
				resets = append(resets, questHistoryReset{at: event.at, profileKey: profileKey, gameMode: event.value})
			}
		case historyCreate:
			// Creation can reuse an old profile ID. It belongs to the next selected
			// profile, never to the profile active before the create response.
			for _, next := range events[index+1:] {
				if next.kind == historyMode && next.value != event.value || next.kind == historyCreate {
					break
				}
				if next.kind == historyProfile {
					resets = append(resets, questHistoryReset{at: event.at, profileKey: next.value, gameMode: event.value})
					break
				}
			}
		case historyQuest:
			profileKey := currentProfile
			if profileKey == "" {
				profileKey = onlyProfile
			}
			rememberProfileMode(knownModes, profileKey, currentMode)
			completions = append(completions, questHistoryEvent{
				at: event.at, profileKey: profileKey, gameMode: currentMode, questId: event.value,
				status: event.status,
			})
		}
	}
	return completions, resets, activities
}

func rememberProfileMode(modes profileModes, profileKey, gameMode string) {
	if profileKey == "" || gameMode == "" {
		return
	}
	if modes[profileKey] == nil {
		modes[profileKey] = map[string]struct{}{}
	}
	modes[profileKey][gameMode] = struct{}{}
}

func buildQuestHistoryScan(completions []questHistoryEvent, knownModes profileModes, resets []questHistoryReset) QuestHistoryScan {
	type profileAccumulator struct {
		QuestScanProfile
		quests map[string]struct{}
		taken  map[string]struct{}
	}
	profiles := map[string]*profileAccumulator{}
	result := QuestHistoryScan{}
	// Folder names are lexically ordered, so apply the latest reset after scanning all sessions.
	latestReset := map[string]time.Time{}
	for _, reset := range resets {
		key := reset.gameMode + ":" + reset.profileKey
		if reset.at.After(latestReset[key]) {
			latestReset[key] = reset.at
		}
	}

	// Session folder names are not chronological (for example 19:00 precedes 3:00).
	// Replay status events in time order; for equal timestamps terminal events win.
	sort.SliceStable(completions, func(i, j int) bool {
		if completions[i].at.Equal(completions[j].at) {
			return completions[i].status < completions[j].status
		}
		return completions[i].at.Before(completions[j].at)
	})
	for _, completion := range completions {
		if completion.profileKey == "" {
			result.SkippedEvents++
			continue
		}
		gameMode := completion.gameMode
		if modes := knownModes[completion.profileKey]; len(modes) == 1 {
			for inferred := range modes {
				gameMode = inferred
			}
		}
		if gameMode == "" {
			result.SkippedEvents++
			continue
		}

		key := gameMode + ":" + completion.profileKey
		if cutoff, ok := latestReset[key]; ok && !completion.at.After(cutoff) {
			continue
		}
		acc := profiles[key]
		if acc == nil {
			acc = &profileAccumulator{
				QuestScanProfile: QuestScanProfile{
					ProfileKey:   completion.profileKey,
					GameMode:     gameMode,
					FirstEventAt: completion.at,
					LastEventAt:  completion.at,
				},
				quests: map[string]struct{}{},
				taken:  map[string]struct{}{},
			}
			profiles[key] = acc
		}
		switch completion.status {
		case questCompleteStatus:
			acc.quests[completion.questId] = struct{}{}
			delete(acc.taken, completion.questId)
		case questFailedStatus:
			delete(acc.taken, completion.questId)
		case questStartedStatus:
			acc.taken[completion.questId] = struct{}{}
		}
		if completion.at.Before(acc.FirstEventAt) {
			acc.FirstEventAt = completion.at
		}
		if completion.at.After(acc.LastEventAt) {
			acc.LastEventAt = completion.at
		}
	}

	for _, acc := range profiles {
		acc.QuestIds = []string{}
		acc.TakenQuestIds = []string{}
		for questId := range acc.quests {
			acc.QuestIds = append(acc.QuestIds, questId)
		}
		for questId := range acc.taken {
			if _, done := acc.quests[questId]; !done {
				acc.TakenQuestIds = append(acc.TakenQuestIds, questId)
			}
		}
		if len(acc.QuestIds) == 0 && len(acc.TakenQuestIds) == 0 {
			continue
		}
		sort.Strings(acc.QuestIds)
		sort.Strings(acc.TakenQuestIds)
		result.Profiles = append(result.Profiles, acc.QuestScanProfile)
	}
	sort.Slice(result.Profiles, func(i, j int) bool {
		if result.Profiles[i].GameMode != result.Profiles[j].GameMode {
			return result.Profiles[i].GameMode < result.Profiles[j].GameMode
		}
		return result.Profiles[i].FirstEventAt.Before(result.Profiles[j].FirstEventAt)
	})
	return result
}

func normalizeGameMode(mode string) string {
	switch strings.ToLower(mode) {
	case "pve":
		return "PVE"
	case "pvp-season":
		return "SEASON"
	default:
		return "PVP"
	}
}

func hashProfileId(profileId string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(profileId)))
	return hex.EncodeToString(sum[:])
}
