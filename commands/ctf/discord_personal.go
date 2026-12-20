package ctf

import (
	"blue/database"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func personalButton() map[string]any { return discordButton("My CTFs", "ctf_mine:0", 2, false) }
func calendarButton(id int) map[string]any {
	label := "Add to calendar"
	if id == 0 {
		label = "Export calendar"
	}
	return discordButton(label, "ctf_calendar:"+strconv.Itoa(id), 2, false)
}
func registrationButton(id int, registered bool) map[string]any {
	if registered {
		return discordButton("Undo registration status", "ctf_unregistered:"+strconv.Itoa(id), 2, false)
	}
	return discordButton("I’m registered", "ctf_registered:"+strconv.Itoa(id), 3, false)
}

func (d *discordService) registration(id int, uid int64, value bool) map[string]any {
	var changed bool
	err := db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		var err error
		changed, err = tx.SetRegistered(uid, value)
		return err
	})
	if err != nil {
		return discordText("Could not save your registration status. Try again.")
	}
	if !changed {
		return discordText("Join an active CTF first.")
	}
	text := "Registration status cleared. You’re still signed up on Discord."
	if value {
		text = "You marked yourself registered on the competition website. Blue only records your status and does not submit a registration."
	}
	out := discordText(text)
	out["components"] = []map[string]any{discordRow(registrationButton(id, value), personalButton(), calendarButton(id))}
	return out
}

func (d *discordService) myEvents(uid int64, page int) map[string]any {
	events, err := db.PersonalEvents(d.ctx, d.guild, uid)
	if err != nil {
		return discordText("Could not load your CTFs.")
	}
	if len(events) == 0 {
		out := discordText("**My CTFs**\nYou haven’t joined any live or upcoming CTFs yet.")
		out["components"] = []map[string]any{discordRow(discordButton("Next 2 weeks", "ctf_browse:upcoming", 1, false), discordButton("Next 2 months", "ctf_browse:months", 2, false))}
		return out
	}
	pages := (len(events) + discordSchedulePageSize - 1) / discordSchedulePageSize
	page = min(max(0, page), pages-1)
	lines := []string{fmt.Sprintf("**My CTFs · %d events**", len(events))}
	var options []map[string]any
	for _, e := range events[page*discordSchedulePageSize : min(len(events), (page+1)*discordSchedulePageSize)] {
		status := "Registration unconfirmed"
		if e.Registered {
			status = "Registered ✓"
		}
		when := fmt.Sprintf("<t:%d:f>", e.Start.Unix())
		if !e.Start.After(time.Now()) {
			when = fmt.Sprintf("Live · ends <t:%d:R>", e.End.Unix())
		}
		lines = append(lines, fmt.Sprintf("**%s** · %s\n%s", discordLimit(discordInline(e.Title), 85), when, status))
		options = append(options, map[string]any{"label": discordLimit(discordPlain(e.Title), 100), "description": e.Start.In(appLocation()).Format("02 Jan 2006") + " · " + status, "value": strconv.Itoa(e.ID)})
	}
	buttons := []map[string]any{calendarButton(0)}
	if pages > 1 {
		lines = append(lines, fmt.Sprintf("Page %d of %d", page+1, pages))
		buttons = append(buttons, discordButton("Previous", "ctf_mypage:"+strconv.Itoa(page-1), 2, page == 0), discordButton("Next", "ctf_mypage:"+strconv.Itoa(page+1), 2, page+1 == pages))
	}
	out := discordText(strings.Join(lines, "\n\n"))
	out["components"] = []map[string]any{discordRow(map[string]any{"type": 3, "custom_id": "ctf_pick", "placeholder": "Open an event", "options": options}), discordRow(buttons...)}
	return out
}

const icsTime = "20060102T150405Z"

type calendarFile []byte

func makeCalendar(events []database.PersonalEvent, guild string, now time.Time) calendarFile {
	var b bytes.Buffer
	line := func(s string) {
		for len(s) > 75 {
			n := 75
			for !utf8.RuneStart(s[n]) {
				n--
			}
			b.WriteString(s[:n] + "\r\n")
			s = " " + s[n:]
		}
		b.WriteString(s + "\r\n")
	}
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//Blue//CTF Calendar//EN")
	escape := strings.NewReplacer("\\", "\\\\", ";", "\\;", ",", "\\,")
	for _, e := range events {
		line("BEGIN:VEVENT")
		line(fmt.Sprintf("UID:%s-%d@blue.invalid", guild, e.ID))
		line("DTSTAMP:" + now.UTC().Format(icsTime))
		line("DTSTART:" + e.Start.UTC().Format(icsTime))
		line("DTEND:" + e.End.UTC().Format(icsTime))
		line("SUMMARY:" + escape.Replace(strings.Join(strings.Fields(e.Title), " ")))
		line("END:VEVENT")
	}
	line("END:VCALENDAR")
	return b.Bytes()
}

func (d *discordService) calendar(uid int64, id int) map[string]any {
	var events []database.PersonalEvent
	if id == 0 {
		var err error
		events, err = db.PersonalEvents(d.ctx, d.guild, uid)
		if err != nil {
			return discordText("Could not load your calendar.")
		}
		if len(events) == 0 {
			return discordText("Join a live or upcoming CTF before exporting your calendar.")
		}
	} else {
		event, err := db.GetDiscordCTFEvent(id)
		if err != nil || !event.FinishTime.After(time.Now()) {
			return discordText("This event is no longer available.")
		}
		events = []database.PersonalEvent{{ID: id, Title: event.Title, Start: event.StartTime, End: event.FinishTime}}
	}
	out := discordText("Import the attached .ics file into Apple Calendar, Outlook or Google Calendar. This is a snapshot. Export again if dates change.")
	if len(events) == 1 {
		e := events[0]
		params := url.Values{"action": {"TEMPLATE"}, "text": {e.Title}, "dates": {e.Start.UTC().Format(icsTime) + "/" + e.End.UTC().Format(icsTime)}}
		link := "https://calendar.google.com/calendar/render?" + params.Encode()
		if len(link) <= 512 {
			out["components"] = []map[string]any{discordRow(map[string]any{"type": 2, "style": 5, "label": "Add to Google Calendar", "url": link})}
		}
	}
	out["_calendar"] = makeCalendar(events, d.guild, time.Now())
	return out
}

func calendarPayload(message map[string]any, file calendarFile) (*bytes.Buffer, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	data, err := json.Marshal(message)
	if err != nil {
		return nil, "", err
	}
	if err = w.WriteField("payload_json", string(data)); err != nil {
		return nil, "", err
	}
	part, err := w.CreateFormFile("files[0]", "blue.ics")
	if err != nil {
		return nil, "", err
	}
	if _, err = part.Write(file); err != nil {
		return nil, "", err
	}
	if err = w.Close(); err != nil {
		return nil, "", err
	}
	return &buf, w.FormDataContentType(), nil
}
