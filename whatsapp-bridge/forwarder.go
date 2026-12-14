package main

// Forwards incoming WhatsApp messages to a Claude Code routine (API trigger),
// so each burst of messages starts a cloud Claude session at claude.ai/code.
//
// Enabled only when CLAUDE_ROUTINE_URL and CLAUDE_ROUTINE_TOKEN are set.
// Messages are buffered per chat and sent as one run once the chat has been quiet
// for FORWARD_DEBOUNCE_SECONDS, so a burst of messages costs one session, not many.
//
// Access levels: messages from senders listed in FORWARD_TRUSTED_SENDERS are sent as
// FULL access runs; everything else is RESTRICTED. Trust is decided here from the
// sender's WhatsApp identity, never from message text. A FULL run goes to
// CLAUDE_TRUSTED_ROUTINE_URL/TOKEN when set (a separate routine with more connectors),
// otherwise to the main routine carrying FORWARD_TRUST_KEY for its prompt to check.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	waLog "go.mau.fi/whatsmeow/util/log"
)

type forwardedMessage struct {
	ID        string
	ChatJID   string
	ChatName  string
	Sender    string
	SenderIDs []string // phone number and/or LID of the sender, without the @server part
	Content   string
	MediaType string
	Filename  string
	Timestamp time.Time
	IsGroup   bool
}

type routineTarget struct{ url, token string }

type Forwarder struct {
	main, trusted        routineTarget // trusted.url is empty when there is no separate routine
	trustKey, betaHeader string
	trustedSenders       map[string]bool
	debounce, maxAge     time.Duration
	maxPerHour           int
	allow, block         map[string]bool
	includeGroups        bool
	logger               waLog.Logger
	httpClient           *http.Client

	mu      sync.Mutex
	pending map[string][]forwardedMessage
	timers  map[string]*time.Timer
	sent    []time.Time // send times within the last hour, for the rate cap
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil {
		return v
	}
	return def
}

func envOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// envSet parses a comma-separated list of phone numbers or chat JIDs.
func envSet(name string) map[string]bool {
	set := map[string]bool{}
	for _, item := range strings.Split(os.Getenv(name), ",") {
		if item = strings.TrimSpace(item); item != "" {
			set[strings.TrimPrefix(item, "+")] = true
		}
	}
	return set
}

// NewForwarder returns nil when forwarding is not configured.
func NewForwarder(logger waLog.Logger) *Forwarder {
	url := strings.TrimSpace(os.Getenv("CLAUDE_ROUTINE_URL"))
	token := strings.TrimSpace(os.Getenv("CLAUDE_ROUTINE_TOKEN"))
	if url == "" || token == "" {
		logger.Infof("Claude routine forwarding disabled (set CLAUDE_ROUTINE_URL and CLAUDE_ROUTINE_TOKEN to enable)")
		return nil
	}
	f := &Forwarder{
		main:           routineTarget{url, token},
		trusted:        routineTarget{strings.TrimSpace(os.Getenv("CLAUDE_TRUSTED_ROUTINE_URL")), strings.TrimSpace(os.Getenv("CLAUDE_TRUSTED_ROUTINE_TOKEN"))},
		trustKey:       strings.TrimSpace(os.Getenv("FORWARD_TRUST_KEY")),
		trustedSenders: envSet("FORWARD_TRUSTED_SENDERS"),
		betaHeader:     envOr("CLAUDE_ROUTINE_BETA", "experimental-cc-routine-2026-04-01"),
		debounce:       time.Duration(envInt("FORWARD_DEBOUNCE_SECONDS", 20)) * time.Second,
		maxAge:         time.Duration(envInt("FORWARD_MAX_AGE_SECONDS", 300)) * time.Second,
		maxPerHour:     envInt("FORWARD_MAX_PER_HOUR", 30),
		allow:          envSet("FORWARD_ALLOW_CHATS"),
		block:          envSet("FORWARD_BLOCK_CHATS"),
		includeGroups:  os.Getenv("FORWARD_INCLUDE_GROUPS") != "false",
		logger:         logger,
		httpClient:     &http.Client{Timeout: 30 * time.Second},
		pending:        map[string][]forwardedMessage{},
		timers:         map[string]*time.Timer{},
	}
	if f.trusted.url == "" || f.trusted.token == "" {
		f.trusted = routineTarget{}
	}
	logger.Infof("Forwarding incoming messages to Claude routine (debounce %s, max %d runs/hour, groups=%v)",
		f.debounce, f.maxPerHour, f.includeGroups)
	switch {
	case len(f.trustedSenders) == 0:
	case f.trusted.url != "":
		logger.Infof("%d trusted sender(s): FULL access runs go to the trusted routine", len(f.trustedSenders))
	case f.trustKey != "":
		logger.Infof("%d trusted sender(s): FULL access runs go to the main routine with the trust key", len(f.trustedSenders))
	default:
		logger.Warnf("FORWARD_TRUSTED_SENDERS is set but neither CLAUDE_TRUSTED_ROUTINE_URL/TOKEN nor FORWARD_TRUST_KEY is: every run stays RESTRICTED")
		f.trustedSenders = map[string]bool{}
	}
	return f
}

// isTrusted reports whether any of the sender's identities is in FORWARD_TRUSTED_SENDERS.
func (f *Forwarder) isTrusted(m forwardedMessage) bool {
	for _, id := range m.SenderIDs {
		if id != "" && f.trustedSenders[id] {
			return true
		}
	}
	return false
}

