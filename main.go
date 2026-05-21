package main

import (
	"log"
	"os"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Глобальный объект для работы с iCloud
var iCloudCalendar *ICloudCalendar

func main() {

	//Setting ENVs
	botToken := os.Getenv("TELEGRAM_BOT_TOKEN")
	openrouterToken := os.Getenv("OPENROUTER_API_KEY")
	openrouterModel := os.Getenv("OPENROUTER_MODEL")
	if openrouterModel == "" {
		//openrouterModel = "baidu/cobuddy:free"
		openrouterModel = "deepseek/deepseek-v4-flash:free"
	}

	// --- Настройка iCloud ---
	appleID := os.Getenv("APPLE_ID_KEY")
	icloudAppPassword := os.Getenv("ICLOUD_APP_PASSWORD")

	if appleID != "" && icloudAppPassword != "" {
		var err error
		iCloudCalendar, err = NewICloudCalendar(appleID, icloudAppPassword)
		if err != nil {
			log.Printf("ПРЕДУПРЕЖДЕНИЕ: Не удалось подключиться к iCloud: %v. Создание событий в iCloud будет недоступно.", err)
			iCloudCalendar = nil
		} else {
			log.Println("iCloud: успешное подключение.")
		}
	} else {
		log.Println("ПЕРЕДУПРЕЖДЕНИЕ: Не указаны APPLE_ID_KEY и ICLOUD_APP_PASSWORD. Функция создания событий в iCloud отключена.")
	}
	// --- Конец настройки iCloud ---

	bot, err := tgbotapi.NewBotAPI(botToken)
	if err != nil {
		log.Panic(err)
	}
	bot.Debug = false
	log.Printf("Бот %s запущен", bot.Self.UserName)

	openaiClient := initOpenRouterClient(openrouterToken)

	u := tgbotapi.NewUpdate(0)
	u.Timeout = 60
	updates := bot.GetUpdatesChan(u)

	for update := range updates {
		if update.Message != nil {
			handleMessage(bot, openaiClient, update.Message)
		} else if update.CallbackQuery != nil {
			handleCallback(bot, openaiClient, update.CallbackQuery)
		}
	}
}
