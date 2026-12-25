package app

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"platypus/internal/chat"
)

const (
	chatAna = "7656119800000001" // echo's friend with a short history
	chatBot = "7656119800000009" // echo's auto-reply friend: reverses what the user writes
)

// chatSink records what the conversation manager emits.
type chatSink struct {
	mu     sync.Mutex
	evs    []chat.Event
	counts int // chat.unread notifications applied
}

func (s *chatSink) noted(method string) {
	if method == chat.NoteUnread {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.counts++
	}
}

// waitBotReply waits for the bot's answer: its message, then the store's
// unread count, which is a notification of its own.
func waitBotReply(t *testing.T, a *App, sink *chatSink) {
	t.Helper()
	waitSocial(t, "the bot's reply, unread", func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return sink.counts == 1 && a.chat.Snapshot("echo", chatBot).Unread == 1
	})
}

func (s *chatSink) emit(e chat.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evs = append(s.evs, e)
}

// alertsOn counts the alerts of one store.
func (s *chatSink) alertsOn(plugin string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.evs {
		if e.Alert && e.Plugin == plugin {
			n++
		}
	}
	return n
}

func (s *chatSink) alerts(friend string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.evs {
		if e.Alert && e.FriendID == friend {
			n++
		}
	}
	return n
}

// chatEnv is the social environment with a conversation manager on the echo
// plugin, whose manifest declares the chat capability.
func chatEnv(t *testing.T) (*App, *chatSink) {
	t.Helper()
	sink := &chatSink{}
	a, st := socialEnvWith(t, false, sink.noted)
	a.chat = chat.NewManager(chat.Options{
		Backend: chatBackend{a},
		Alert:   st.ChatAlerts,
		Emit:    sink.emit,
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(func() { a.chat.Forget("echo") })
	// Chat notifications are kept only about friends on the store's list, so the
	// list is loaded before the test runs, as the app does at launch.
	a.syncSocial()
	if _, err := a.plugins.Initialize(context.Background(), "echo"); err == nil && a.plugins.Has("echo", "social") {
		waitSocial(t, "the friends list", func() bool { return len(a.social.View("echo").Friends) > 0 })
	}
	return a, sink
}

// echoChatSent is the chat.send calls echo received, in order.
func echoChatSent(t *testing.T, a *App) []map[string]string {
	t.Helper()
	var rec struct {
		Chat struct {
			Sent []map[string]string `json:"sent"`
		} `json:"chat"`
	}
	if err := a.plugins.Call(context.Background(), "echo", "recorded", nil, &rec); err != nil {
		t.Fatalf("recorded: %v", err)
	}
	return rec.Chat.Sent
}

// echoConfig sets echo's chat knobs.
func echoConfig(t *testing.T, a *App, chatKnobs map[string]any) {
	t.Helper()
	pluginConfig(t, a, "echo", chatKnobs)
}

// pluginConfig sets the chat knobs of one store running echo's program.
func pluginConfig(t *testing.T, a *App, plugin string, chatKnobs map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"chat": chatKnobs})
	var out map[string]any
	if err := a.plugins.Call(context.Background(), plugin, "config", json.RawMessage(body), &out); err != nil {
		t.Fatalf("config %s: %v", plugin, err)
	}
}

// echoCallCount is how many times echo received a method.
func echoCallCount(t *testing.T, a *App, method string) int {
	t.Helper()
	var calls map[string]int
	if err := a.plugins.Call(context.Background(), "echo", "calls", nil, &calls); err != nil {
		t.Fatalf("calls: %v", err)
	}
	return calls[method]
}

func messageTexts(v chat.View) []string {
	out := []string{}
	for _, m := range v.Messages {
		out = append(out, m.Text)
	}
	return out
}

