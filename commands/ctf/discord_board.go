package ctf

import (
	"blue/database"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const discordRoundupTitle = "**Daily CTF roundup**"

const (
	scheduleFortnight = 14
	scheduleTwoMonths = 0 // fixed day counts remain available to /upcomingctfs
	calendarFetchDays = 62
)

func scheduleEnd(now time.Time, days int) time.Time {
	if days != scheduleTwoMonths {
		return now.AddDate(0, 0, days)
	}
	// Clamp month ends, e.g. December 31 to February 28.
	last := time.Date(now.Year(), now.Month()+3, 0, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), now.Location())
	if now.Day() > last.Day() {
		return last
	}
	return now.AddDate(0, 2, 0)
}

func discordBoardButtons(roundup bool) map[string]any {
	buttons := []map[string]any{
		discordButton("Next 2 weeks", "ctf_browse:upcoming", 1, false),
		discordButton("Next 2 months", "ctf_browse:months", 2, false),
		discordButton("Live now", "ctf_browse:live", 2, false),
		discordButton("Add a CTF", "ctf_openadd", 2, false),
	}
	if roundup {
		buttons = append(buttons, discordButton("Refresh", "ctf_refresh_roundup", 2, false))
	} else {
		buttons = append(buttons, personalButton())
	}
	return discordRow(buttons...)
}

func (d *discordService) updateBoard() error {
	title := "CTF board"
	if name := discordLimit(discordInline(d.guildName), 100); name != "" {
		title = name + " · " + title
	}
	message := discordText("**" + title + "**\nFind a CTF, open its details, and join the team from its card. Staff can add events missing from CTFtime.")
	message["components"] = []map[string]any{discordBoardButtons(false)}
	path := "/channels/" + d.channel + "/messages"
	return db.UpdateDiscordCTFHub(d.ctx, d.guild, d.channel, func(id string) (string, error) {
		if id != "" {
			if _, err := discordRosterID(id); err != nil {
				return "", err
			}
			err := d.request(http.MethodPatch, path+"/"+id, message, true)
			if !isDiscordNotFound(err, discordUnknownMessage) {
				return id, err
			}
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := d.requestJSON(http.MethodPost, path, message, true, &created); err != nil {
			return "", err
		}
		if _, err := discordRosterID(created.ID); err != nil {
			return "", fmt.Errorf("Discord did not return a valid board message ID")
		}
		return created.ID, nil
	})
}

func (d *discordService) roundupMessage(now time.Time) (map[string]any, error) {
	events, err := db.ListDiscordUpcomingCTFEvents(now.UTC(), scheduleEnd(now, scheduleFortnight).UTC(), 0, d.guild)
	if err != nil {
		return nil, err
	}
	message := discordSchedule(events, false, scheduleFortnight, 0, now)
	rows := []map[string]any{discordBoardButtons(true)}
	if len(events) > 0 {
		// The public roundup is a snapshot. Its buttons open private, paginated views.
		picker := message["components"].([]map[string]any)[0]
		menu := picker["components"].([]map[string]any)[0]
		menu["placeholder"] = "My CTFs or open an event"
		menu["options"] = append([]map[string]any{{"label": "My CTFs", "value": "mine", "description": "Your signups, registration status and calendar"}}, menu["options"].([]map[string]any)...)
		rows = append([]map[string]any{picker}, rows...)
	} else {
		rows[0]["components"].([]map[string]any)[0] = personalButton()
	}
	message["components"] = rows
	message["content"] = discordRoundupTitle + " · " + now.Format("Mon, 2 Jan")
	if len(events) > discordSchedulePageSize {
		message["content"] = message["content"].(string) + "\nChoose **Next 2 weeks** to browse all " + strconv.Itoa(len(events)) + " events."
	}
	if len(events) == 0 {
		message["content"] = message["content"].(string) + "\nNo CTFs in the next 2 weeks. Try **Next 2 months**."
	}
	return message, nil
}

func (d *discordService) postRoundup(now time.Time) error {
	message, err := d.roundupMessage(now)
	if err != nil {
		return err
	}
	message["nonce"] = "roundup-" + now.Format("20060102")
	message["enforce_nonce"] = true
	return d.request(http.MethodPost, "/channels/"+d.channel+"/messages", message, true)
}

func refreshDiscordCalendar(now time.Time, days int, maxAge time.Duration) ([]database.CTFEvent, error) {
	return refreshEventsWithAge(fmt.Sprintf("discord-upcoming-%d", days),
		now.AddDate(0, 0, -7), now.AddDate(0, 0, days), 100, maxAge)
}

func (d *discordService) refreshRoundup(i discordInteraction) map[string]any {
	channel := i.ChannelID
	if channel == "" {
		channel = i.Message.ChannelID
	}
	if _, err := discordRosterID(i.Message.ID); err != nil || d.channel == "" ||
		i.GuildID != d.guild || channel != d.channel || i.Message.Author.ID != d.app ||
		!strings.HasPrefix(i.Message.Content, discordRoundupTitle) {
		return discordText("Open a Blue roundup in the CTF channel to refresh it.")
	}
	now := time.Now().In(appLocation())
	updated, sourceErr := refreshDiscordCalendar(now, calendarFetchDays, time.Minute)
	if err := d.editRoundup(i.Message.ID); err != nil {
		log.Printf("Discord roundup refresh: %v", err)
		return discordText("Could not update this roundup. Try **Refresh** again.")
	}
	if sourceErr != nil {
		log.Printf("Discord CTFtime roundup refresh: %v", sourceErr)
		return discordText("Signup counts updated. CTFtime is unavailable, so the roundup uses saved event details.")
	}
	if d.forum != "" {
		failed := false
		for _, event := range updated {
			if err := d.syncSignup(event.ID); err != nil && !errors.Is(err, errDiscordSignupCancelled) {
				log.Printf("Discord could not refresh signup %d: %v", event.ID, err)
				failed = true
			}
		}
		if failed {
			return discordText("Roundup refreshed from CTFtime. Some team signup posts could not be updated.")
		}
	}
	return discordText("Roundup refreshed with current CTFtime details and signup counts.")
}

func (d *discordService) editRoundup(id string) error {
	d.roundupMu.Lock()
	defer d.roundupMu.Unlock()
	message, err := d.roundupMessage(time.Now().In(appLocation()))
	if err != nil {
		return err
	}
	return d.request(http.MethodPatch, "/channels/"+d.channel+"/messages/"+id, message, true)
}

func (d *discordService) sendDailyRoundup(now time.Time) {
	if now.Hour()*60+now.Minute() < d.roundupMinute {
		return
	}
	key := "roundup:" + d.channel + ":" + now.Format("2006-01-02")
	d.deliver(key, func() error { return d.postRoundup(now) })
}

func discordUpdateModal(id int) map[string]any {
	return map[string]any{
		"custom_id": "ctf_update:" + strconv.Itoa(id), "title": "Send an event update",
		"components": []map[string]any{discordRow(map[string]any{
			"type": 4, "custom_id": "ctf_update_message", "label": "Message",
			"style": 2, "max_length": 1000, "required": true,
		})},
	}
}
