package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"parking/internal/storage"
)

func buildParkingView(day storage.Day, telegramID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	var userSpot string
	for _, spot := range day.Spots {
		if spot.UserID.Valid && spot.UserID.Int64 == telegramID {
			userSpot = spot.SpotNumber
			break
		}
	}

	date, _ := time.Parse(time.DateOnly, day.Date)
	text := fmt.Sprintf(
		"🚗 <b>Парковка на %s</b>\n\n",
		date.Format("02.01"),
	)
	switch {
	case !day.Open:
		text += "Бронирование открывается в 06:00 по Новосибирску."

	case userSpot != "":
		text += fmt.Sprintf(
			"Твое место: <b>%s</b>\nЧтобы выбрать другое место, сначала отмени текущую бронь.",
			htmlEscape(userSpot),
		)

	default:
		text += "Выбери свободное место:"
	}

	busyLines := make([]string, 0)

	for _, s := range day.Spots {
		if s.UserID.Valid {
			busyLines = append(busyLines, fmt.Sprintf(
				"%s — %s",
				htmlEscape(s.SpotNumber),
				htmlUserMention(s.UserID.Int64, s.UserName.String, s.Username),
			))
		}
	}

	if len(busyLines) > 0 {
		text += "\n\n<b>Занято:</b>\n" + strings.Join(busyLines, "\n")
	}

	const buttonsPerRow = 4

	var rows [][]tgbotapi.InlineKeyboardButton
	var currentRow []tgbotapi.InlineKeyboardButton

	flushRow := func() {
		if len(currentRow) == 0 {
			return
		}

		for len(currentRow) < buttonsPerRow {
			currentRow = append(currentRow, tgbotapi.NewInlineKeyboardButtonData(" ", "noop"))
		}

		rows = append(rows, currentRow)
		currentRow = nil
	}

	for _, s := range day.Spots {
		var btn tgbotapi.InlineKeyboardButton

		switch {
		case s.UserID.Valid && s.UserID.Int64 == telegramID:
			btn = tgbotapi.NewInlineKeyboardButtonData(
				fmt.Sprintf("🟡 %s ✕", s.SpotNumber),
				"c:"+s.BookingID.String,
			)

		case s.UserID.Valid:
			btn = tgbotapi.NewInlineKeyboardButtonData(
				fmt.Sprintf("🔴 %s", s.SpotNumber),
				"busy",
			)

		case !day.Open || userSpot != "":
			btn = tgbotapi.NewInlineKeyboardButtonData(
				fmt.Sprintf("⚪ %s", s.SpotNumber),
				"noop",
			)

		default:
			btn = tgbotapi.NewInlineKeyboardButtonData(
				fmt.Sprintf("🟢 %s", s.SpotNumber),
				"b:"+day.Date+":"+s.SpotNumber,
			)
		}

		currentRow = append(currentRow, btn)

		if len(currentRow) == buttonsPerRow {
			flushRow()
		}
	}

	flushRow()

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🔄 Обновить", "refresh"),
	))

	return text, tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func renderParking(ctx context.Context, bot *tgbotapi.BotAPI, store *storage.Storage, chatID int64, messageID int, telegramID int64) {
	day, err := store.TodayState(ctx, telegramID)
	if err != nil {
		log.Println("parking view:", err)
		sendText(bot, chatID, "Не смог получить список мест")
		return
	}

	text, markup := buildParkingView(day, telegramID)

	if messageID > 0 {
		msg := tgbotapi.NewEditMessageText(chatID, messageID, text)
		msg.ParseMode = "HTML"
		msg.ReplyMarkup = &markup

		_, err := bot.Send(msg)
		if err == nil {
			return
		}

		if isTelegramMessageNotModified(err) {
			return
		}

		log.Println("edit parking:", telegramError(err))
	}

	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup

	if _, err := bot.Send(msg); err != nil {
		log.Println("send message:", telegramError(err))
	}
}

func sendText(bot *tgbotapi.BotAPI, chatID int64, text string) {
	msg := tgbotapi.NewMessage(chatID, text)
	if _, err := bot.Send(msg); err != nil {
		log.Println("send message:", telegramError(err))
	}
}

func userName(user *tgbotapi.User) string {
	name := strings.TrimSpace(user.FirstName + " " + user.LastName)
	if name != "" {
		return name
	}

	if user.UserName != "" {
		return "@" + user.UserName
	}

	return fmt.Sprintf("%d", user.ID)
}

func htmlUserMention(userID int64, name string, username sql.NullString) string {
	label := strings.Join(strings.Fields(name), " ")
	if username.Valid && username.String != "" {
		label = fmt.Sprintf("%s (@%s)", label, username.String)
	}

	return fmt.Sprintf(
		`<a href="tg://user?id=%d">%s</a>`,
		userID,
		htmlEscape(label),
	)
}

func htmlEscape(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
	).Replace(s)
}

func isTelegramMessageNotModified(err error) bool {
	if err == nil {
		return false
	}

	return strings.Contains(
		err.Error(),
		"message is not modified",
	)
}
