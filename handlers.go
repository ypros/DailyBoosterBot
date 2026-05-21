package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	openai "github.com/sashabaranov/go-openai"
)

// ---------- Сессии для подтверждения обработки оригинального сообщения ----------
type Session struct {
	OriginalText  string
	QuestionMsgID int
	ChatID        int64
}

var (
	sessionsMu sync.RWMutex
	sessions   = make(map[int64]*Session)
)

// ---------- Сессии для выбора действия с ICS ----------
type ICSActionSession struct {
	ChatID        int64
	QuestionMsgID int
	ICSData       string
	Summary       string
	Location      string
	Start         time.Time
	End           time.Time
}

var (
	icsSessionsMu sync.RWMutex
	icsSessions   = make(map[int64]*ICSActionSession)
)

// ---------- Обработка сообщений ----------
func handleMessage(bot *tgbotapi.BotAPI, ai *openai.Client, msg *tgbotapi.Message) {
	chatID := msg.Chat.ID

	if msg.IsCommand() {
		handleCommand(bot, msg)
		return
	}

	isForwarded := msg.ForwardFrom != nil ||
		msg.ForwardFromChat != nil ||
		msg.ForwardDate > 0

	text := msg.Text
	if text == "" {
		text = msg.Caption
	}
	if text == "" {
		return
	}

	if isForwarded {
		processWithLLM(bot, ai, chatID, text, 0)
		return
	}

	// Оригинальное сообщение: запрос подтверждения
	sessionsMu.Lock()
	if old, ok := sessions[chatID]; ok {
		_, _ = bot.Send(tgbotapi.NewDeleteMessage(chatID, old.QuestionMsgID))
	}
	session := &Session{
		OriginalText: text,
		ChatID:       chatID,
	}
	sessions[chatID] = session
	sessionsMu.Unlock()

	yesBtn := tgbotapi.NewInlineKeyboardButtonData("Да", "yes")
	noBtn := tgbotapi.NewInlineKeyboardButtonData("Нет", "no")
	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(yesBtn, noBtn),
	)

	reply := tgbotapi.NewMessage(chatID, "Попробовать обработать как событие?")
	reply.ReplyMarkup = keyboard
	sent, err := bot.Send(reply)
	if err != nil {
		log.Printf("Ошибка отправки вопроса: %v", err)
		sessionsMu.Lock()
		delete(sessions, chatID)
		sessionsMu.Unlock()
		return
	}

	sessionsMu.Lock()
	session.QuestionMsgID = sent.MessageID
	sessionsMu.Unlock()
}

// ---------- Обработка колбэков ----------
func handleCallback(bot *tgbotapi.BotAPI, ai *openai.Client, cb *tgbotapi.CallbackQuery) {
	chatID := cb.Message.Chat.ID
	messageID := cb.Message.MessageID
	data := cb.Data

	// Проверяем, не относится ли колбэк к ICS-сессии
	icsSessionsMu.RLock()
	icsSession, icsOk := icsSessions[chatID]
	icsSessionsMu.RUnlock()
	if icsOk && icsSession.QuestionMsgID == messageID {
		handleICSCallback(bot, cb, icsSession)
		return
	}

	// Обычная сессия подтверждения (Да/Нет)
	sessionsMu.RLock()
	session, ok := sessions[chatID]
	sessionsMu.RUnlock()
	if !ok || session.QuestionMsgID != messageID {
		answer := tgbotapi.NewCallbackWithAlert(cb.ID, "Это сообщение устарело")
		_, _ = bot.Request(answer)
		return
	}

	// Убираем кнопки
	edit := tgbotapi.NewEditMessageReplyMarkup(chatID, messageID, tgbotapi.InlineKeyboardMarkup{})
	_, _ = bot.Send(edit)

	switch data {
	case "yes":
		answer := tgbotapi.NewCallback(cb.ID, "Обрабатываю...")
		_, _ = bot.Request(answer)
		processWithLLM(bot, ai, chatID, session.OriginalText, messageID)
		sessionsMu.Lock()
		delete(sessions, chatID)
		sessionsMu.Unlock()
	case "no":
		answer := tgbotapi.NewCallback(cb.ID, "Отмена")
		_, _ = bot.Request(answer)
		msg := tgbotapi.NewEditMessageText(chatID, messageID, "❌ Обработка отменена.")
		_, _ = bot.Send(msg)
		sessionsMu.Lock()
		delete(sessions, chatID)
		sessionsMu.Unlock()
	default:
		answer := tgbotapi.NewCallbackWithAlert(cb.ID, "Неизвестная команда")
		_, _ = bot.Request(answer)
	}
}

