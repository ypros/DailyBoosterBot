package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	openai "github.com/sashabaranov/go-openai"
)

// headerTransport добавляет кастомные заголовки к каждому запросу.
type headerTransport struct {
	rt      http.RoundTripper
	headers map[string]string
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for key, val := range t.headers {
		req.Header.Set(key, val)
	}
	return t.rt.RoundTrip(req)
}

// openrouterModel хранит идентификатор используемой модели.
var openrouterModel string

// initOpenRouterClient создаёт клиент OpenAI, настроенный на OpenRouter.
func initOpenRouterClient(apiKey string) *openai.Client {
	config := openai.DefaultConfig(apiKey)
	config.BaseURL = "https://openrouter.ai/api/v1"

	transport := &headerTransport{
		rt: http.DefaultTransport,
		headers: map[string]string{
			"HTTP-Referer": "https://t.me/CalendarBoosterBot",
			"X-Title":      "Telegram ICS Bot",
		},
	}
	config.HTTPClient = &http.Client{Transport: transport}

	return openai.NewClientWithConfig(config)
}

// callLLM отправляет промпт в OpenRouter и возвращает ответ.
func callLLM(client *openai.Client, userMessage string) (string, error) {
	ctx := context.Background()
	resp, err := client.CreateChatCompletion(ctx, openai.ChatCompletionRequest{
		Model: openrouterModel,
		Messages: []openai.ChatCompletionMessage{
			{
				Role:    openai.ChatMessageRoleSystem,
				Content: "Ты — ассистент, который извлекает встречи из сообщений и представляет их в формате ICS (iCalendar).",
			},
			{
				Role: openai.ChatMessageRoleUser,
				Content: fmt.Sprintf(`Попробуй создать из сообщения встречу в формате ics, определи тему встречи, дату, время и место.
					Правило: Если год в тексте НЕ указан явно: используй текущий год: %s.
					Сообщение: %s`, strconv.Itoa(time.Now().Year()), userMessage),
			},
		},
	})
	if err != nil {
		return "", fmt.Errorf("запрос к OpenRouter: %w", err)
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("пустой ответ от модели")
	}
	return resp.Choices[0].Message.Content, nil
}