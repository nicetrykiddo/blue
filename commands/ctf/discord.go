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
	"strconv"
	"strings"
	"time"
)

const discordAPI = "https://discord.com/api/v10"

type discordService struct {
	token, app, guild, channel string
	key ed25519.PublicKey
	admins map[string]bool
	client *http.Client
	ctx context.Context
}

type discordUser struct {
	ID string `json:"id"`
	Username string `json:"username"`
	GlobalName string `json:"global_name"`
}

type discordInteraction struct {
	Type int `json:"type"`
	ApplicationID string `json:"application_id"`
	GuildID string `json:"guild_id"`
	Token string `json:"token"`
	Member struct {
		User discordUser `json:"user"`
	} `json:"member"`
	Data struct {
		Name string `json:"name"`
		CustomID string `json:"custom_id"`
		Options []struct {
			Name string `json:"name"`
			Value int `json:"value"`
		} `json:"options"`
	} `json:"data"`
}

// Discord snowflakes are represented as negative IDs in the existing shared
// roster. Telegram user IDs are positive. Accounts are not linked automatically.
func discordRosterID(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != s {
		return 0, errors.New("invalid Discord ID")
	}
	return -n, nil
}

func StartDiscord(ctx context.Context, mux *http.ServeMux) error {
	token := strings.TrimSpace(os.Getenv("DISCORD_BOT_TOKEN"))
	if token == "" {
		return nil
	}
	d := &discordService{
		token: token,
		app: strings.TrimSpace(os.Getenv("DISCORD_APPLICATION_ID")),
		guild: strings.TrimSpace(os.Getenv("DISCORD_GUILD_ID")),
		channel: strings.TrimSpace(os.Getenv("DISCORD_CTF_CHANNEL_ID")),
		admins: make(map[string]bool),
		ctx: ctx,
		client: &http.Client{
			Timeout: 12 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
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
	key, err := hex.DecodeString(strings.TrimSpace(os.Getenv("DISCORD_PUBLIC_KEY")))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("invalid DISCORD_PUBLIC_KEY")
	}
	d.key = ed25519.PublicKey(key)
	for _, id := range strings.Split(os.Getenv("DISCORD_ADMIN_USER_IDS"), ",") {
		id = strings.TrimSpace(id)
		if _, err := discordRosterID(id); err == nil {
			d.admins[id] = true
		}
	}
	path := "/discord/interactions"
	if cfg.WebhookPath == path {
		return errors.New("Discord endpoint conflicts with Telegram webhook")
	}
	mux.HandleFunc(path, d.handle)
	go d.register()
	if d.channel != "" {
		go d.schedule()
	}
	log.Println("Discord interactions enabled at /discord/interactions")
	return nil
}

func (d *discordService) request(method, path string, body any, botAuth bool) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(d.ctx, method, discordAPI+path, bytes.NewReader(data))
	if err != nil {
		return errors.New("could not construct Discord API request")
	}
	req.Header.Set("Content-Type", "application/json")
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
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 65536))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Discord API returned HTTP %d", resp.StatusCode)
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
	id := map[string]any{"type": 4, "name": "id", "description": "Blue event ID", "required": true, "min_value": 1}
	days := map[string]any{"type": 4, "name": "days", "description": "Lookahead in days", "min_value": 1, "max_value": 90}
	cmds := []map[string]any{
		discordCommand("livectfs", "Show live CTFs"),
		discordCommand("upcomingctfs", "Show upcoming CTFs", days),
		discordCommand("ctf", "Show CTF details and participation buttons", id),
		discordCommand("ctfroster", "Show the shared CTF roster", id),
		discordCommand("imout", "Leave a CTF", id),
		discordCommand("ctfhelp", "Show Blue CTF commands"),
		discordCommand("ctfsync", "Send the CTF digest now (Blue admins)"),
	}
	// POST upserts by name without deleting unrelated application commands.
	for _, cmd := range cmds {
		if err := d.request(http.MethodPost, "/applications/"+d.app+"/guilds/"+d.guild+"/commands", cmd, true); err != nil {
			log.Printf("Discord command %s registration: %v", cmd["name"], err)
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

func discordResponse(w http.ResponseWriter, typ int, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"type": typ, "data": data})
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
	if i.Type != 2 && i.Type != 3 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if i.GuildID != d.guild || i.ApplicationID != d.app {
		discordResponse(w, 4, map[string]any{"content": "Blue is not enabled here.", "flags": 64})
		return
	}
	if _, err := discordRosterID(i.Member.User.ID); err != nil || i.Token == "" || strings.ContainsAny(i.Token, "/?#") {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Acknowledge immediately; CTFtime and Postgres may exceed Discord's 3s deadline.
	private := i.Type == 3 || (i.Data.Name != "livectfs" && i.Data.Name != "upcomingctfs" && i.Data.Name != "ctf")
	flags := 0
	if private {
		flags = 64
	}
	discordResponse(w, 5, map[string]any{"flags": flags})
	go func() {
		message := d.dispatch(i)
		if err := d.request(http.MethodPatch, "/webhooks/"+d.app+"/"+i.Token+"/messages/@original", message, false); err != nil {
			log.Printf("Discord interaction response: %v", err)
		}
	}()
}

func discordText(s string) map[string]any {
	return map[string]any{
		"content": discordLimit(s, 1900),
		"allowed_mentions": map[string]any{"parse": []string{}},
	}
}

func discordLimit(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3])+"..."
}