// ---------- Обработка ICS-колбэка ----------
func handleICSCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, session *ICSActionSession) {
	chatID := session.ChatID
	messageID := session.QuestionMsgID
	data := cb.Data

	// Убираем кнопки
	edit := tgbotapi.NewEditMessageReplyMarkup(chatID, messageID, tgbotapi.InlineKeyboardMarkup{})
	_, _ = bot.Send(edit)

	switch data {
	case "ics_file":
		answer := tgbotapi.NewCallback(cb.ID, "Отправляю файл...")
		_, _ = bot.Request(answer)

		file := tgbotapi.FileBytes{
			Name:  "event.ics",
			Bytes: []byte(session.ICSData),
		}
		doc := tgbotapi.NewDocument(chatID, file)
		doc.Caption = "Готово"
		if _, err := bot.Send(doc); err != nil {
			log.Printf("Ошибка отправки ICS: %v", err)
			msg := tgbotapi.NewMessage(chatID, "Не удалось отправить файл.")
			_, _ = bot.Send(msg)
		} else {
			_, _ = bot.Send(tgbotapi.NewDeleteMessage(chatID, messageID))
		}

	case "ics_calendar":
		answer := tgbotapi.NewCallback(cb.ID, "Добавляю в календарь...")
		_, _ = bot.Request(answer)

		if iCloudCalendar == nil {
			msg := tgbotapi.NewMessage(chatID, "Календарь iCloud не настроен.")
			_, _ = bot.Send(msg)
			break
		}
		err := iCloudCalendar.CreateEvent("work/", session.Summary, session.Location, session.Start, session.End)
		if err != nil {
			log.Printf("Ошибка создания события в iCloud: %v", err)
			msg := tgbotapi.NewMessage(chatID, fmt.Sprintf("Не удалось создать событие в iCloud: %v", err))
			_, _ = bot.Send(msg)
		} else {
			//_, _ = bot.Send(tgbotapi.NewDeleteMessage(chatID, messageID))
			//msg := tgbotapi.NewMessage(chatID, "✅ Событие добавлено в ваш календарь iCloud!")
			newText := strings.Replace(cb.Message.Text, "❓ Выберите действие:", "✅ Событие добавлено в календарь", 1)
			msg := tgbotapi.NewEditMessageText(cb.Message.Chat.ID, cb.Message.MessageID, newText)
			_, _ = bot.Send(msg)
		}

	default:
		answer := tgbotapi.NewCallbackWithAlert(cb.ID, "Неизвестное действие")
		_, _ = bot.Request(answer)
	}

	// Удаляем сессию
	icsSessionsMu.Lock()
	delete(icsSessions, chatID)
	icsSessionsMu.Unlock()
}

// ---------- Обработка команд ----------
func handleCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	switch msg.Command() {
	case "start":
		handleStartCommand(bot, msg.Chat.ID)
	case "models":
		handleModelsCommand(bot, msg.Chat.ID)
	default:
		reply := tgbotapi.NewMessage(msg.Chat.ID, "Неизвестная команда. Используйте /start для справки.")
		_, _ = bot.Send(reply)
	}
}

func handleStartCommand(bot *tgbotapi.BotAPI, chatID int64) {
	welcomeText := `Привет! Я умею превращать текстовые сообщения во встречи в формате ICS.

• Пришли мне **оригинальное** сообщение — я спрошу, нужно ли его обработать.
• Если **переслать** сообщение от другого пользователя — я сразу попробую создать встречу.
• После обработки я покажу сводку и предложу получить ICS-файл или добавить событие в календарь iCloud (если он настроен).`
	reply := tgbotapi.NewMessage(chatID, welcomeText)
	_, _ = bot.Send(reply)
}

