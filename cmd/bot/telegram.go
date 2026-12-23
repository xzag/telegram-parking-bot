package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"parking/internal/storage"
)

type telegramClient struct {
	ctx    context.Context
	client http.Client
}

func (c *telegramClient) Do(req *http.Request) (*http.Response, error) {
	return c.client.Do(req.WithContext(c.ctx))
}

func newBot(ctx context.Context, token string) (*tgbotapi.BotAPI, error) {
	client := &telegramClient{ctx: ctx, client: http.Client{
		Timeout:       40 * time.Second, // long polling waits up to 30 seconds
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return tgbotapi.NewBotAPIWithClient(token, tgbotapi.APIEndpoint, client)
}

// Telegram puts the token in the URL. Never log the original request error.
func telegramError(err error) error {
	var apiErr *tgbotapi.Error
	switch {
	case errors.As(err, &apiErr):
		return fmt.Errorf("Telegram API error %d", apiErr.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("Telegram request timed out")
	default:
		return errors.New("Telegram request failed")
	}
}

func poll(ctx context.Context, bot *tgbotapi.BotAPI, store *storage.Storage) error {
	// GetUpdatesChan logs raw errors and can acknowledge queued updates before
	// SQLite commits them. Process one update before advancing the offset.
	config := tgbotapi.NewUpdate(0)
	config.Limit = 1
	config.AllowedUpdates = []string{"message", "callback_query"}
	for ctx.Err() == nil {
		updates, err := bot.GetUpdates(config)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			delay := 3 * time.Second
			var apiErr *tgbotapi.Error
			if errors.As(err, &apiErr) {
				switch apiErr.Code {
				case 401:
					return errors.New("Telegram rejected BOT_TOKEN (401)")
				case 409:
					return errors.New("Telegram polling conflict (409): check for another running bot or webhook")
				}
				if apiErr.RetryAfter > 0 {
					delay = time.Duration(apiErr.RetryAfter) * time.Second
				}
			}
			log.Printf("getUpdates: %v, retry in %s", telegramError(err), delay)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
				continue
			}
		}

		if config.Timeout == 0 {
			if err := notifyReady(); err != nil {
				return fmt.Errorf("notify systemd: %w", err)
			}
			log.Printf("bot started: @%s", bot.Self.UserName)
			config.Timeout = 30
		}
		for _, update := range updates {
			switch {
			case update.Message != nil:
				handleMessage(ctx, bot, store, update.Message)
			case update.CallbackQuery != nil:
				handleCallback(ctx, bot, store, update.CallbackQuery)
			}
			config.Offset = update.UpdateID + 1
		}
	}
	return nil
}

func handleMessage(ctx context.Context, bot *tgbotapi.BotAPI, store *storage.Storage, msg *tgbotapi.Message) {
	if msg.Chat == nil || msg.From == nil || msg.From.ID <= 0 || msg.From.IsBot {
		return
	}
	if msg.IsCommand() && (msg.Entities[0].Length < 2 || msg.Entities[0].Length > len(msg.Text)) {
		return
	}
	switch msg.Command() {
	case "start", "parking":
		renderParking(ctx, bot, store, msg.Chat.ID, 0, msg.From.ID)
	default:
		sendText(bot, msg.Chat.ID, "Жми /parking — там список мест и бронирование")
	}
}

const staleButton = "Кнопка устарела. Обнови список через /parking"

func handleCallback(ctx context.Context, bot *tgbotapi.BotAPI, store *storage.Storage, cb *tgbotapi.CallbackQuery) {
	user, msg := cb.From, cb.Message
	if user == nil || user.ID <= 0 || user.IsBot || msg == nil || msg.Chat == nil || msg.MessageID <= 0 {
		answerCallback(bot, cb.ID, staleButton)
		return
	}

	alert, refresh := applyAction(ctx, store, user, cb.Data)
	answerCallback(bot, cb.ID, alert)
	if refresh {
		renderParking(ctx, bot, store, msg.Chat.ID, msg.MessageID, user.ID)
	}
}

func answerCallback(bot *tgbotapi.BotAPI, id, alert string) {
	answer := tgbotapi.NewCallback(id, alert)
	answer.ShowAlert = alert != ""
	if _, err := bot.Request(answer); err != nil {
		log.Println("answer callback:", telegramError(err))
	}
}

func applyAction(ctx context.Context, store *storage.Storage, user *tgbotapi.User, data string) (alert string, refresh bool) {
	action, value, _ := strings.Cut(data, ":")
	switch action {
	case "b":
		date, spot, ok := strings.Cut(value, ":")
		if !ok || spot == "" || len(data) > 64 {
			return staleButton, true
		}
		err := store.BookToday(ctx, date, spot, user.ID, user.UserName, userName(user))
		switch {
		case err == nil:
			return "", true
		case errors.Is(err, storage.ErrBookingClosed):
			return "Бронирование открывается в 06:00 по Новосибирску", true
		case errors.Is(err, storage.ErrSpotAlreadyBooked):
			return "Место уже занято", true
		case errors.Is(err, storage.ErrUserAlreadyBooked):
			return "У тебя уже есть бронь", true
		case errors.Is(err, storage.ErrStaleDate), errors.Is(err, storage.ErrSpotNotFound):
			return staleButton, true
		default:
			log.Println("book:", err)
			return "Что-то пошло не так", true
		}
	case "c":
		if value == "" || len(data) > 64 {
			return staleButton, true
		}
		err := store.CancelToday(ctx, user.ID, value)
		switch {
		case err == nil:
			return "", true
		case errors.Is(err, storage.ErrBookingNotFound):
			return "Эта бронь уже неактуальна или принадлежит другому человеку", true
		default:
			log.Println("cancel:", err)
			return "Не смог отменить бронь", true
		}
	case "book", "cancel": // Old keyboards have no date or booking ID.
		return staleButton, true
	case "refresh":
		return "", true
	case "busy":
		return "Это место уже занято", false
	default:
		return "", false
	}
}