// Reading and answering a friend through the echo plugin: the history loads,
// a send is confirmed with the store's id, and the echo bot's answer counts as
// unread and alerts until the conversation is opened.
func TestChatWithTheEchoPlugin(t *testing.T) {
	t.Parallel()
	a, sink := chatEnv(t)
	ctx := context.Background()
	echoConfig(t, a, map[string]any{"botDelayMs": 10})

	v, err := a.ChatOpen("echo", chatAna)
	if err != nil {
		t.Fatalf("ChatOpen: %v", err)
	}
	if !v.Loaded || !v.Open || len(v.Messages) != 3 || v.Messages[0].ID != "a1" {
		t.Fatalf("history: %+v", v)
	}

	if err := a.ChatSend("echo", chatAna, "hello"); err != nil {
		t.Fatalf("ChatSend: %v", err)
	}
	v = a.chat.Snapshot("echo", chatAna)
	if last := v.Messages[len(v.Messages)-1]; last.Text != "hello" || last.Status != "" || last.ID == "" || last.From != "self" {
		t.Fatalf("sent message: %+v", last)
	}
	if sent := echoChatSent(t, a); len(sent) != 1 || sent[0]["text"] != "hello" || sent[0]["friendId"] != chatAna || sent[0]["clientId"] == "" {
		t.Fatalf("echo received %v", sent)
	}

	// The bot answers while its conversation is closed.
	if _, err := a.ChatOpen("echo", chatBot); err != nil {
		t.Fatal(err)
	}
	a.ChatClose("echo", chatBot)
	if err := a.ChatSend("echo", chatBot, "hi there"); err != nil {
		t.Fatal(err)
	}
	waitSocial(t, "the bot's reply, unread", func() bool {
		return a.chat.Snapshot("echo", chatBot).Unread == 1
	})
	if got := a.ChatUnread(); len(got) != 1 || got[0].FriendID != chatBot || got[0].Unread != 1 {
		t.Fatalf("ChatUnread() = %+v", got)
	}
	if sink.alerts(chatBot) == 0 {
		t.Fatal("the bot's reply didn't alert while closed")
	}

	// Opening it reads it: the count clears and the store hears about it.
	v, err = a.ChatOpen("echo", chatBot)
	if err != nil {
		t.Fatal(err)
	}
	if v.Unread != 0 || !slices.Contains(messageTexts(v), "ereht ih") {
		t.Fatalf("after opening: unread %d, texts %v", v.Unread, messageTexts(v))
	}
	if len(a.ChatUnread()) != 0 {
		t.Fatal("ChatUnread still lists the conversation")
	}
	waitSocial(t, "markRead reached echo", func() bool {
		var rec struct {
			Chat struct {
				Marks []map[string]string `json:"marks"`
			} `json:"chat"`
		}
		if err := a.plugins.Call(ctx, "echo", "recorded", nil, &rec); err != nil {
			return false
		}
		return len(rec.Chat.Marks) > 0 && rec.Chat.Marks[len(rec.Chat.Marks)-1]["friendId"] == chatBot
	})
}

// The store's message alerts, when the user switches them off, don't alert.
func TestChatAlertsSwitch(t *testing.T) {
	t.Parallel()
	a, sink := chatEnv(t)
	echoConfig(t, a, map[string]any{"botDelayMs": 10})
	if !a.ChatAlerts()["echo"] {
		t.Fatal("alerts are off by default")
	}
	if err := a.SetChatAlerts("echo", false); err != nil {
		t.Fatal(err)
	}
	if a.ChatAlerts()["echo"] {
		t.Fatal("alerts still on after switching off")
	}
	a.ChatClose("echo", chatBot)
	if _, err := a.ChatOpen("echo", chatBot); err != nil {
		t.Fatal(err)
	}
	a.ChatClose("echo", chatBot)
	if err := a.ChatSend("echo", chatBot, "quiet please"); err != nil {
		t.Fatal(err)
	}
	waitSocial(t, "the bot's reply", func() bool {
		return a.chat.Snapshot("echo", chatBot).Unread == 1
	})
	if n := sink.alerts(chatBot); n != 0 {
		t.Fatalf("%d alerts with the store's alerts off", n)
	}
	if err := a.SetChatAlerts("echo", true); err != nil {
		t.Fatal(err)
	}
}

// Without the social capability at runtime, chat is off: nothing is sent to the
// plugin's chat methods.
func TestChatNeedsSocial(t *testing.T) {
	t.Setenv("ECHO_OFF", "social")
	a, _ := chatEnv(t)
	if _, err := a.ChatOpen("echo", chatAna); err == nil {
		t.Fatal("chat opened on a plugin with social off")
	}
	if err := a.ChatSend("echo", chatAna, "hi"); err == nil {
		t.Fatal("chat sent on a plugin with social off")
	}
	if n := echoCallCount(t, a, "chat.history") + echoCallCount(t, a, "chat.send"); n != 0 {
		t.Fatalf("the plugin received %d chat calls", n)
	}
	if got := a.ChatUnread(); len(got) != 0 {
		t.Fatalf("ChatUnread lists %d conversations for a plugin without chat", len(got))
	}
}