func (f *Forwarder) chatMatches(set map[string]bool, chatJID string) bool {
	return set[chatJID] || set[strings.SplitN(chatJID, "@", 2)[0]]
}

// Enqueue is called for every stored message; it decides whether to forward it.
func (f *Forwarder) Enqueue(m forwardedMessage, isFromMe bool) {
	if f == nil || isFromMe {
		return // never forward our own messages: Claude's replies would trigger new runs
	}
	if strings.HasSuffix(m.ChatJID, "@broadcast") || strings.HasSuffix(m.ChatJID, "@newsletter") {
		return // status updates and channels
	}
	if m.IsGroup && !f.includeGroups {
		return
	}
	if len(f.allow) > 0 && !f.chatMatches(f.allow, m.ChatJID) {
		return
	}
	if f.chatMatches(f.block, m.ChatJID) {
		return
	}
	if f.maxAge > 0 && time.Since(m.Timestamp) > f.maxAge {
		return // backlog delivered on reconnect
	}

	// Trusted and untrusted messages are batched apart, so a group member who is not
	// trusted can never ride along in a FULL access run.
	trusted := f.isTrusted(m)
	key := m.ChatJID + "|restricted"
	if trusted {
		key = m.ChatJID + "|full"
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending[key] = append(f.pending[key], m)
	if t, ok := f.timers[key]; ok {
		t.Stop()
	}
	f.timers[key] = time.AfterFunc(f.debounce, func() { f.flush(key, trusted) })
}

func (f *Forwarder) flush(key string, trusted bool) {
	f.mu.Lock()
	msgs := f.pending[key]
	delete(f.pending, key)
	delete(f.timers, key)
	chatJID := strings.SplitN(key, "|", 2)[0]

	cutoff := time.Now().Add(-time.Hour)
	kept := f.sent[:0]
	for _, t := range f.sent {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	f.sent = kept
	overCap := f.maxPerHour > 0 && len(f.sent) >= f.maxPerHour
	if !overCap {
		f.sent = append(f.sent, time.Now())
	}
	f.mu.Unlock()

	if len(msgs) == 0 {
		return
	}
	if overCap {
		f.logger.Warnf("Claude routine cap reached (%d/hour): not forwarding %d message(s) from %s", f.maxPerHour, len(msgs), chatJID)
		return
	}
	if err := f.send(msgs, trusted); err != nil {
		// No retry: the fire endpoint has no idempotency key, so a retry could start a duplicate session.
		f.logger.Errorf("Failed to forward %d message(s) from %s to Claude routine: %v", len(msgs), chatJID, err)
	}
}

// clean keeps text written by other people (messages, contact and group names) from
// closing the message block or starting a line of its own outside it.
func clean(s string, singleLine bool) string {
	s = strings.ReplaceAll(s, "<<<", "‹‹‹")
	s = strings.ReplaceAll(s, ">>>", "›››")
	s = strings.ReplaceAll(s, "WHATSAPP_MESSAGES", "WHATSAPP-MESSAGES")
	if singleLine {
		s = strings.Join(strings.Fields(s), " ")
	} else {
		s = strings.ReplaceAll(s, "\n", "\n    ") // continuation lines stay indented inside the block
	}
	return s
}

// buildText renders the messages as the run's text. The API wraps it in a
// <routine-fire-payload> block marked as untrusted data. The ACCESS line comes
// first and is written only by the bridge.
func buildText(msgs []forwardedMessage, access, trustKey string) string {
	first := msgs[0]
	kind := "direct chat"
	if first.IsGroup {
		kind = "group chat"
	}
	var b strings.Builder
	if access == "FULL" && trustKey != "" {
		fmt.Fprintf(&b, "ACCESS: FULL (trust key: %s)\n", trustKey)
	} else {
		fmt.Fprintf(&b, "ACCESS: %s\n", access)
	}
	fmt.Fprintf(&b, "New WhatsApp message(s) in %s %q (chat_jid: %s).\n", kind, clean(first.ChatName, true), first.ChatJID)
	b.WriteString("<<<WHATSAPP_MESSAGES\n")
	for _, m := range msgs {
		body := m.Content
		if m.MediaType != "" {
			body = strings.TrimSpace(fmt.Sprintf("[%s: %s] %s", m.MediaType, m.Filename, m.Content))
		}
		fmt.Fprintf(&b, "[%s] %s (message_id %s): %s\n", m.Timestamp.Format(time.RFC3339), clean(m.Sender, true), m.ID, clean(body, false))
	}
	b.WriteString("WHATSAPP_MESSAGES>>>\n")
	return b.String()
}

func (f *Forwarder) send(msgs []forwardedMessage, trusted bool) error {
	target, access, key, label := f.main, "RESTRICTED", "", "Claude routine"
	if trusted {
		access = "FULL"
		if f.trusted.url != "" {
			target, label = f.trusted, "trusted Claude routine"
		} else {
			key = f.trustKey
		}
	}
	payload, err := json.Marshal(map[string]string{"text": buildText(msgs, access, key)})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, target.url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+target.token)
	req.Header.Set("anthropic-version", "2023-06-01")
	if f.betaHeader != "" {
		req.Header.Set("anthropic-beta", f.betaHeader)
	}
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	f.logger.Infof("Forwarded %d message(s) from %s to %s (%s access)", len(msgs), msgs[0].ChatJID, label, access)
	return nil
}
