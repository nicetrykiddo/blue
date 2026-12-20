package ctf

import (
	"blue/database"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

func (d *discordService) matchEvents(query string) ([]database.CalendarChoice, error) {
	ctx, cancel := context.WithTimeout(d.ctx, 1500*time.Millisecond)
	defer cancel()
	all, err := db.CalendarChoices(ctx, d.guild)
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	var matches []database.CalendarChoice
	for _, e := range all {
		if strings.Contains(strings.ToLower(e.Title), query) || strconv.Itoa(e.ID) == strings.TrimPrefix(query, "#") {
			matches = append(matches, e)
		}
	}
	return matches, nil
}

func (d *discordService) eventChoices(i discordInteraction) map[string]any {
	choices := []map[string]any{}
	for _, opt := range i.Data.Options {
		var query string
		if opt.Name != "event" || json.Unmarshal(opt.Value, &query) != nil {
			continue
		}
		events, err := d.matchEvents(query)
		if err != nil {
			break
		}
		for _, e := range events {
			label := e.Start.In(appLocation()).Format("02 Jan 2006 15:04 MST")
			if e.Live {
				label = "LIVE · " + label
			}
			if e.Players > 0 {
				label += " · " + strconv.Itoa(e.Players) + " joined"
			}
			name := discordLimit(strings.Join(strings.Fields(e.Title), " "), 96-discordTextLength(label)) + " · " + label
			choices = append(choices, map[string]any{"name": name, "value": strconv.Itoa(e.ID)})
			if len(choices) == 25 {
				break
			}
		}
		break
	}
	return map[string]any{"choices": choices}
}
