package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
)

// ICloudCalendar представляет клиент для работы с календарем iCloud.
type ICloudCalendar struct {
	client  *caldav.Client
	homeSet string
}

// NewICloudCalendar создает и настраивает нового клиента для работы с iCloud CalDAV.
func NewICloudCalendar(appleID, appPassword string) (*ICloudCalendar, error) {
	if appleID == "" || appPassword == "" {
		return nil, fmt.Errorf("необходимо указать appleID и appPassword")
	}

	// 1. Создаем HTTP-клиент со встроенной поддержкой Basic Auth.
	httpClient := webdav.HTTPClientWithBasicAuth(
		&http.Client{},
		appleID,
		appPassword,
	)

	// 2. Создаем CalDAV клиент, используя подготовленный HTTP-клиент.
	caldavClient, err := caldav.NewClient(httpClient, "https://caldav.icloud.com/")
	if err != nil {
		return nil, fmt.Errorf("ошибка создания CalDAV клиента: %w", err)
	}

	// 3. Находим путь к домашней директории с календарями пользователя (Principal URL).
	principal, err := caldavClient.FindCurrentUserPrincipal(context.Background())
	if err != nil {
		return nil, fmt.Errorf("не удалось найти текущего пользователя: %w", err)
	}

	homeSet, err := caldavClient.FindCalendarHomeSet(context.Background(), principal)
	if err != nil {
		return nil, fmt.Errorf("не удалось найти домашний каталог календаря: %w", err)
	}
	log.Printf("iCloud: домашний каталог найден: %s", homeSet)

	calendars, err := caldavClient.FindCalendars(context.Background(), homeSet)
	if err != nil {
		return nil, fmt.Errorf("не удалось найти список календарей: %w", err)
	}

	for _, cal := range calendars {
		fmt.Println("Path:", cal.Path)
		fmt.Println("Name:", cal.Name)
		fmt.Println("Description:", cal.Description)
		fmt.Println("--------------")
	}

	return &ICloudCalendar{
		client:  caldavClient,
		homeSet: homeSet,
	}, nil
}

// CreateEvent создает простое событие в указанном календаре.
// calendarPath: путь к календарю (например, "/calendar/"). Можно получить через ListCalendars.
// summary: название события.
// location: место проведения.
// start: время начала.
// end: время окончания.
func (c *ICloudCalendar) CreateEvent(calendarPath, summary, location string, start, end time.Time) error {
	// 1. Создаем новый iCal-компонент события (VEVENT).
	event := ical.NewEvent()
	event.Props.SetText(ical.PropSummary, summary)
	if location != "" {
		event.Props.SetText(ical.PropLocation, location)
	}
	// Устанавливаем время в формате UTC.
	event.Props.SetDateTime(ical.PropDateTimeStart, start.UTC())
	event.Props.SetDateTime(ical.PropDateTimeEnd, end.UTC())
	event.Props.SetDateTime(ical.PropDateTimeStamp, time.Now().UTC())

	// Уникальный идентификатор события.
	uid := fmt.Sprintf("%d@telegram-bot", time.Now().UnixNano())
	event.Props.SetText(ical.PropUID, uid)

	// 2. Создаём календарь и добавляем в него событие.
	cal := ical.NewCalendar()
	cal.Children = append(cal.Children, event.Component)

	// 3. Формируем полный путь к объекту календаря.
	//    Каждый объект календаря должен иметь уникальный URL.
	objectPath := c.homeSet + calendarPath + uid + ".ics"

	cal.Props.SetText(ical.PropProductID, "-//Telegram Bot//EN")
	cal.Props.SetText(ical.PropVersion, "2.0")

	cal.Props.SetText(ical.PropCalendarScale, "GREGORIAN")

	// 4. Используем PutCalendarObject для отправки события на сервер.
	if _, err := c.client.PutCalendarObject(context.Background(), objectPath, cal); err != nil {
		return fmt.Errorf("ошибка создания события в календаре iCloud: %w", err)
	}

	log.Printf("Событие '%s' успешно создано в календаре iCloud", summary)
	return nil
}

// ListCalendars возвращает список доступных календарей пользователя.
func (c *ICloudCalendar) ListCalendars() ([]caldav.Calendar, error) {
	cals, err := c.client.FindCalendars(context.Background(), c.homeSet)
	if err != nil {
		return nil, fmt.Errorf("ошибка получения списка календарей: %w", err)
	}
	return cals, nil
}

// parseICSDetails извлекает основные поля из сырого ICS-контента.
func parseICSDetails(icsData string) (*EventDetails, error) {
	reader := bytes.NewReader([]byte(icsData))
	decoder := ical.NewDecoder(reader)
	cal, err := decoder.Decode()
	if err != nil {
		return nil, fmt.Errorf("ошибка декодирования ICS: %w", err)
	}

	var details EventDetails
	for _, child := range cal.Children {
		if child.Name == ical.CompEvent {

			details.Summary = "Новое событие"
			details.Location = ""

			summary := child.Props.Get(ical.PropSummary)
			if summary != nil {
				details.Summary = summary.Value
			}

			location := child.Props.Get(ical.PropLocation)
			if location != nil {
				details.Location = location.Value
			}

			// Парсим время
			startProp := child.Props.Get(ical.PropDateTimeStart)
			if startProp != nil {
				details.Start, _ = time.Parse("20060102T150405", startProp.Value)
			}
			if details.Start.IsZero() {
				details.Start = time.Now().Truncate(time.Hour).Add(time.Hour)
			}
			
			endProp := child.Props.Get(ical.PropDateTimeEnd)
			if endProp != nil {
				details.End, _ = time.Parse("20060102T150405", endProp.Value)
			}
			if details.End.IsZero() {
				details.End = details.Start.Add(time.Hour)
			}
			
			break
		}
	}
	return &details, nil
}