// Switching a store's friends list off switches chat off with it: no chat
// method reaches the plugin, badges and alerts leave the store out, and
// switching the list back on brings chat back (issue #185).
func TestChatOffWhenSocialIsSwitchedOff(t *testing.T) {
	t.Parallel()
	a, _ := chatEnv(t)
	if err := a.SetSocialEnabled("echo", false); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(a.chatPlugins(), "echo") {
		t.Fatal("chatPlugins lists a store whose friends list is off")
	}
	a.refreshChatUnread("echo")
	if _, err := a.ChatOpen("echo", chatAna); err == nil {
		t.Fatal("chat opened with the friends list off")
	}
	if err := a.ChatSend("echo", chatAna, "hi"); err == nil {
		t.Fatal("chat sent with the friends list off")
	}
	if n := echoCallCount(t, a, "chat.unreadCounts") + echoCallCount(t, a, "chat.history"); n != 0 {
		t.Fatalf("the plugin received %d chat calls with the friends list off", n)
	}
	if got := a.ChatUnread(); len(got) != 0 {
		t.Fatalf("ChatUnread lists %d conversations with the friends list off", len(got))
	}
	if _, ok := a.ChatAlerts()["echo"]; ok {
		t.Fatal("a store with the friends list off is listed for chat alerts")
	}

	if err := a.SetSocialEnabled("echo", true); err != nil {
		t.Fatal(err)
	}
	a.refreshChatUnread("echo")
	if n := echoCallCount(t, a, "chat.unreadCounts"); n != 1 {
		t.Fatalf("chat.unreadCounts reached echo %d times after switching the friends list back on, want 1", n)
	}
	if _, err := a.ChatOpen("echo", chatAna); err != nil {
		t.Fatalf("chat did not come back with the friends list: %v", err)
	}
}

// A plugin that doesn't offer the chat capability at runtime gets no chat
// method, even with social on.
func TestChatOffWhenTheCapabilityIsOff(t *testing.T) {
	t.Setenv("ECHO_OFF", "chat")
	a, _ := chatEnv(t)
	if _, err := a.ChatOpen("echo", chatAna); err == nil {
		t.Fatal("chat opened on a plugin with the chat capability off")
	}
	if n := echoCallCount(t, a, "chat.history"); n != 0 {
		t.Fatalf("the plugin received chat.history %d time(s)", n)
	}
	if !a.plugins.Has("echo", "social") {
		t.Fatal("social should still be on: only chat was switched off")
	}
}

// A plugin that settled on 1.8 never gets a chat method, whatever its manifest
// says, and has no chat in its alerts.
func TestChatStaysOffForAProtocol18Plugin(t *testing.T) {
	t.Setenv("ECHO_PROTOCOLS", "1.0,1.1,1.2,1.3,1.4,1.5,1.6,1.7,1.8")
	a, _ := chatEnv(t)
	if _, err := a.ChatOpen("echo", chatAna); err == nil {
		t.Fatal("chat opened on a 1.8 plugin")
	}
	if n := echoCallCount(t, a, "chat.history"); n != 0 {
		t.Fatalf("a 1.8 plugin received chat.history %d time(s)", n)
	}
	if _, ok := a.ChatAlerts()["echo"]; ok {
		t.Fatal("a 1.8 plugin is listed for chat alerts")
	}
	if err := a.SetChatAlerts("echo", false); err == nil {
		t.Fatal("alerts switched for a plugin without chat")
	}
}

// A send the store refuses shows as failed; resending it sends the same
// clientId again and the store keeps one message.
func TestChatSendFailureAndResend(t *testing.T) {
	t.Parallel()
	a, _ := chatEnv(t)
	if _, err := a.ChatOpen("echo", chatAna); err != nil {
		t.Fatal(err)
	}
	echoConfig(t, a, map[string]any{"sendFail": 1})

	if err := a.ChatSend("echo", chatAna, "one more try"); err == nil {
		t.Fatal("a refused send reported success")
	}
	v := a.chat.Snapshot("echo", chatAna)
	failed := v.Messages[len(v.Messages)-1]
	if failed.Status != "failed" || failed.ClientID == "" {
		t.Fatalf("refused message: %+v", failed)
	}
	if err := a.ChatResend("echo", chatAna, failed.ClientID); err != nil {
		t.Fatalf("ChatResend: %v", err)
	}
	v = a.chat.Snapshot("echo", chatAna)
	if last := v.Messages[len(v.Messages)-1]; last.Status != "" || last.Text != "one more try" {
		t.Fatalf("after resend: %+v", last)
	}
	if n := countText(echoChatSent(t, a), "one more try"); n != 1 {
		t.Fatalf("the store holds %d copies", n)
	}
}

