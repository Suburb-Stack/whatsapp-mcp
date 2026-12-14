package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	waLog "go.mau.fi/whatsmeow/util/log"
)

func TestForwarderBatchesAndFilters(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("missing headers: %v", r.Header)
		}
		var p struct{ Text string }
		json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		bodies = append(bodies, p.Text)
		mu.Unlock()
		w.Write([]byte(`{"type":"routine_fire"}`))
	}))
	defer srv.Close()

	t.Setenv("CLAUDE_ROUTINE_URL", srv.URL)
	t.Setenv("CLAUDE_ROUTINE_TOKEN", "tok")
	t.Setenv("FORWARD_BLOCK_CHATS", "+61400000009")
	f := NewForwarder(waLog.Noop)
	f.debounce = 50 * time.Millisecond

	now := time.Now()
	chat := "61400000001@s.whatsapp.net"
	f.Enqueue(forwardedMessage{ID: "1", ChatJID: chat, ChatName: "Sam", Content: "hi", Timestamp: now}, false)
	f.Enqueue(forwardedMessage{ID: "2", ChatJID: chat, ChatName: "Sam", Content: "you there?", Timestamp: now}, false)
	f.Enqueue(forwardedMessage{ID: "3", ChatJID: chat, Content: "mine", Timestamp: now}, true)                             // own message
	f.Enqueue(forwardedMessage{ID: "4", ChatJID: chat, Content: "old", Timestamp: now.Add(-time.Hour)}, false)             // backlog
	f.Enqueue(forwardedMessage{ID: "5", ChatJID: "61400000009@s.whatsapp.net", Content: "blocked", Timestamp: now}, false) // blocked
	f.Enqueue(forwardedMessage{ID: "6", ChatJID: "status@broadcast", Content: "status", Timestamp: now}, false)            // status

	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("want 1 fire, got %d: %q", len(bodies), bodies)
	}
	if !strings.Contains(bodies[0], "hi") || !strings.Contains(bodies[0], "you there?") {
		t.Errorf("batch missing messages: %s", bodies[0])
	}
	for _, bad := range []string{"mine", "old", "blocked", "status"} {
		if strings.Contains(bodies[0], bad) {
			t.Errorf("forwarded filtered message %q", bad)
		}
	}
}