func discordEventMessage(title string, events []database.CTFEvent) map[string]any {
	if len(events) == 0 {
		return discordText(title+"\nNo CTFs found.")
	}
	embeds := make([]map[string]any, 0, 5)
	rows := make([]map[string]any, 0, 5)
	for _, e := range events {
		if len(embeds) == 5 {
			break
		}
		details := fmt.Sprintf("Starts <t:%d:F> (<t:%d:R>)\nEnds <t:%d:F>\nFormat: %s\nRoster: %d", e.StartTime.Unix(), e.StartTime.Unix(), e.FinishTime.Unix(), discordLimit(e.Format, 80), e.VoteCount)
		if e.Prizes != "" {
			details += "\nPrizes: "+discordLimit(e.Prizes, 180)
		}
		embed := map[string]any{"title": discordLimit(fmt.Sprintf("#%d · %s", e.ID, e.Title), 200), "description": details}
		if link := httpURL(e.URL); link != "" {
			embed["url"] = link
		} else if link := httpURL(e.CTFTimeURL); link != "" {
			embed["url"] = link
		}
		embeds = append(embeds, embed)
		id := strconv.Itoa(e.ID)
		rows = append(rows, map[string]any{"type": 1, "components": []map[string]any{
			{"type": 2, "style": 3, "label": discordLimit("Join #"+id+" · "+e.Title, 65), "custom_id": "ctf_join:"+id},
			{"type": 2, "style": 2, "label": "Leave #"+id, "custom_id": "ctf_leave:"+id},
		}})
	}
	out := discordText(title)
	out["embeds"] = embeds
	out["components"] = rows
	return out
}

func discordEvents(live bool, days int) ([]database.CTFEvent, error) {
	now := time.Now()
	if live {
		if _, err := refreshEventsIfStale("live", now.AddDate(0, 0, -7), now.AddDate(0, 0, 1), 100); err != nil {
			log.Printf("Discord CTF refresh: %v", err)
		}
		return db.ListLiveCTFEvents(now.UTC(), 5)
	}
	if _, err := refreshEventsIfStale(fmt.Sprintf("discord-upcoming-%d", days), now.Add(-2*time.Hour), now.AddDate(0, 0, days), 100); err != nil {
		log.Printf("Discord CTF refresh: %v", err)
	}
	return db.ListUpcomingCTFEvents(now.UTC(), now.AddDate(0, 0, days).UTC(), 5)
}