// The plugin exits on a send: core retries once with the same clientId, and the
// message goes through once.
func TestChatSendRetriesAfterACrash(t *testing.T) {
	t.Parallel()
	a, _ := chatEnv(t)
	if _, err := a.ChatOpen("echo", chatAna); err != nil {
		t.Fatal(err)
	}
	echoConfig(t, a, map[string]any{"sendCrash": 1})
	if err := a.ChatSend("echo", chatAna, "after a crash"); err != nil {
		t.Fatalf("the retry should have delivered it: %v", err)
	}
	v := a.chat.Snapshot("echo", chatAna)
	if last := v.Messages[len(v.Messages)-1]; last.Status != "" || last.Text != "after a crash" {
		t.Fatalf("after the retry: %+v", last)
	}
	if n := countText(echoChatSent(t, a), "after a crash"); n != 1 {
		t.Fatalf("the store holds %d copies after a retry", n)
	}
}

// Platypus refuses a send that is empty or too long before the plugin sees it.
func TestChatRefusesBadTextLocally(t *testing.T) {
	t.Parallel()
	a, _ := chatEnv(t)
	if err := a.ChatSend("echo", chatAna, "   "); err == nil {
		t.Fatal("an empty message was sent")
	}
	if n := echoCallCount(t, a, "chat.send"); n != 0 {
		t.Fatalf("the plugin received %d chat.send for a refused message", n)
	}
}

// Echo's periodic messages reach the conversations through the plugin's
// notifications: unread counts, and a message in a closed conversation alerts.
func TestChatIncomingNotifications(t *testing.T) {
	t.Parallel()
	a, sink := chatEnv(t)
	echoConfig(t, a, map[string]any{"tick": 20})
	waitSocial(t, "an incoming message alerted", func() bool {
		return sink.alerts("7656119800000001")+sink.alerts("7656119800000002")+sink.alerts("7656119800000007") > 0
	})
	echoConfig(t, a, map[string]any{"tick": 0})
	if got := a.ChatUnread(); len(got) == 0 {
		t.Fatal("no conversation shows unread messages")
	}
}

func countText(sent []map[string]string, text string) int {
	n := 0
	for _, s := range sent {
		if s["text"] == text {
			n++
		}
	}
	return n
}