// ---------- Команда /models ----------
type modelResponse struct {
	Data []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"data"`
}

func handleModelsCommand(bot *tgbotapi.BotAPI, chatID int64) {
	msg := tgbotapi.NewMessage(chatID, "Запрашиваю список моделей у OpenRouter...")
	sentMsg, err := bot.Send(msg)
	if err != nil {
		log.Printf("Ошибка отправки: %v", err)
		return
	}

	req, _ := http.NewRequest("GET", "https://openrouter.ai/api/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+os.Getenv("OPENROUTER_API_KEY"))
	req.Header.Set("HTTP-Referer", "https://t.me/CalendarBoosterBot")
	req.Header.Set("X-Title", "Telegram ICS Bot")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		editErrorMessage(bot, chatID, sentMsg.MessageID, "Ошибка при обращении к OpenRouter.")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		editErrorMessage(bot, chatID, sentMsg.MessageID, fmt.Sprintf("OpenRouter вернул ошибку: %s", resp.Status))
		return
	}

	var modelsResp modelResponse
	if err := json.NewDecoder(resp.Body).Decode(&modelsResp); err != nil {
		editErrorMessage(bot, chatID, sentMsg.MessageID, "Ошибка при обработке ответа.")
		return
	}

	var sb strings.Builder
	sb.WriteString("Бесплатные модели OpenRouter:\n\n")
	for _, model := range modelsResp.Data {
		if !strings.HasSuffix(model.ID, ":free") {
			continue
		}
		sb.WriteString(fmt.Sprintf("<b>%s</b>\n", model.ID))
		if model.Name != "" && model.Name != model.ID {
			sb.WriteString(fmt.Sprintf("<i>%s</i>\n", model.Name))
		}
		if model.Description != "" {
			sb.WriteString(fmt.Sprintf("%s\n", model.Description))
		}
		sb.WriteString("\n")
	}
	if sb.Len() == len("Бесплатные модели OpenRouter:\n\n") {
		sb.WriteString("Бесплатные модели временно недоступны.")
	}

	responseText := sb.String()
	if len(responseText) > 4096 {
		parts := splitMessage(responseText, 4000)
		for i, part := range parts {
			if i == 0 {
				edit := tgbotapi.NewEditMessageText(chatID, sentMsg.MessageID, part)
				edit.ParseMode = "HTML"
				_, _ = bot.Send(edit)
			} else {
				newMsg := tgbotapi.NewMessage(chatID, part)
				newMsg.ParseMode = "HTML"
				_, _ = bot.Send(newMsg)
			}
		}
		return
	}
	edit := tgbotapi.NewEditMessageText(chatID, sentMsg.MessageID, responseText)
	edit.ParseMode = "HTML"
	_, _ = bot.Send(edit)
}

// ---------- LLM и ICS обработка ----------
func processWithLLM(bot *tgbotapi.BotAPI, ai *openai.Client, chatID int64, text string, questionMsgID int) {
	chatAction := tgbotapi.NewChatAction(chatID, tgbotapi.ChatTyping)
	_, _ = bot.Send(chatAction)

	responseText, err := callLLM(ai, text)
	if err != nil {
		reply := fmt.Sprintf("Ошибка LLM: %v", err)
		sendOrEdit(bot, chatID, questionMsgID, reply)
		return
	}

	icsContent := extractICS(responseText)
	if icsContent == "" {
		sendOrEdit(bot, chatID, questionMsgID, responseText)
		return
	}

	details, err := parseICSDetails(icsContent)
	if err != nil {
		log.Printf("Ошибка парсинга ICS: %v", err)
		sendOrEdit(bot, chatID, questionMsgID, "Не удалось разобрать полученное событие. Попробуйте ещё раз.")
		return
	}

	// Формируем сообщение с кнопками выбора действия
	msgText := formatEventInfo(details)
	var buttons []tgbotapi.InlineKeyboardButton
	buttons = append(buttons, tgbotapi.NewInlineKeyboardButtonData("Получить ICS файл", "ics_file"))
	if iCloudCalendar != nil {
		buttons = append(buttons, tgbotapi.NewInlineKeyboardButtonData("Добавить в календарь", "ics_calendar"))
	}
	keyboard := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(buttons...))

	// Отправляем или редактируем сообщение
	if questionMsgID != 0 {
		edit := tgbotapi.NewEditMessageText(chatID, questionMsgID, msgText)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &keyboard
		_, err = bot.Send(edit)
		if err != nil {
			log.Printf("Не удалось редактировать сообщение: %v", err)
			// fallback
			msg := tgbotapi.NewMessage(chatID, msgText)
			msg.ParseMode = "HTML"
			msg.ReplyMarkup = keyboard
			sent, _ := bot.Send(msg)
			if sent.MessageID != 0 {
				questionMsgID = sent.MessageID
			}
		}
	} else {
		msg := tgbotapi.NewMessage(chatID, msgText)
		msg.ParseMode = "HTML"
		msg.ReplyMarkup = keyboard
		sent, err := bot.Send(msg)
		if err != nil {
			log.Printf("Ошибка отправки сообщения: %v", err)
			return
		}
		questionMsgID = sent.MessageID
	}

	// Сохраняем сессию
	icsSessionsMu.Lock()
	if old, ok := icsSessions[chatID]; ok {
		_, _ = bot.Send(tgbotapi.NewDeleteMessage(chatID, old.QuestionMsgID))
	}
	icsSessions[chatID] = &ICSActionSession{
		ChatID:        chatID,
		QuestionMsgID: questionMsgID,
		ICSData:       icsContent,
		Summary:       details.Summary,
		Location:      details.Location,
		Start:         details.Start,
		End:           details.End,
	}
	icsSessionsMu.Unlock()
}

func formatEventInfo(details *EventDetails) string {
	var sb strings.Builder
	sb.WriteString("<b>Событие успешно обработано!</b>\n\n")
	sb.WriteString(fmt.Sprintf("<b>Название:</b> %s\n", details.Summary))
	if details.Location != "" {
		sb.WriteString(fmt.Sprintf("<b>Место:</b> %s\n", details.Location))
	}
	sb.WriteString(fmt.Sprintf("<b>Начало:</b> %s\n", details.Start.Format("02.01.2006 15:04")))
	sb.WriteString(fmt.Sprintf("<b>Окончание:</b> %s\n", details.End.Format("02.01.2006 15:04")))
	sb.WriteString("\n❓ Выберите действие:")

	return sb.String()
}

// ---------- Вспомогательные функции ----------
type EventDetails struct {
	Summary  string
	Location string
	Start    time.Time
	End      time.Time
}

func extractICS(text string) string {
	start := strings.Index(text, "BEGIN:VCALENDAR")
	if start == -1 {
		return ""
	}
	end := strings.Index(text[start:], "END:VCALENDAR")
	if end == -1 {
		return ""
	}
	end += start + len("END:VCALENDAR")
	return text[start:end]
}

func sendOrEdit(bot *tgbotapi.BotAPI, chatID int64, msgID int, text string) {
	if msgID != 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		_, _ = bot.Send(edit)
	} else {
		msg := tgbotapi.NewMessage(chatID, text)
		_, _ = bot.Send(msg)
	}
}

func splitMessage(text string, chunkSize int) []string {
	var chunks []string
	for len(text) > 0 {
		if len(text) <= chunkSize {
			chunks = append(chunks, text)
			break
		}
		splitIndex := strings.LastIndex(text[:chunkSize], "\n")
		if splitIndex == -1 {
			splitIndex = chunkSize
		}
		chunks = append(chunks, text[:splitIndex])
		text = text[splitIndex:]
	}
	return chunks
}

func editErrorMessage(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string) {
	edit := tgbotapi.NewEditMessageText(chatID, messageID, text)
	_, _ = bot.Send(edit)
}