func (d *discordService) dispatch(i discordInteraction) map[string]any {
	if i.Type == 3 {
		parts := strings.Split(i.Data.CustomID, ":")
		if len(parts) != 2 || (parts[0] != "ctf_join" && parts[0] != "ctf_leave") {
			return discordText("Unknown button.")
		}
		id, err := strconv.Atoi(parts[1])
		if err != nil || id <= 0 {
			return discordText("Invalid event ID.")
		}
		return d.participate(i.Member.User, id, parts[0] == "ctf_join")
	}
	id, days := 0, defaultLookaheadDays()
	for _, opt := range i.Data.Options {
		switch opt.Name {
		case "id":
			id = opt.Value
		case "days":
			if opt.Value >= 1 && opt.Value <= 90 {
				days = opt.Value
			}
		}
	}
	switch i.Data.Name {
	case "livectfs", "upcomingctfs":
		live := i.Data.Name == "livectfs"
		events, err := discordEvents(live, days)
		if err != nil {
			return discordText("Could not load CTFs.")
		}
		title := fmt.Sprintf("Upcoming CTFs · next %d days (first 5)", days)
		if live {
			title = "Live CTFs (first 5)"
		}
		return discordEventMessage(title, events)
	case "ctf":
		e, err := db.GetCTFEvent(id)
		if err != nil {
			return discordText("CTF not found.")
		}
		return discordEventMessage("CTF details", []database.CTFEvent{*e})
	case "ctfroster":
		e, err := db.GetCTFEvent(id)
		if err != nil {
			return discordText("CTF not found.")
		}
		users, err := db.ListCTFParticipants(id)
		if err != nil {
			return discordText("Could not load roster.")
		}
		lines := []string{fmt.Sprintf("%s · %d participants", e.Title, len(users))}
		for _, u := range users {
			name := strings.TrimSpace(u.FirstName+" "+u.LastName)
			if name == "" { name = u.Username }
			if name == "" { name = strconv.FormatInt(u.UserID, 10) }
			platform := "Telegram"
			if u.UserID < 0 { platform = "Discord" }
			lines = append(lines, "- "+discordLimit(name, 80)+" ("+platform+")")
		}
		return discordText(strings.Join(lines, "\n"))
	case "imout":
		return d.participate(i.Member.User, id, false)
	case "ctfsync":
		if !d.admins[i.Member.User.ID] {
			return discordText("No permission.")
		}
		if d.channel == "" {
			return discordText("Discord CTF channel is not configured.")
		}
		if err := d.sendDigest(); err != nil {
			return discordText("Could not send digest.")
		}
		return discordText("Digest sent.")
	case "ctfhelp":
		return discordText("/livectfs · /upcomingctfs [days] · /ctf id · /ctfroster id · /imout id\nUse Join/Leave buttons. Telegram and Discord share events and participation counts.")
	default:
		return discordText("Unknown command.")
	}
}

func (d *discordService) participate(u discordUser, eventID int, join bool) map[string]any {
	id, err := discordRosterID(u.ID)
	if err != nil {
		return discordText("Invalid user.")
	}
	e, err := db.GetCTFEvent(eventID)
	if err != nil {
		return discordText("CTF not found.")
	}
	if join && !e.FinishTime.After(time.Now()) {
		return discordText("This CTF has ended.")
	}
	var changed bool
	var count int
	if join {
		name := u.GlobalName
		if name == "" { name = u.Username }
		changed, count, err = db.AddCTFParticipant(eventID, id, u.Username, name, "")
	} else {
		changed, count, err = db.RemoveCTFParticipant(eventID, id)
	}
	if err != nil {
		return discordText("Could not update roster.")
	}
	status := "Left"
	if join {
		status = "Joined"
		if !changed { status = "Already joined" }
	} else if !changed {
		status = "Not on roster"
	}
	return discordText(fmt.Sprintf("%s · %s · %d on roster", status, e.Title, count))
}

func (d *discordService) sendDigest() error {
	events, err := discordEvents(false, defaultLookaheadDays())
	if err != nil {
		return err
	}
	return d.request(http.MethodPost, "/channels/"+d.channel+"/messages", discordEventMessage("Daily CTF digest (first 5)", events), true)
}

func (d *discordService) schedule() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		default:
		}
		now := time.Now().In(appLocation())
		if now.Hour()*60+now.Minute() >= cfg.CTFDailyHour*60+cfg.CTFDailyMinute {
			key := "digest:"+d.channel+":"+now.Format("2006-01-02")
			d.deliver(key, d.sendDigest)
		}
		d.remind(now)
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
	until := now.Add(time.Duration(cfg.CTFReminderMinutes)*time.Minute)
	events, err := db.ListUpcomingCTFEvents(now.UTC(), until.UTC(), 100)
	if err != nil {
		log.Printf("Discord reminders: %v", err)
		return
	}
	for _, e := range events {
		if !e.StartTime.After(now) {
			continue
		}
		people, err := db.ListCTFParticipants(e.ID)
		if err != nil {
			continue
		}
		ids, mentions := []string{}, []string{}
		for _, p := range people {
			if p.UserID < 0 && len(ids) < 40 {
				id := strconv.FormatInt(-p.UserID, 10)
				ids = append(ids, id)
				mentions = append(mentions, "<@"+id+">")
			}
		}
		if len(ids) == 0 {
			continue
		}
		key := fmt.Sprintf("start:%s:%d:%d", d.channel, e.ID, e.StartTime.Unix())
		message := discordText(fmt.Sprintf("%s starts <t:%d:R>\n%s", discordLimit(e.Title, 200), e.StartTime.Unix(), strings.Join(mentions, " ")))
		message["allowed_mentions"] = map[string]any{"parse": []string{}, "users": ids}
		d.deliver(key, func() error {
			return d.request(http.MethodPost, "/channels/"+d.channel+"/messages", message, true)
		})
	}
}