// Chat with two stores: each store keeps its own conversations, the unread
// total counts both, and an incoming message's event carries its store.
func TestChatWithTwoStores(t *testing.T) {
	t.Parallel()
	a, st := socialEnvWith(t, true, nil)
	sink := &chatSink{}
	a.chat = chat.NewManager(chat.Options{
		Backend: chatBackend{a},
		Alert:   st.ChatAlerts,
		Emit:    sink.emit,
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(func() {
		a.chat.Forget("echo")
		a.chat.Forget("echo-b")
	})
	a.syncSocial()
	waitSocial(t, "both friends lists", func() bool {
		return len(a.social.View("echo").Friends) > 0 && len(a.social.View("echo-b").Friends) > 0
	})

	// The same friend id exists in both stores, and each store has its own history.
	for _, plugin := range []string{"echo", "echo-b"} {
		v, err := a.ChatOpen(plugin, chatAna)
		if err != nil {
			t.Fatalf("ChatOpen %s: %v", plugin, err)
		}
		if !v.Loaded || len(v.Messages) != 3 {
			t.Fatalf("%s history: %+v", plugin, v)
		}
		a.ChatClose(plugin, chatAna)
	}

	// Only echo-b receives messages; they count as unread and alert on echo-b alone.
	pluginConfig(t, a, "echo-b", map[string]any{"tick": 20})
	waitSocial(t, "echo-b has unread messages", func() bool {
		return sink.alertsOn("echo-b") > 0 && unreadOn(a, "echo-b") > 0
	})
	pluginConfig(t, a, "echo-b", map[string]any{"tick": 0})

	if n := sink.alertsOn("echo"); n != 0 {
		t.Fatalf("echo alerted %d times for echo-b's messages", n)
	}
	total, perStore := 0, map[string]int{}
	for _, v := range a.ChatUnread() {
		total += v.Unread
		perStore[v.Plugin] += v.Unread
	}
	if total == 0 || perStore["echo"] != 0 || perStore["echo-b"] != total {
		t.Fatalf("unread: total %d, per store %v, want all on echo-b", total, perStore)
	}
}

// unreadOn sums the unread messages of one store's conversations.
func unreadOn(a *App, plugin string) int {
	n := 0
	for _, v := range a.ChatUnread() {
		if v.Plugin == plugin {
			n += v.Unread
		}
	}
	return n
}

// Chat notifications reach the manager only from a store at protocol 1.9 that
// offers chat and social, and only about a friend on its own list. A store
// settled on 1.8, a stranger, and a friend the store doesn't list change nothing.
func TestChatNotificationsAreGated(t *testing.T) {
	const stranger = "7656119800000099"
	msg := func(friend string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"friendId": friend, "message": chat.Message{ID: "x1", From: friend, Text: "hi", SentAt: 1}})
		return raw
	}
	t.Run("protocol 1.8", func(t *testing.T) {
		t.Setenv("ECHO_PROTOCOLS", "1.0,1.1,1.2,1.3,1.4,1.5,1.6,1.7,1.8")
		a, sink := chatEnv(t)
		if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
			t.Fatal(err)
		}
		waitSocial(t, "the friend list", func() bool { return a.chatFriend("echo", chatAna) })
		if !a.chatNotify("echo", chat.NoteMessage, msg(chatAna)) {
			t.Fatal("a chat notification was not claimed")
		}
		if n := len(sink.evs); n != 0 {
			t.Fatalf("a 1.8 store's message reached the manager: %d events", n)
		}
	})
	t.Run("stranger and unknown friend", func(t *testing.T) {
		a, sink := chatEnv(t)
		if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
			t.Fatal(err)
		}
		waitSocial(t, "the friend list", func() bool { return a.chatFriend("echo", chatAna) })
		a.chatNotify("unknown-store", chat.NoteMessage, msg(chatAna))
		a.chatNotify("echo", chat.NoteMessage, msg(stranger))
		if n := len(sink.evs); n != 0 {
			t.Fatalf("notifications from a stranger or about a non-friend reached the manager: %d events", n)
		}
		a.chatNotify("echo", chat.NoteMessage, msg(chatAna))
		if n := len(sink.evs); n == 0 {
			t.Fatal("a friend's message from a 1.9 store was dropped")
		}
	})
	t.Run("friends list off", func(t *testing.T) {
		a, sink := chatEnv(t)
		if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
			t.Fatal(err)
		}
		waitSocial(t, "the friend list", func() bool { return a.chatFriend("echo", chatAna) })
		if err := a.SetSocialEnabled("echo", false); err != nil {
			t.Fatal(err)
		}
		if !a.chatNotify("echo", chat.NoteMessage, msg(chatAna)) {
			t.Fatal("a chat notification was not claimed")
		}
		if n := len(sink.evs); n != 0 {
			t.Fatalf("a store with the friends list off reached the manager: %d events", n)
		}
	})
}

// The unread snapshot seeds the badges after a restart: dropping the
// conversations from memory and refreshing brings the store's counts back,
// without messages and without alerts. Echo answers the method.
func TestChatUnreadSnapshotSeedsBadges(t *testing.T) {
	t.Parallel()
	a, sink := chatEnv(t)
	echoConfig(t, a, map[string]any{"botDelayMs": 10})
	if _, err := a.ChatOpen("echo", chatBot); err != nil {
		t.Fatal(err)
	}
	a.ChatClose("echo", chatBot)
	if err := a.ChatSend("echo", chatBot, "hi there"); err != nil {
		t.Fatal(err)
	}
	waitBotReply(t, a, sink)
	alerts := sink.alerts(chatBot)

	// A restart drops the conversations from memory; the snapshot seeds them again.
	a.chat.Forget("echo")
	if got := a.ChatUnread(); len(got) != 0 {
		t.Fatalf("ChatUnread after forgetting holds %d conversations", len(got))
	}
	a.refreshChatUnread("echo")
	if n := echoCallCount(t, a, "chat.unreadCounts"); n != 1 {
		t.Fatalf("chat.unreadCounts reached echo %d times, want 1", n)
	}
	got := a.ChatUnread()
	if len(got) != 1 || got[0].FriendID != chatBot || got[0].Unread != 1 || len(got[0].Messages) != 0 {
		t.Fatalf("ChatUnread() = %+v, want the bot with 1 unread and no messages", got)
	}
	if n := sink.alerts(chatBot); n != alerts {
		t.Fatalf("the snapshot alerted %d times, want the %d from the reply", n, alerts)
	}
}

