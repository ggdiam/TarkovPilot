package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggdiam/TarkovPilot/app/internal/config"
)

func TestDevClientUsesLocalHTTP(t *testing.T) {
	previous := config.DevHost
	t.Cleanup(func() { config.DevHost = previous })
	seen := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen[req.Method+" "+req.URL.Path]++
		if req.URL.Path == "/api/be/pilot/version" {
			w.Write([]byte("2.2.0"))
			return
		}
		var body map[string]any
		if json.NewDecoder(req.Body).Decode(&body) != nil || body["hookId"] != "local-key" {
			t.Error("invalid local webhook payload")
		}
		w.Write([]byte(`{"ok":true,"pro":true,"latestVersion":"2.2.0"}`))
	}))
	defer server.Close()
	config.DevHost = strings.TrimPrefix(server.URL, "http://")
	client := NewClient(func() string { return "local-key" }, func() string { return "tarkov-market.com" })
	if _, err := client.SendStatus(AppStatus{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendQuestScan([]any{}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ImportQuestProfile("local-profile", "local-pmc"); err != nil {
		t.Fatal(err)
	}
	if err := client.SendQuest("quest", "10", "profile", "PVE"); err != nil {
		t.Fatal(err)
	}
	if version, err := client.FetchLatestVersion(); err != nil || version != "2.2.0" {
		t.Fatalf("version=%q err=%v", version, err)
	}
	if seen["POST /api/be/pilot/script/webhook"] != 4 || seen["GET /api/be/pilot/version"] != 1 {
		t.Fatalf("unexpected local requests: %#v", seen)
	}
	config.DevHost = ""
	if client.url() != "https://tarkov-market.com/api/be/pilot/script/webhook" {
		t.Fatal("release endpoint changed")
	}
}
