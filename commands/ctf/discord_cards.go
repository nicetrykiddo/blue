package ctf

import (
	"blue/database"
	"fmt"
	"html"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var discordParagraphs = regexp.MustCompile("(?i)</?(?:br|p|div|li|ul|ol)(?:\\s[^>]*)?\\s*/?>")
var discordHTMLTags = regexp.MustCompile("</?[a-zA-Z][a-zA-Z0-9]*(?:\\s[^>]*)?\\s*/?>")

func discordPlain(value string) string {
	value = discordParagraphs.ReplaceAllString(value, "\n")
	value = html.UnescapeString(discordHTMLTags.ReplaceAllString(value, ""))
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	lines := strings.Split(value, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	value = strings.Join(lines, "\n")
	for strings.Contains(value, "\n\n\n") {
		value = strings.ReplaceAll(value, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(value)
}

func discordInline(value string) string {
	value = strings.Join(strings.Fields(discordPlain(value)), " ")
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "~", "\\~", "[", "\\[", "]", "\\]").Replace(value)
}

func discordButton(label, customID string, style int, disabled bool) map[string]any {
	return map[string]any{"type": 2, "label": label, "custom_id": customID, "style": style, "disabled": disabled}
}

func discordRow(components ...map[string]any) map[string]any {
	return map[string]any{"type": 1, "components": components}
}

func inviteButton(id int) map[string]any {
	return discordButton("Team access", "ctf_invite:"+strconv.Itoa(id), 2, false)
}

func discordEventCard(title string, e database.CTFEvent, now time.Time) map[string]any {
	id := strconv.Itoa(e.ID)
	schedule := fmt.Sprintf("**Starts** <t:%d:F> · <t:%d:R>\n**Ends** <t:%d:F>\n**Discord signups** %d", e.StartTime.Unix(), e.StartTime.Unix(), e.FinishTime.Unix(), e.VoteCount)
	if format := discordPlain(e.Format); format != "" {
		schedule += "\n**Format** " + discordLimit(discordInline(format), 80)
	}
	prizes := discordLimit(discordPlain(e.Prizes), 1600)
	description := discordLimit(discordPlain(e.Description), 3400-discordTextLength(prizes))
	details := []string{schedule}
	if description != "" {
		details = append(details, "**About the event**\n"+description)
	}
	if prizes != "" {
		details = append(details, "**Prizes**\n"+prizes)
	}

	embed := map[string]any{
		"title": discordLimit(fmt.Sprintf("#%d · %s", e.ID, discordPlain(e.Title)), 230),
		"color": 0x5275de,
	}
	site, listing := httpURL(e.URL), httpURL(e.CTFTimeURL)
	if listing == "" && e.CTFTimeID.Valid && e.CTFTimeID.Int64 > 0 {
		listing = fmt.Sprintf("https://ctftime.org/event/%d/", e.CTFTimeID.Int64)
	}
	if site != "" {
		embed["url"] = site
		details = append(details, "Join here to plan with the team. Check the organizer’s site for registration.")
	} else {
		if listing != "" {
			embed["url"] = listing
		}
		details = append(details, "The organizer’s site isn’t listed yet. You can still join the team and check back for updates.")
	}
	embed["description"] = strings.Join(details, "\n\n")
	buttons := []map[string]any{
		discordButton("Join and get reminders", "ctf_join:"+id, 3, !e.FinishTime.After(now)),
		discordButton("Leave", "ctf_leave:"+id, 2, false),
	}
	if e.CTFTimeID.Valid {
		buttons = append(buttons, discordButton("Refresh from CTFtime", "ctf_refresh:"+id, 2, false))
	}
	if site != "" {
		buttons = append(buttons, map[string]any{"type": 2, "style": 5, "label": "Organizer site", "url": site})
	}
	if listing != "" {
		buttons = append(buttons, map[string]any{"type": 2, "style": 5, "label": "CTFtime listing", "url": listing})
	}
	out := discordText(title)
	out["embeds"] = []map[string]any{embed}
	out["components"] = []map[string]any{discordRow(buttons...), discordRow(discordButton("View team", "ctf_team:"+id, 2, false), inviteButton(e.ID), registrationButton(e.ID, false), calendarButton(e.ID))}
	return out
}

const discordSchedulePageSize = 10

func (d *discordService) roster(id, page int) map[string]any {
	event, err := db.GetDiscordCTFEvent(id)
	if err != nil {
		return discordText("CTF not found.")
	}
	people, err := db.ListDiscordCTFParticipants(id)
	if err != nil {
		return discordText("Could not load the team.")
	}
	const pageSize = 14
	pages := max(1, (len(people)+pageSize-1)/pageSize)
	page = min(max(0, page), pages-1)
	title := discordLimit(discordInline(event.Title), 128)
	registered := 0
	for _, p := range people {
		if p.Registered {
			registered++
		}
	}
	lines := []string{fmt.Sprintf("**%s · %d signed up**\n%d/%d marked registered on the website (self-reported)", title, len(people), registered, len(people))}
	if len(people) == 0 {
		lines = append(lines, "This event is still looking for teammates.")
	}
	for _, person := range people[page*pageSize : min((page+1)*pageSize, len(people))] {
		name := strings.Join(strings.Fields(person.FirstName+" "+person.LastName), " ")
		if name == "" {
			name = person.Username
		}
		if name == "" {
			name = strconv.FormatInt(person.UserID, 10)
		}
		status := "unconfirmed"
		if person.Registered {
			status = "registered ✓"
		}
		lines = append(lines, "- "+discordLimit(discordInline(name), 70)+" · "+status)
	}
	if pages > 1 {
		lines = append(lines, fmt.Sprintf("Page %d of %d", page+1, pages))
	}
	out := discordText(strings.Join(lines, "\n"))
	out["components"] = []map[string]any{}
	if pages > 1 {
		buttonID := func(p int) string { return fmt.Sprintf("ctf_team_page:%d:%d", id, p) }
		out["components"] = []map[string]any{discordRow(
			discordButton("Previous", buttonID(page-1), 2, page == 0),
			discordButton("Next", buttonID(page+1), 2, page+1 == pages),
		)}
	}
	return out
}

func discordSchedule(events []database.CTFEvent, live bool, days, page int, now time.Time) map[string]any {
	title := fmt.Sprintf("CTF schedule · next %d days", days)
	if days == scheduleTwoMonths {
		title = "CTF schedule · next 2 months"
	} else if days == scheduleFortnight {
		title = "CTF schedule · next 2 weeks"
	}
	mode := "upcoming"
	if live {
		title = "Live CTFs"
		mode = "live"
	}
	var controls []map[string]any
	if !live && days == scheduleFortnight {
		controls = append(controls, discordButton("Next 2 months", "ctf_list:upcoming:0:0", 2, false))
	} else {
		controls = append(controls, discordButton("Next 2 weeks", "ctf_list:upcoming:14:0", 2, false))
		if live || days != scheduleTwoMonths {
			controls = append(controls, discordButton("Next 2 months", "ctf_list:upcoming:0:0", 2, false))
		}
	}
	if len(events) == 0 {
		out := discordText("**" + title + "**\nNo events in this window.")
		out["embeds"], out["components"] = []any{}, []map[string]any{discordRow(controls...)}
		return out
	}
	pages := (len(events) + discordSchedulePageSize - 1) / discordSchedulePageSize
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	first := page * discordSchedulePageSize
	end := first + discordSchedulePageSize
	if end > len(events) {
		end = len(events)
	}
	options := make([]map[string]any, 0, end-first)
	lines := make([]string, 0, end-first+4)
	group := ""
	for _, event := range events[first:end] {
		bucket := "Next 7 days"
		when := fmt.Sprintf("<t:%d:f>", event.StartTime.Unix())
		if !event.StartTime.After(now) {
			bucket, when = "Live now", fmt.Sprintf("Ends <t:%d:R>", event.FinishTime.Unix())
		} else if event.StartTime.After(now.AddDate(0, 0, 14)) {
			bucket = "Later"
		} else if event.StartTime.After(now.AddDate(0, 0, 7)) {
			bucket = "Following 7 days"
		}
		if bucket != group {
			lines = append(lines, "\n**"+bucket+"**")
			group = bucket
		}
		name := discordLimit(discordInline(event.Title), 125)
		signups := ""
		if event.VoteCount > 0 {
			signups = fmt.Sprintf(" · **%d signed up**", event.VoteCount)
		}
		lines = append(lines, fmt.Sprintf("**%s** · %s%s", name, when, signups))
		label := discordLimit(discordPlain(event.Title), 100)
		options = append(options, map[string]any{"label": label, "description": event.StartTime.In(appLocation()).Format("02 Jan 2006 · 15:04 MST"), "value": strconv.Itoa(event.ID)})
	}
	out := discordText("")
	out["embeds"] = []map[string]any{{
		"title": title, "description": strings.TrimSpace(strings.Join(lines, "\n")), "color": 0x5275de,
		"footer": map[string]any{"text": fmt.Sprintf("%d events · page %d of %d", len(events), page+1, pages)},
	}}
	out["components"] = []map[string]any{
		discordRow(map[string]any{"type": 3, "custom_id": "ctf_pick", "placeholder": "Open an event for details and signups", "options": options}),
	}
	if pages > 1 {
		id := func(p int) string { return fmt.Sprintf("ctf_list:%s:%d:%d", mode, days, p) }
		controls = append([]map[string]any{
			discordButton("Previous", id(page-1), 2, page == 0),
			discordButton("Next", id(page+1), 2, page+1 == pages),
		}, controls...)
	}
	out["components"] = append(out["components"].([]map[string]any), discordRow(controls...))
	return out
}

func (d *discordService) scheduleCard(live bool, days, page int) map[string]any {
	events, err := d.discordEvents(live, days)
	if err != nil {
		out := discordText("Could not load CTFs.")
		out["embeds"], out["components"] = []any{}, []any{}
		return out
	}
	return discordSchedule(events, live, days, page, time.Now().In(appLocation()))
}

func (d *discordService) details(id int, refresh, staff, owner bool) map[string]any {
	return d.eventDetails(id, refresh, staff, owner, "")
}
func (d *discordService) eventDetails(id int, refresh, staff, owner bool, viewer string) map[string]any {
	cancelled, err := db.IsDiscordCTFCancelled(d.ctx, d.guild, id)
	if err != nil {
		return discordText("Could not load the event signup.")
	}
	if cancelled {
		return discordText(signupResetMessage)
	}
	event, err := db.GetDiscordCTFEvent(id)
	if err != nil {
		return discordText("CTF not found.")
	}
	label := ""
	if refresh && event.CTFTimeID.Valid {
		if err := refreshCTFTimeEvent(d.ctx, event.CTFTimeID.Int64); err != nil {
			log.Printf("Discord CTFtime event refresh %d: %v", id, err)
			label = "CTFtime is unavailable. Showing saved details."
		} else {
			updated, err := db.GetDiscordCTFEvent(id)
			if err == nil {
				event, label = updated, "Refreshed from CTFtime."
				if err := d.syncSignup(id); err != nil {
					log.Printf("Discord signup refresh for %d: %v", id, err)
					label = "Refreshed from CTFtime. The original thread card could not be updated."
				}
			}
		}
	}
	out := discordEventCard(label, *event, time.Now())
	if uid, parseErr := discordRosterID(viewer); parseErr == nil {
		if people, lookupErr := db.ListDiscordCTFParticipants(id); lookupErr == nil {
			for _, p := range people {
				if p.UserID != uid {
					continue
				}
				status := "You joined on Discord. Website registration unconfirmed."
				if p.Registered {
					status = "You marked yourself registered on the website."
					row := out["components"].([]map[string]any)[1]["components"].([]map[string]any)
					row[2] = registrationButton(id, true)
				}
				label = strings.TrimSpace(label + "\n" + status)
				out["content"] = label
				break
			}
		}
	}
	post, err := db.GetDiscordCTFPost(d.ctx, d.guild, id)
	if err == nil && post.ThreadID != "" {
		out["content"] = strings.TrimSpace(label + "\nTeam thread <#" + post.ThreadID + ">")
	}
	eventID := strconv.Itoa(event.ID)
	var controls []map[string]any
	if staff && d.forum != "" && err == nil && event.FinishTime.After(time.Now()) {
		button := discordButton("Create signup", "ctf_announce:"+eventID, 1, false)
		if post.ThreadID != "" {
			button = discordButton("Ping the team", "ctf_openupdate:"+eventID, 1, false)
		}
		controls = append(controls, button)
	}
	if staff && event.FinishTime.After(time.Now()) {
		controls = append(controls, discordButton("Manage team access", "ctf_invite_manage:"+eventID, 2, false))
	}
	if owner {
		controls = append(controls, discordButton("Cancel signup", "ctf_cancel:"+eventID, 4, false))
	}
	if len(controls) > 0 {
		out["components"] = append(out["components"].([]map[string]any), discordRow(controls...))
	}
	return out
}
