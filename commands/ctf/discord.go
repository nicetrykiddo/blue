package ctf

import (
	"blue/database"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const discordAPI = "https://discord.com/api/v10"

type discordService struct {
	invites                    teamInvites
	token, app, guild, channel string
	forum, forumTag            string
	owner                      string
	guildName                  string
	roundupMinute              int
	roundupMu                  sync.Mutex
	key                        ed25519.PublicKey
	admins                     map[string]bool
	staffRoles                 map[string]bool
	client                     *http.Client
	ctx                        context.Context
}

type discordUser struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
}

type discordInteraction struct {
	Type          int    `json:"type"`
	ID            string `json:"id"`
	ApplicationID string `json:"application_id"`
	GuildID       string `json:"guild_id"`
	ChannelID     string `json:"channel_id"`
	Token         string `json:"token"`
	Message       struct {
		ID        string      `json:"id"`
		ChannelID string      `json:"channel_id"`
		Content   string      `json:"content"`
		Author    discordUser `json:"author"`
	} `json:"message"`
	Member struct {
		User  discordUser `json:"user"`
		Roles []string    `json:"roles"`
	} `json:"member"`
	Data struct {
		Name       string                  `json:"name"`
		CustomID   string                  `json:"custom_id"`
		Values     []string                `json:"values"`
		Components []discordModalComponent `json:"components"`
		Options    []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"options"`
	} `json:"data"`
}

// Discord snowflakes are stored as positive IDs in a Discord-only roster.
func discordRosterID(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != s {
		return 0, errors.New("invalid Discord ID")
	}
	return n, nil
}

func StartDiscord(ctx context.Context, mux *http.ServeMux) error {
	token := strings.TrimSpace(os.Getenv("DISCORD_BOT_TOKEN"))
	if token == "" {
		return nil
	}
	d := &discordService{
		token:      token,
		app:        strings.TrimSpace(os.Getenv("DISCORD_APPLICATION_ID")),
		guild:      strings.TrimSpace(os.Getenv("DISCORD_GUILD_ID")),
		channel:    strings.TrimSpace(os.Getenv("DISCORD_CTF_CHANNEL_ID")),
		forum:      strings.TrimSpace(os.Getenv("DISCORD_CTF_FORUM_ID")),
		forumTag:   strings.TrimSpace(os.Getenv("DISCORD_CTF_FORUM_TAG_ID")),
		admins:     make(map[string]bool),
		staffRoles: make(map[string]bool),
		ctx:        ctx,
		client: &http.Client{
			Timeout: 12 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	d.invites.dir = filepath.Join("/etc/blue/invites", d.guild)
	roundupTime := strings.TrimSpace(os.Getenv("DISCORD_CTF_DAILY_TIME"))
	if roundupTime == "" {
		roundupTime = "00:00"
	}
	parsed, err := time.Parse("15:04", roundupTime)
	if err != nil {
		return errors.New("DISCORD_CTF_DAILY_TIME must be HH:MM in the configured timezone")
	}
	d.roundupMinute = parsed.Hour()*60 + parsed.Minute()
	if db == nil || cfg == nil {
		return errors.New("CTF services not initialized")
	}
	for _, id := range []string{d.app, d.guild} {
		if _, err := discordRosterID(id); err != nil {
			return errors.New("DISCORD_APPLICATION_ID and DISCORD_GUILD_ID must be valid IDs")
		}
	}
	if d.channel != "" {
		if _, err := discordRosterID(d.channel); err != nil {
			return errors.New("invalid DISCORD_CTF_CHANNEL_ID")
		}
	}
	for _, entry := range []struct{ key, value string }{
		{"DISCORD_CTF_FORUM_ID", d.forum}, {"DISCORD_CTF_FORUM_TAG_ID", d.forumTag},
	} {
		if entry.value != "" {
			if _, err := discordRosterID(entry.value); err != nil {
				return fmt.Errorf("invalid %s", entry.key)
			}
		}
	}

	for _, id := range strings.Split(os.Getenv("DISCORD_ADMIN_USER_IDS"), ",") {
		id = strings.TrimSpace(id)
		if _, err := discordRosterID(id); err == nil {
			d.admins[id] = true
		}
	}
	for _, id := range strings.Split(os.Getenv("DISCORD_STAFF_ROLE_IDS"), ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, err := discordRosterID(id); err != nil || id == d.guild {
			return errors.New("DISCORD_STAFF_ROLE_IDS must contain valid role IDs and exclude @everyone")
		}
		d.staffRoles[id] = true
	}
	if guild, err := d.guildInfo(); err != nil {
		log.Printf("Discord guild lookup: %v", err)
	} else {
		d.owner, d.guildName = guild.OwnerID, guild.Name
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("DISCORD_GATEWAY")), "true") {
		if err := d.startGateway(); err != nil {
			return err
		}
	} else {
		key, err := hex.DecodeString(strings.TrimSpace(os.Getenv("DISCORD_PUBLIC_KEY")))
		if err != nil || len(key) != ed25519.PublicKeySize {
			return errors.New("invalid DISCORD_PUBLIC_KEY")
		}
		d.key = ed25519.PublicKey(key)
		path := "/discord/interactions"
		if cfg.WebhookPath == path {
			return errors.New("Discord endpoint conflicts with Telegram webhook")
		}
		mux.HandleFunc(path, d.handle)
		log.Println("Discord interactions enabled at /discord/interactions")
	}
	go d.register()
	go d.maintainInvites()
	if d.channel != "" {
		go d.schedule()
	}
	return nil
}

type discordAPIError struct {
	Status     int
	Code       int     `json:"code"`
	RetryAfter float64 `json:"retry_after"`
}

func (e *discordAPIError) Error() string {
	return fmt.Sprintf("Discord API returned HTTP %d (code %d)", e.Status, e.Code)
}

func isDiscordNotFound(err error, code int) bool {
	var apiErr *discordAPIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == code
}

func (d *discordService) request(method, path string, body any, botAuth bool) error {
	return d.requestJSON(method, path, body, botAuth, nil)
}

func (d *discordService) requestJSON(method, path string, body any, botAuth bool, out any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	return d.sendPayload(method, path, payload, "application/json", botAuth, out)
}
func (d *discordService) sendPayload(method, path string, payload io.Reader, contentType string, botAuth bool, out any) error {
	req, err := http.NewRequestWithContext(d.ctx, method, discordAPI+path, payload)
	if err != nil {
		return errors.New("could not construct Discord API request")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "DiscordBot (https://github.com/nicetrykiddo/blue, 1.0)")
	if botAuth {
		req.Header.Set("Authorization", "Bot "+d.token)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		// Do not log request URLs: interaction tokens are embedded in them.
		return errors.New("Discord API transport failed")
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, 65536)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &discordAPIError{Status: resp.StatusCode}
		_ = json.NewDecoder(limited).Decode(apiErr)
		apiErr.Status = resp.StatusCode
		return apiErr
	}
	if out != nil {
		if err := json.NewDecoder(limited).Decode(out); err != nil {
			return errors.New("invalid Discord API response")
		}
	} else {
		_, _ = io.Copy(io.Discard, limited)
	}
	return nil
}

func discordCommand(name, description string, options ...map[string]any) map[string]any {
	cmd := map[string]any{"name": name, "description": description, "type": 1}
	if len(options) > 0 {
		cmd["options"] = options
	}
	return cmd
}

func (d *discordService) register() {
	id := map[string]any{"type": 3, "name": "event", "description": "Search by CTF name or pick an event", "required": true, "autocomplete": true}
	days := map[string]any{"type": 4, "name": "days", "description": "Lookahead in days", "min_value": 1, "max_value": 90}
	cancel := discordCommand("ctfcancel", "Reset this server's CTF signup (server owner)", id)
	cancel["default_member_permissions"] = "0"
	cmds := []map[string]any{
		discordCommand("livectfs", "Show live CTFs"),
		discordCommand("upcomingctfs", "Show upcoming CTFs", days),
		discordCommand("ctf", "Show CTF details and participation buttons", id),
		discordCommand("ctfroster", "Show the Discord CTF roster", id),
		discordCommand("imout", "Leave a CTF", id),
		discordCommand("ctfhelp", "Show Blue CTF commands"),
		discordCommand("ctfsync", "Update the button board (Blue admins)"),
		discordCommand("ctfannounce", "Post a CTF signup and create its event role (Blue admins)", id),
		discordCommand("ctfupdate", "Send an update to the opted-in event role (Blue admins)", id,
			map[string]any{"type": 3, "name": "message", "description": "Event update", "required": true, "max_length": 1000}),
		cancel,
	}
	// POST upserts by name without deleting unrelated application commands.
	for _, cmd := range cmds {
		if err := d.registerCommand(cmd); err != nil {
			log.Printf("Discord command %s registration: %v", cmd["name"], err)
		}
	}
}

func (d *discordService) registerCommand(cmd map[string]any) error {
	path := "/applications/" + d.app + "/guilds/" + d.guild + "/commands"
	for attempt := 0; ; attempt++ {
		err := d.request(http.MethodPost, path, cmd, true)
		var rateLimit *discordAPIError
		if attempt >= 3 || !errors.As(err, &rateLimit) || rateLimit.Status != http.StatusTooManyRequests {
			return err
		}
		delay := rateLimit.RetryAfter
		if delay <= 0 {
			delay = 2
		}
		if delay > 60 {
			return err
		}
		timer := time.NewTimer(time.Duration(delay*float64(time.Second)) + 100*time.Millisecond)
		select {
		case <-d.ctx.Done():
			timer.Stop()
			return d.ctx.Err()
		case <-timer.C:
		}
	}
}

func verifyDiscord(key ed25519.PublicKey, timestamp, signature string, body []byte, now time.Time) bool {
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	age := now.Sub(time.Unix(seconds, 0))
	if age > 5*time.Minute || age < -5*time.Minute {
		return false
	}
	sig, err := hex.DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize || len(key) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(key, append([]byte(timestamp), body...), sig)
}

func discordCallback(typ int, data map[string]any) map[string]any {
	body := map[string]any{"type": typ}
	if data != nil {
		body["data"] = data
	}
	return body
}

func discordResponse(w http.ResponseWriter, typ int, data map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(discordCallback(typ, data))
}

func (d *discordService) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !verifyDiscord(d.key, r.Header.Get("X-Signature-Timestamp"), r.Header.Get("X-Signature-Ed25519"), body, time.Now()) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var i discordInteraction
	if json.Unmarshal(body, &i) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if i.Type == 1 {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"type\":1}"))
		return
	}
	typ, data := d.initialReply(i)
	if typ == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	discordResponse(w, typ, data)
	if typ == 5 || typ == 6 {
		go d.finishInteraction(i)
	}
}

func (d *discordService) canManageCTF(i discordInteraction) bool {
	if d.admins[i.Member.User.ID] || d.isOwner(i) {
		return true
	}
	for _, role := range i.Member.Roles {
		if d.staffRoles[role] {
			return true
		}
	}
	return false
}

func (d *discordService) initialReply(i discordInteraction) (int, map[string]any) {
	if i.Type != 2 && i.Type != 3 && i.Type != 4 && i.Type != 5 {
		return 0, nil
	}
	if i.GuildID != d.guild || i.ApplicationID != d.app {
		return 4, map[string]any{"content": "Blue is not enabled here.", "flags": 64}
	}
	if _, err := discordRosterID(i.Member.User.ID); err != nil || !validInteractionToken(i.Token) {
		return 0, nil
	}
	if i.Type == 4 {
		return 8, d.eventChoices(i)
	}
	if i.Type == 3 && i.Data.CustomID == "ctf_openadd" {
		if !d.canManageCTF(i) {
			return 4, map[string]any{"content": "Staff can add CTFs.", "flags": 64}
		}
		return 9, discordAddModal()
	}
	if i.Type == 3 && strings.HasPrefix(i.Data.CustomID, "ctf_invite_form:") {
		if !d.canManageCTF(i) {
			return 4, map[string]any{"content": "Only staff can manage team invites.", "flags": 64}
		}
		id, mode := inviteSetupEvent(i.Data.CustomID)
		if id == 0 {
			return 0, nil
		}
		return 9, inviteSetupModal(id, mode)
	}
	if i.Type == 3 && strings.HasPrefix(i.Data.CustomID, "ctf_openupdate:") {
		if !d.canManageCTF(i) {
			return 4, map[string]any{"content": "No permission.", "flags": 64}
		}
		id, err := strconv.Atoi(strings.TrimPrefix(i.Data.CustomID, "ctf_openupdate:"))
		if err != nil || id <= 0 {
			return 0, nil
		}
		return 9, discordUpdateModal(id)
	}

	if i.Type == 3 && (strings.HasPrefix(i.Data.CustomID, "ctf_list:") || strings.HasPrefix(i.Data.CustomID, "ctf_mypage:") ||
		strings.HasPrefix(i.Data.CustomID, "ctf_team_page:") ||
		strings.HasPrefix(i.Data.CustomID, "ctf_cancel_confirm:") || i.Data.CustomID == "ctf_cancel_keep") {
		return 6, nil
	}

	// Acknowledge immediately; CTFtime and Postgres may exceed Discord's 3s deadline.
	flags := 0
	public := i.Type == 2 && (i.Data.Name == "livectfs" || i.Data.Name == "upcomingctfs" ||
		(i.Data.Name == "ctf" && !d.canManageCTF(i)))
	if !public {
		flags = 64
	}
	return 5, map[string]any{"flags": flags}
}

func validInteractionToken(token string) bool {
	return token != "" && !strings.ContainsAny(token, "/?#%\r\n")
}

func (d *discordService) finishInteraction(i discordInteraction) {
	message := d.dispatch(i)
	path := "/webhooks/" + d.app + "/" + i.Token + "/messages/@original"
	if file, ok := message["_calendar"].(calendarFile); ok {
		delete(message, "_calendar")
		payload, kind, err := calendarPayload(message, file)
		if err == nil {
			err = d.sendPayload(http.MethodPatch, path, payload, kind, false, nil)
		}
		if err == nil {
			return
		}
		log.Printf("Calendar upload failed: %v", err)
		message["content"] = "Could not attach the calendar file. Please retry or ask staff to check Blue’s Attach Files permission."
	}
	if err := d.request(http.MethodPatch, path, message, false); err != nil {
		log.Printf("Discord interaction response: %v", err)
	}
}

func discordText(s string) map[string]any {
	return map[string]any{
		"content":          discordLimit(s, 1900),
		"allowed_mentions": map[string]any{"parse": []string{}},
	}
}

func discordTextLength(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

func discordLimit(s string, n int) string {
	if discordTextLength(s) <= n {
		return s
	}
	used := 0
	for i, r := range s {
		used++
		if r > 0xffff {
			used++
		}
		if used > n-3 {
			return strings.TrimRight(s[:i], " \n\t") + "..."
		}
	}
	return s
}

func (d *discordService) discordEvents(live bool, days int) ([]database.CTFEvent, error) {
	now := time.Now().In(appLocation())
	if live {
		if _, err := refreshEventsIfStale("live", now.AddDate(0, 0, -7), now.AddDate(0, 0, 1), 100); err != nil {
			log.Printf("Discord CTF refresh: %v", err)
		}
		return db.ListDiscordLiveCTFEvents(now.UTC(), 0, d.guild)
	}
	daysToFetch := max(calendarFetchDays, days)
	if _, err := refreshDiscordCalendar(now, daysToFetch, 15*time.Minute); err != nil {
		log.Printf("Discord CTF refresh: %v", err)
	}
	return db.ListDiscordUpcomingCTFEvents(now.UTC(), scheduleEnd(now, days).UTC(), 0, d.guild)
}

func (d *discordService) dispatch(i discordInteraction) map[string]any {
	staff := d.canManageCTF(i)
	owner := d.isOwner(i)
	if i.Type == 5 && strings.HasPrefix(i.Data.CustomID, "ctf_invite_save:") {
		if id, mode := inviteSetupEvent(i.Data.CustomID); id > 0 {
			return d.saveTeamInvite(i, id, mode)
		}
		return discordText("This invite form is invalid.")
	}
	if i.Type == 5 && i.Data.CustomID == "ctf_add" {
		if !staff {
			return discordText("Staff can add CTFs.")
		}
		return d.addManualCTF(i.Data.Components, owner)
	}
	if i.Type == 5 && strings.HasPrefix(i.Data.CustomID, "ctf_update:") {
		if !staff {
			return discordText("No permission.")
		}
		id, err := strconv.Atoi(strings.TrimPrefix(i.Data.CustomID, "ctf_update:"))
		if err == nil && id > 0 {
			for _, row := range i.Data.Components {
				for _, field := range row.Components {
					if field.CustomID == "ctf_update_message" {
						return d.eventCommand("ctfupdate", id, field.Value)
					}
				}
			}
		}
		return discordText("Could not read that update.")
	}

	if i.Type == 3 {
		parts := strings.Split(i.Data.CustomID, ":")
		switch parts[0] {
		case "ctf_refresh_roundup":
			if len(parts) == 1 {
				return d.refreshRoundup(i)
			}
		case "ctf_browse":
			if len(parts) == 2 {
				switch parts[1] {
				case "week":
					return d.scheduleCard(false, 7, 0)
				case "upcoming":
					return d.scheduleCard(false, scheduleFortnight, 0)
				case "months":
					return d.scheduleCard(false, scheduleTwoMonths, 0)
				case "month":
					return d.scheduleCard(false, 30, 0)
				case "live":
					return d.scheduleCard(true, 14, 0)
				}
			}
		case "ctf_invite_manage":
			if !staff {
				return discordText("Only staff can manage team invites.")
			}
			if len(parts) == 2 {
				if id, err := strconv.Atoi(parts[1]); err == nil && id > 0 {
					out := discordText("Share team details or set up an invite for approved players. Team details can be used with any invite method.")
					out["components"] = []map[string]any{discordRow(
						discordButton("Team details", "ctf_invite_form:details:"+parts[1], 1, false),
						discordButton("Set invite link", "ctf_invite_form:link:"+parts[1], 2, false),
						discordButton("Set team code", "ctf_invite_form:code:"+parts[1], 2, false),
						discordButton("Connect CTFd", "ctf_invite_form:ctfd:"+parts[1], 2, false),
						discordButton("Connect invite API", "ctf_invite_form:api:"+parts[1], 2, false))}
					return out
				}
			}
		case "ctf_invite":
			if len(parts) == 2 {
				if id, err := strconv.Atoi(parts[1]); err == nil && id > 0 {
					return d.teamInvite(i, id)
				}
			}
		case "ctf_announce":
			if !staff {
				return discordText("No permission.")
			}
			if len(parts) == 2 {
				if id, err := strconv.Atoi(parts[1]); err == nil && id > 0 {
					return d.eventCommand("ctfannounce", id, "")
				}
			}
		case "ctf_cancel", "ctf_cancel_confirm":
			if !owner {
				return discordText("Only the server owner can cancel a signup.")
			}
			if len(parts) == 2 {
				if id, err := strconv.Atoi(parts[1]); err == nil && id > 0 {
					if parts[0] == "ctf_cancel_confirm" {
						return d.confirmCancel(i, id)
					}
					return d.cancelPrompt(id)
				}
			}
		case "ctf_cancel_keep":
			out := discordText("Signup kept.")
			out["components"] = []any{}
			return out
		case "ctf_list":
			if len(parts) == 4 && (parts[1] == "live" || parts[1] == "upcoming") {
				days, daysErr := strconv.Atoi(parts[2])
				page, pageErr := strconv.Atoi(parts[3])
				if daysErr == nil && pageErr == nil && days >= 0 && days <= 90 {
					return d.scheduleCard(parts[1] == "live", days, page)
				}
			}
		case "ctf_mine", "ctf_mypage", "ctf_calendar", "ctf_registered", "ctf_unregistered":
			if len(parts) == 2 {
				n, err := strconv.Atoi(parts[1])
				uid, userErr := discordRosterID(i.Member.User.ID)
				if err == nil && n >= 0 && userErr == nil {
					switch parts[0] {
					case "ctf_mine", "ctf_mypage":
						return d.myEvents(uid, n)
					case "ctf_calendar":
						return d.calendar(uid, n)
					default:
						if n > 0 {
							return d.registration(n, uid, parts[0] == "ctf_registered")
						}
					}
				}
			}
		case "ctf_pick":
			if len(parts) == 1 && len(i.Data.Values) == 1 {
				if i.Data.Values[0] == "mine" {
					if uid, err := discordRosterID(i.Member.User.ID); err == nil {
						return d.myEvents(uid, 0)
					}
				}
				if id, err := strconv.Atoi(i.Data.Values[0]); err == nil && id > 0 {
					return d.eventDetails(id, false, staff, owner, i.Member.User.ID)
				}
			}
		case "ctf_team":
			if len(parts) == 2 {
				if id, err := strconv.Atoi(parts[1]); err == nil && id > 0 {
					return d.roster(id, 0)
				}
			}
		case "ctf_team_page":
			if len(parts) == 3 {
				id, idErr := strconv.Atoi(parts[1])
				page, pageErr := strconv.Atoi(parts[2])
				if idErr == nil && id > 0 && pageErr == nil {
					return d.roster(id, page)
				}
			}
		case "ctf_join", "ctf_leave", "ctf_refresh":
			if len(parts) == 2 {
				if id, err := strconv.Atoi(parts[1]); err == nil && id > 0 {
					if parts[0] == "ctf_refresh" {
						return d.eventDetails(id, true, staff, owner, i.Member.User.ID)
					}
					join := parts[0] == "ctf_join"
					return d.participate(i.Member.User, id, join, join && staff)
				}
			}
		}
		return discordText("This control is no longer available.")
	}
	id, days := 0, scheduleFortnight
	var update string
	for _, opt := range i.Data.Options {
		switch opt.Name {
		case "event":
			var query string
			_ = json.Unmarshal(opt.Value, &query)
			query = strings.TrimSpace(query)
			if query == "" {
				return discordText("Choose an event from the suggestions.")
			}
			id, _ = strconv.Atoi(strings.TrimPrefix(query, "#"))
			if id <= 0 {
				matches, err := d.matchEvents(query)
				if err != nil {
					return discordText("Could not read the calendar. Try again shortly.")
				}
				if len(matches) == 0 {
					return discordText("No live or upcoming event matched. Try part of the CTF name.")
				}
				if len(matches) != 1 {
					return discordText("Several events matched. Choose one from the suggestions by date.")
				}
				id = matches[0].ID
			}
		case "id":
			_ = json.Unmarshal(opt.Value, &id)
		case "days":
			var n int
			if json.Unmarshal(opt.Value, &n) == nil && n >= 1 && n <= 90 {
				days = n
			}
		case "message":
			_ = json.Unmarshal(opt.Value, &update)
		}
	}
	switch i.Data.Name {
	case "livectfs", "upcomingctfs":
		return d.scheduleCard(i.Data.Name == "livectfs", days, 0)
	case "ctf":
		return d.details(id, false, staff, owner)
	case "ctfcancel":
		if !owner {
			return discordText("Only the server owner can cancel a signup.")
		}
		return d.cancelPrompt(id)
	case "ctfroster":
		return d.roster(id, 0)
	case "imout":
		return d.participate(i.Member.User, id, false, false)
	case "ctfsync":
		if !d.admins[i.Member.User.ID] {
			return discordText("No permission.")
		}
		if d.channel == "" {
			return discordText("Discord CTF channel is not configured.")
		}
		if err := d.updateBoard(); err != nil {
			return discordText("Could not update the CTF board.")
		}
		return discordText("CTF board updated.")
	case "ctfannounce", "ctfupdate":
		if !staff {
			return discordText("No permission.")
		}
		if d.channel == "" {
			return discordText("Discord CTF channel is not configured.")
		}
		return d.eventCommand(i.Data.Name, id, update)
	case "ctfhelp":
		board := "the CTF board"
		if d.channel != "" {
			board = "<#" + d.channel + ">"
		}
		return discordText("**CTF signups**\nOpen " + board + " to browse upcoming or live events. Pick an event to join, leave, view the team, or refresh the details from CTFtime.")
	default:
		return discordText("Unknown command.")
	}
}

func (d *discordService) participate(u discordUser, eventID int, join, openThread bool) map[string]any {
	id, err := discordRosterID(u.ID)
	if err != nil {
		return discordText("Invalid user.")
	}
	e, err := db.GetDiscordCTFEvent(eventID)
	if err != nil {
		return discordText("CTF not found.")
	}
	name := u.GlobalName
	if name == "" {
		name = u.Username
	}
	var changed, hasRole bool
	var threadID string
	var count int
	err = db.WithDiscordEvent(d.ctx, d.guild, eventID, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		expired, err := tx.Expired(time.Now())
		if err != nil {
			return err
		}
		active := !expired
		if join && !active {
			return errDiscordEventEnded
		}
		roleID, err := tx.Role()
		if err != nil {
			return err
		}
		post, err := tx.Post()
		if err != nil {
			return err
		}
		changed, count, err = tx.SetParticipant(database.CTFParticipant{UserID: id, Username: u.Username, FirstName: name}, join)
		if err != nil {
			return err
		}
		hasRole, threadID = roleID != "", post.ThreadID
		if threadID != "" && !join && changed && count == 0 {
			if err := tx.MarkPostEmpty(); err != nil {
				return err
			}
		}
		if hasRole {
			if join {
				if err := d.checkEventRole(roleID); err != nil {
					return err
				}
			}
			if err := d.setEventRole(roleID, u.ID, join); err != nil {
				return err
			}
		}
		if threadID != "" {
			if err := d.setThreadMember(threadID, u.ID, join, active); err != nil {
				if openThread && isDiscordNotFound(err, discordUnknownChannel) {
					threadID = ""
					return tx.ClearPost()
				}
				if hasRole && changed {
					if restoreErr := d.setEventRole(roleID, u.ID, !join); restoreErr != nil {
						log.Printf("Discord could not restore role membership for event %d: %v", eventID, restoreErr)
					}
				}
				return err
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errDiscordSignupCancelled):
		return discordText(signupResetMessage)
	case errors.Is(err, errDiscordEventEnded):
		return discordText("This CTF has ended.")
	case err != nil:
		log.Printf("Discord participation for event %d: %v", eventID, err)
		return discordText("Could not update your signup. Please retry.")
	}
	if changed && threadID != "" && e.FinishTime.After(time.Now()) {
		if err := d.syncSignup(eventID); err != nil {
			log.Printf("Discord signup count update for %d: %v", eventID, err)
		}
	}

	status := "Left"
	if join {
		status = "Joined"
		if !changed {
			status = "Already joined"
		}
	} else if !changed {
		status = "Not on roster"
	}
	detail := fmt.Sprintf("%s · %s · %d on roster", status, e.Title, count)
	if join && openThread && d.forum != "" && threadID == "" {
		roleID, err := d.ensureEventRole(e, id)
		if err == nil {
			hasRole = roleID != ""
			var post database.DiscordCTFPost
			post, err = d.ensureSignup(eventID, roleID)
			if d.validPost(post) {
				threadID = post.ThreadID
			}
		}
		switch {
		case errors.Is(err, errDiscordSignupCancelled):
			return discordText(signupResetMessage)
		case err != nil:
			log.Printf("Discord signup thread on join for event %d: %v", eventID, err)
			if threadID != "" {
				detail += "\nSome players could not be added automatically. They can click **Join and get reminders** in the team thread."
			} else {
				detail += "\nBlue could not open the team thread. Click **Join and get reminders** again to retry."
			}
		}
	}
	if join && threadID != "" {
		detail += "\nTeam thread <#" + threadID + ">"
	}
	if hasRole {
		if join {
			detail += "\nEvent pings are on."
		} else {
			detail += "\nEvent pings are off."
		}
	}
	if join && e.StartTime.After(time.Now()) {
		detail += fmt.Sprintf("\nStarts <t:%d:R>.", e.StartTime.Unix())
	}

	out := discordText(detail)
	if join {
		out["components"] = []map[string]any{discordRow(inviteButton(eventID), registrationButton(eventID, false), calendarButton(eventID), personalButton())}
	}
	return out
}

func (d *discordService) schedule() {
	if err := d.updateBoard(); err != nil {
		log.Printf("Discord CTF board: %v", err)
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var nextRefresh time.Time
	for {
		select {
		case <-d.ctx.Done():
			return
		default:
		}
		now := time.Now().In(appLocation())
		if !now.Before(nextRefresh) {
			nextRefresh = now.Add(15 * time.Minute)
			if _, err := refreshDiscordCalendar(now, calendarFetchDays, 15*time.Minute); err != nil {
				log.Printf("Discord CTF calendar refresh: %v", err)
			}
		}

		d.sendDailyRoundup(now)
		d.remind(now)
		d.retireEventRoles(now)
		d.retryCancelledSignups()
		if d.forum != "" {
			d.pruneEmptySignups(now)
		}
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *discordService) deliver(key string, send func() error) {
	reserved, err := db.ReserveDiscordDelivery(key)
	if err != nil {
		log.Printf("Discord delivery reservation: %v", err)
		return
	}
	if !reserved {
		return
	}
	if err := send(); err != nil {
		log.Printf("Discord delivery: %v", err)
		if err := db.ClearDiscordDelivery(key); err != nil {
			log.Printf("Discord delivery cleanup: %v", err)
		}
	}
}

func (d *discordService) remind(now time.Time) {
	if cfg.CTFReminderMinutes <= 0 {
		return
	}
	until := now.Add(time.Duration(cfg.CTFReminderMinutes) * time.Minute)
	events, err := db.ListDiscordUpcomingCTFEvents(now.UTC(), until.UTC(), 100, d.guild)
	if err != nil {
		log.Printf("Discord reminders: %v", err)
		return
	}
	for _, e := range events {
		if e.VoteCount == 0 || !e.StartTime.After(now) {
			continue
		}
		if err := db.WithDiscordEvent(d.ctx, d.guild, e.ID, func(tx *database.DiscordEvent) error {
			return d.remindLocked(tx, now, until)
		}); err != nil && !errors.Is(err, errDiscordSignupCancelled) {
			log.Printf("Discord reminder for event %d: %v", e.ID, err)
		}
	}
}

func (d *discordService) remindLocked(tx *database.DiscordEvent, now, until time.Time) error {
	if err := discordSignupOpen(tx); err != nil {
		return err
	}
	event, err := tx.Details()
	if err != nil {
		return err
	}
	if event.VoteCount == 0 || !event.StartTime.After(now) || event.StartTime.After(until) {
		return nil
	}
	reserved, err := tx.ReserveReminder(d.channel, event.StartTime)
	if err != nil || !reserved {
		return err
	}
	roleID, err := tx.Role()
	if err != nil {
		return err
	}
	note := fmt.Sprintf("%s starts <t:%d:R>", discordLimit(event.Title, 200), event.StartTime.Unix())
	var message map[string]any
	if roleID != "" {
		message = discordRolePing(roleID, note)
	} else {
		people, err := tx.Participants()
		if err != nil {
			return err
		}
		ids, mentions := []string{}, []string{}
		for _, player := range people {
			if player.UserID > 0 && len(ids) < 40 {
				id := strconv.FormatInt(player.UserID, 10)
				ids = append(ids, id)
				mentions = append(mentions, "<@"+id+">")
			}
		}
		message = discordText(note + "\n" + strings.Join(mentions, " "))
		message["allowed_mentions"] = map[string]any{"parse": []string{}, "users": ids}
	}
	_, err = d.postEventMessageTx(tx, message)
	return err
}
