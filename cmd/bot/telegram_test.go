package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"parking/internal/storage"
)

type fakeTelegram struct {
	t     *testing.T
	reply func(method string, form url.Values) string
}

func (f fakeTelegram) Do(req *http.Request) (*http.Response, error) {
	if err := req.ParseForm(); err != nil {
		f.t.Fatal(err)
	}
	method := path.Base(req.URL.Path)
	response := `{"ok":true,"result":{"id":1,"is_bot":true,"username":"test_bot"}}`
	if method != "getMe" {
		response = f.reply(method, req.PostForm)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
}

func testBot(t *testing.T, reply func(string, url.Values) string) *tgbotapi.BotAPI {
	t.Helper()
	bot, err := tgbotapi.NewBotAPIWithClient("offline-test-only", tgbotapi.APIEndpoint, fakeTelegram{t, reply})
	if err != nil {
		t.Fatal(err)
	}
	return bot
}

func TestParkingView(t *testing.T) {
	day := storage.Day{Date: "2030-01-02", Open: true, Spots: []storage.SpotState{
		{SpotNumber: "A:1"},
		{
			SpotNumber: "B&2",
			BookingID:  sql.NullString{String: "reservation-id", Valid: true},
			UserID:     sql.NullInt64{Int64: 2, Valid: true},
			UserName:   sql.NullString{String: "<Test>\n&", Valid: true},
			Username:   sql.NullString{String: "test_user", Valid: true},
		},
	}}
	text, markup := buildParkingView(day, 1)
	if !strings.Contains(text, `B&amp;2 — <a href="tg://user?id=2">&lt;Test&gt; &amp; (@test_user)</a>`) || !strings.Contains(text, "02.01") {
		t.Fatal(text)
	}
	row := markup.InlineKeyboard[0]
	if *row[0].CallbackData != "b:2030-01-02:A:1" || *row[1].CallbackData != "busy" {
		t.Fatalf("wrong booking buttons: %+v", row)
	}
	text, markup = buildParkingView(day, 2)
	row = markup.InlineKeyboard[0]
	if !strings.Contains(text, "Твое место") || *row[0].CallbackData != "noop" || *row[1].CallbackData != "c:reservation-id" {
		t.Fatalf("wrong cancellation button: %s %+v", text, row)
	}
	day.Open = false
	text, markup = buildParkingView(day, 1)
	if !strings.Contains(text, "06:00") || *markup.InlineKeyboard[0][0].CallbackData != "noop" {
		t.Fatal("booking offered before opening")
	}
}

func TestOldAndMalformedCallbacksDoNotMutate(t *testing.T) {
	user := &tgbotapi.User{ID: 1}
	for _, data := range []string{"book:1", "cancel:1", "b:invalid", "c:", "b:2030-01-02:"} {
		// No database access is needed to reject these.
		if text, refresh := applyAction(t.Context(), nil, user, data); text != staleButton || !refresh {
			t.Errorf("accepted %q", data)
		}
	}
	calls := 0
	bot := testBot(t, func(method string, form url.Values) string {
		calls++
		if method != "answerCallbackQuery" || form.Get("show_alert") != "true" || form.Get("text") == "" {
			t.Fatalf("unexpected Telegram request: %s %v", method, form)
		}
		return `{"ok":true,"result":true}`
	})
	cb := &tgbotapi.CallbackQuery{ID: "test", From: user, Data: "c:id"}
	handleCallback(t.Context(), bot, nil, cb)
	cb.Message = &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}, MessageID: 1}
	cb.Data = "busy"
	handleCallback(t.Context(), bot, nil, cb)
	if calls != 2 {
		t.Fatalf("expected one response per callback, got %d", calls)
	}
	handleMessage(t.Context(), bot, nil, &tgbotapi.Message{})
	handleMessage(t.Context(), bot, nil, &tgbotapi.Message{From: user, Chat: cb.Message.Chat, Text: "/", Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Length: 42}}})
}

func TestPollingProcessesBeforeAcknowledging(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	s, err := storage.Open(filepath.Join(t.TempDir(), "parking.db"), storage.CreateOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SyncSpots(t.Context(), []string{"1"}); err != nil {
		t.Fatal(err)
	}
	var calls []string
	bot := testBot(t, func(method string, form url.Values) string {
		calls = append(calls, method)
		switch method {
		case "getUpdates":
			if form.Get("limit") != "1" {
				t.Fatal("expected a single in-flight update")
			}
			switch form.Get("offset") {
			case "":
				return `{"ok":true,"result":[{"update_id":5,"message":{"message_id":1,"from":{"id":12},"chat":{"id":-5,"type":"group"},"text":"/parking","entities":[{"type":"bot_command","offset":0,"length":8}]}}]}`
			case "6":
				return `{"ok":true,"result":[{"update_id":6,"callback_query":{"id":"query","from":{"id":12},"message":{"chat":{"id":-5,"type":"group"},"message_id":1},"data":"cancel:1"}}]}`
			case "7":
				return `{"ok":false,"error_code":409,"description":"poll conflict"}`
			}
		case "sendMessage":
			if form.Get("chat_id") != "-5" || !strings.Contains(form.Get("text"), "Парковка") {
				t.Fatal("expected parking view in the original group")
			}
			return `{"ok":true,"result":{"message_id":1}}`
		case "answerCallbackQuery":
			if form.Get("text") != staleButton {
				t.Fatal("legacy keyboard was accepted")
			}
			return `{"ok":true,"result":true}`
		case "editMessageText":
			return `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`
		}
		t.Fatalf("unexpected Telegram request: %s %v", method, form)
		return ""
	})
	if err := poll(t.Context(), bot, s); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected polling conflict, got %v", err)
	}
	if sequence := strings.Join(calls, ","); sequence != "getUpdates,sendMessage,getUpdates,answerCallbackQuery,editMessageText,getUpdates" {
		t.Fatal(sequence)
	}
}

func TestTelegramErrorsOmitSensitiveData(t *testing.T) {
	const secret = "sensitive-test-string"
	for _, err := range []error{
		&url.Error{Op: "Post", URL: "https://example.invalid/bot" + secret + "/getUpdates", Err: context.DeadlineExceeded},
		&tgbotapi.Error{Code: 401, Message: secret},
		errors.New(secret),
	} {
		if strings.Contains(telegramError(err).Error(), secret) {
			t.Fatal("Telegram error exposed the token")
		}
	}
}