// Without the snapshot method, or when it answers an error, refreshing keeps
// today's behaviour: nothing changes, silently.
func TestChatUnreadSnapshotMissingOrErrorIsANoop(t *testing.T) {
	t.Parallel()
	a, sink := chatEnv(t)
	ctx := context.Background()
	setKnob := func(key string, methods []string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{key: methods})
		var out map[string]any
		if err := a.plugins.Call(ctx, "echo", "config", json.RawMessage(body), &out); err != nil {
			t.Fatalf("config: %v", err)
		}
	}
	// The error answer first: only -32601 is remembered for the run, so the
	// missing method afterwards still reaches the plugin.
	setKnob("unavailable", []string{"chat.unreadCounts"})
	a.refreshChatUnread("echo")
	setKnob("unavailable", nil)

	setKnob("missing", []string{"chat.unreadCounts"})
	a.refreshChatUnread("echo")
	setKnob("missing", nil)

	if got := a.ChatUnread(); len(got) != 0 {
		t.Fatalf("ChatUnread() = %+v after a missing or failing snapshot", got)
	}
	if n := len(sink.evs); n != 0 {
		t.Fatalf("the missing or failing snapshot emitted %d events", n)
	}
}

// The snapshot is only sent to a store that speaks 1.13: a store settled on
// 1.12 never receives it.
func TestChatUnreadSnapshotNeedsProtocol113(t *testing.T) {
	t.Setenv("ECHO_PROTOCOLS", "1.0,1.1,1.2,1.3,1.4,1.5,1.6,1.7,1.8,1.9,1.10,1.11,1.12")
	a, _ := chatEnv(t)
	if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
		t.Fatal(err)
	}
	if got := a.plugins.Runtime("echo").Protocol; got != "1.12" {
		t.Fatalf("negotiated %q, want 1.12", got)
	}
	a.refreshChatUnread("echo")
	if n := echoCallCount(t, a, "chat.unreadCounts"); n != 0 {
		t.Fatalf("chat.unreadCounts reached a 1.12 store %d times", n)
	}
	if got := a.ChatUnread(); len(got) != 0 {
		t.Fatalf("ChatUnread() = %+v from a 1.12 store's snapshot", got)
	}
}

// Logging in seeds the badges again: the unread messages from before reach
// the snapshot the login triggers.
func TestChatUnreadSnapshotAfterLogin(t *testing.T) {
	t.Parallel()
	a, sink := chatEnv(t)
	echoConfig(t, a, map[string]any{"botDelayMs": 10})
	if _, err := a.ChatOpen("echo", chatBot); err != nil {
		t.Fatal(err)
	}
	a.ChatClose("echo", chatBot)
	if err := a.ChatSend("echo", chatBot, "hi there"); err != nil {
		t.Fatal(err)
	}
	waitBotReply(t, a, sink)
	a.chat.Forget("echo")

	st, err := a.PluginAuthComplete("echo", map[string]string{"code": "letmein"})
	if err != nil || !st.LoggedIn {
		t.Fatalf("login: %+v, %v", st, err)
	}
	waitSocial(t, "the login's snapshot", func() bool {
		return echoCallCount(t, a, "chat.unreadCounts") > 0 && unreadOn(a, "echo") == 1
	})
	if got := a.ChatUnread(); len(got) != 1 || got[0].FriendID != chatBot || got[0].Unread != 1 {
		t.Fatalf("ChatUnread() = %+v after the login, want the bot with 1 unread", got)
	}
}

// Desktop notifications for chat are on by default and saved through the App.
func TestChatDesktopNotifySetting(t *testing.T) {
	t.Parallel()
	a, _ := chatEnv(t)
	if !a.GetLauncherSettings().ChatDesktopNotify {
		t.Fatal("desktop notifications should be on by default")
	}
	s, err := a.SetChatDesktopNotify(false)
	if err != nil {
		t.Fatal(err)
	}
	if s.ChatDesktopNotify {
		t.Fatal("still on after switching off")
	}
	if s, err = a.SetChatDesktopNotify(true); err != nil || !s.ChatDesktopNotify {
		t.Fatalf("switching back on: %+v, %v", s, err)
	}
}
