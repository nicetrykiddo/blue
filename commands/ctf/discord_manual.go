package ctf

import (
	"blue/database"
	"fmt"
	"log"
	"strings"
	"time"
)

type discordModalField struct {
	CustomID string   `json:"custom_id"`
	Value    string   `json:"value"`
	Values   []string `json:"values"`
}

type discordModalComponent struct {
	Component  discordModalField   `json:"component"`
	Components []discordModalField `json:"components"`
}

func discordAddModal() map[string]any {
	field := func(id, label, help string, style, maxLength int, required bool) map[string]any {
		return map[string]any{
			"type": 18, "label": label, "description": help,
			"component": map[string]any{
				"type": 4, "custom_id": id, "style": style, "max_length": maxLength, "required": required,
			},
		}
	}
	timeHint := "YYYY-MM-DD HH:MM in " + appLocation().String() + ", or ISO time with offset"
	return map[string]any{
		"custom_id": "ctf_add", "title": "Add a CTF",
		"components": []map[string]any{
			field("title", "Event name", "The name shown on the schedule", 1, 120, true),
			field("start", "Starts", timeHint, 1, 40, true),
			field("finish", "Ends", timeHint, 1, 40, true),
			field("url", "Organizer or registration link", "Include https:// or leave it blank", 1, 512, false),
			field("notes", "Description and prizes", "Put prizes at the end on a new line beginning with Prizes:", 2, 2000, false),
		},
	}
}

func parseDiscordManualCTF(components []discordModalComponent, now time.Time) (*database.CTFEvent, error) {
	fields := make(map[string]string)
	for _, row := range components {
		fields[row.Component.CustomID] = strings.TrimSpace(row.Component.Value)
	}
	title := strings.Join(strings.Fields(fields["title"]), " ")
	if title == "" || discordTextLength(title) > 120 {
		return nil, fmt.Errorf("Enter an event name of up to 120 characters.")
	}
	readTime := func(value string) (time.Time, error) {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			return parsed, nil
		}
		return time.ParseInLocation("2006-01-02 15:04", value, appLocation())
	}
	start, err := readTime(fields["start"])
	if err != nil {
		return nil, fmt.Errorf("Enter the start as YYYY-MM-DD HH:MM in %s, or an ISO timestamp with an offset.", appLocation())
	}
	finish, err := readTime(fields["finish"])
	if err != nil || !finish.After(start) || !finish.After(now) {
		return nil, fmt.Errorf("The end time must be later than both the start time and now.")
	}
	site := httpURL(fields["url"])
	if fields["url"] != "" && (site == "" || len(site) > 512) {
		return nil, fmt.Errorf("Enter a valid website starting with https:// or http://, or leave it blank.")
	}
	notes, prizes, _ := strings.Cut("\n"+strings.ReplaceAll(fields["notes"], "\r\n", "\n"), "\nPrizes:")
	return &database.CTFEvent{
		Source: "manual", Title: title, URL: site,
		Description: strings.TrimSpace(notes), Prizes: strings.TrimSpace(prizes),
		StartTime: start.UTC(), FinishTime: finish.UTC(),
	}, nil
}

func (d *discordService) addManualCTF(components []discordModalComponent, owner bool) map[string]any {
	event, err := parseDiscordManualCTF(components, time.Now())
	if err != nil {
		return discordText(err.Error() + "\nUse **Add a CTF** to try again.")
	}
	id, err := db.SaveDiscordManualCTF(d.ctx, d.guild, event)
	if err != nil {
		log.Printf("Discord manual CTF: %v", err)
		return discordText("Could not save the CTF. Please try again.")
	}
	card := d.details(id, false, true, owner)
	if card["embeds"] != nil {
		content := card["content"].(string)
		card["content"] = strings.TrimSpace("This event is on the CTF calendar.\n" + content)
	}
	return card
}
