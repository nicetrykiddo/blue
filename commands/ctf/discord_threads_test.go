package ctf

import (
	"blue/config"
	"blue/database"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDiscordScheduleAndDetails(t *testing.T) {
	now := time.Now()
	events := make([]database.CTFEvent, 23)
	for i := range events {
		events[i] = database.CTFEvent{ID: i + 1, Title: fmt.Sprintf("Wren %d", i+1), StartTime: now.Add(time.Duration(i+1) * 14 * time.Hour)}
	}
	for page, want := range []int{10, 10, 3} {
		out := discordSchedule(events, false, 14, page, now)
		rows := out["components"].([]map[string]any)
		options := rows[0]["components"].([]map[string]any)[0]["options"].([]map[string]any)
		if len(options) != want || options[0]["value"] != strconv.Itoa(page*10+1) {
			t.Fatalf("page %d has the wrong events: %v", page, options)
		}
	}
	e := database.CTFEvent{ID: 1, Title: "Hawthorn Ridge", CTFTimeID: sql.NullInt64{Int64: 58, Valid: true},
		CTFTimeURL: "https://ctftime.org/event/58/", StartTime: now.Add(3 * time.Hour), FinishTime: now.Add(6 * time.Hour),
		Description: "<p>Team play &amp; venue</p>" + strings.Repeat("🎖", 2000),
		Prizes:      "<p>First place: tickets</p>" + strings.Repeat("🎟", 1400)}
	out := discordEventCard("", e, now)
	embed := out["embeds"].([]map[string]any)[0]
	descr := embed["description"].(string)
	for _, want := range []string{"Team play & venue", "First place: tickets", "The organizer’s site isn’t listed yet"} {
		if !strings.Contains(descr, want) {
			t.Errorf("card did not show %q", want)
		}
	}
	if discordTextLength(descr) > 4096 || strings.Contains(descr, "<p>") {
		t.Fatal("card did not meet Discord's description constraints")
	}
	e.URL = "https://example.org/gannet"
	for _, savedListing := range []string{e.CTFTimeURL, ""} {
		e.CTFTimeURL = savedListing
		card := discordSignupCard(e, now)
		links := make(map[string]any)
		for _, row := range card["components"].([]map[string]any) {
			buttons := row["components"].([]map[string]any)
			if len(buttons) > 5 {
				t.Fatalf("Discord action row has %d buttons", len(buttons))
			}
			for _, button := range buttons {
				if button["style"] == 5 {
					links[button["label"].(string)] = button["url"]
				}
			}
		}
		if links["CTFtime listing"] != "https://ctftime.org/event/58/" || links["Organizer site"] != e.URL {
			t.Fatalf("card must show both event links with saved listing %q, got %v", savedListing, links)
		}
	}
}

func TestDiscordForumSignup(t *testing.T) {
	dsn := os.Getenv("BLUE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set BLUE_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	testDB, err := database.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer testDB.Close()
	previousDB, previousCfg, previousHTTP := db, cfg, http.DefaultClient
	db, cfg = testDB, &config.Config{CTFReminderMinutes: 60}
	defer func() { db, cfg, http.DefaultClient = previousDB, previousCfg, previousHTTP }()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	now := time.Now()
	event, err := db.UpsertCTFEvent(&database.CTFEvent{
		Title: "Gannet Grove", CTFTimeID: sql.NullInt64{Int64: 8325, Valid: true}, Format: "Jeopardy",
		StartTime: now.Add(3 * time.Hour), FinishTime: now.Add(7 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	calendarFetches := 0
	http.DefaultClient = &http.Client{Transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
		payload := map[string]any{"id": 8325, "title": "Gannet Grove updated", "prizes": "Silver cups",
			"start": event.StartTime.Format(time.RFC3339), "finish": event.FinishTime.Format(time.RFC3339)}
		var body any = payload
		switch r.URL.Path {
		case "/api/v1/events/":
			calendarFetches++
			payload["title"] = "Gannet Grove refreshed from calendar"
			body = []any{payload}
		case "/api/v1/events/8325/":
		default:
			t.Errorf("unexpected calendar refresh URL: %s", r.URL)
		}
		data, _ := json.Marshal(body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}

	const guild, channel, forum, app, role, thread, starter, hub, player = "201", "302", "403", "504", "605", "706", "706", "807", "908"
	const owner = "1009"
	liveOwner := owner
	var creates, boardPosts, boardEdits, starterEdits, deletes, roleDeletes int
	var roundups, roundupEdits []map[string]any
	var boardContent string
	var roleOn, member, replied, frozen, threadExists, refusedMembership, hiddenHistory bool
	var cancelling, denyDelete bool
	var pings []map[string]any
	response := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	threadJSON := func() string {
		members := 1
		if member {
			members++
		}
		return fmt.Sprintf(`{"id":%q,"type":11,"parent_id":%q,"owner_id":%q,"member_count":%d,"member":{},"message":{"id":%q},"thread_metadata":{"archived":%t,"locked":%t}}`, thread, forum, app, members, starter, frozen, frozen)
	}
	d := &discordService{
		ctx: ctx, guild: guild, channel: channel, forum: forum, app: app, owner: owner,
		guildName: "Clover Station", staffRoles: map[string]bool{"512": true}, roundupMinute: 19 * 60,
		client: &http.Client{Transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
			path := strings.TrimPrefix(r.URL.Path, "/api/v10")
			var payload map[string]any
			if r.Body != nil {
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
			}
			switch r.Method + " " + path {
			case "GET /guilds/" + guild:
				return response(200, fmt.Sprintf(`{"owner_id":%q}`, liveOwner))
			case "POST /guilds/" + guild + "/roles", "GET /guilds/" + guild + "/roles/" + role:
				return response(200, `{"id":"605","permissions":"0","mentionable":false,"managed":false}`)
			case "DELETE /guilds/" + guild + "/roles/" + role:
				roleDeletes++
				roleOn = false
				return response(204, "")
			case "PUT /guilds/" + guild + "/members/" + player + "/roles/" + role:
				roleOn = true
				return response(204, "")
			case "DELETE /guilds/" + guild + "/members/" + player + "/roles/" + role:
				roleOn = false
				return response(204, "")
			case "POST /channels/" + forum + "/threads":
				creates++
				threadExists = true
				imported := strings.HasPrefix(fmt.Sprint(payload["name"]), "CTF "+strconv.Itoa(event.ID)+" ·")
				if strings.Contains(fmt.Sprint(payload), "ctf_refresh:") != imported {
					t.Error("new thread must offer CTFtime refresh only for imported events")
				}
				return response(201, threadJSON())
			case "GET /channels/" + thread:
				if !threadExists {
					return response(404, `{"code":10003}`)
				}
				return response(200, threadJSON())
			case "PATCH /channels/" + thread:
				frozen, _ = payload["locked"].(bool)
				return response(200, threadJSON())
			case "DELETE /channels/" + thread:
				if denyDelete {
					return response(403, `{"code":50013}`)
				}
				if !cancelling && (!frozen || member || replied) {
					t.Error("thread was not safe to delete")
				}
				deletes++
				threadExists, member = false, false
				return response(200, threadJSON())
			case "PUT /channels/" + thread + "/thread-members/" + player:
				if refusedMembership {
					return response(403, `{"code":50013}`)
				}
				member = true
				return response(204, "")
			case "DELETE /channels/" + thread + "/thread-members/" + player:
				member = false
				return response(204, "")
			case "PATCH /channels/" + thread + "/messages/" + starter:
				starterEdits++
				return response(200, "{}")
			case "GET /channels/" + thread + "/messages":
				if hiddenHistory {
					return response(200, "[]")
				}
				if replied {
					return response(200, `[{"id":"1010","type":19},{"id":"1009","type":2},{"id":"1008","type":1},{"id":"706","type":0}]`)
				}
				return response(200, `[{"id":"1009","type":2},{"id":"1008","type":1},{"id":"706","type":0}]`)
			case "POST /channels/" + thread + "/messages":
				pings = append(pings, payload)
				return response(200, "{}")
			case "POST /channels/" + channel + "/messages":
				if strings.HasPrefix(fmt.Sprint(payload["content"]), "**Daily CTF roundup**") {
					roundups = append(roundups, payload)
					return response(200, `{"id":"808"}`)
				}
				boardPosts++
				boardContent = fmt.Sprint(payload["content"])
				return response(200, `{"id":"807"}`)
			case "PATCH /channels/" + channel + "/messages/" + hub:
				boardEdits++
				return response(200, "{}")
			case "PATCH /channels/" + channel + "/messages/808":
				roundupEdits = append(roundupEdits, payload)
				return response(200, "{}")
			}
			t.Errorf("unexpected Discord request %s %s", r.Method, r.URL)
			return response(400, "{}")
		})},
	}

	var lookup discordInteraction
	if err := json.Unmarshal([]byte(`{"type":4,"application_id":"504","guild_id":"201","token":"sample","member":{"user":{"id":"908"}},"data":{"name":"ctf","options":[{"name":"event","value":"gAnNe","focused":true}]}}`), &lookup); err != nil {
		t.Fatal(err)
	}
	typ, answer := d.initialReply(lookup)
	choices, ok := answer["choices"].([]map[string]any)
	if !ok || typ != 8 || len(choices) != 1 || choices[0]["value"] != strconv.Itoa(event.ID) || !strings.Contains(fmt.Sprint(choices[0]["name"]), "Gannet Grove") {
		t.Fatalf("unexpected suggestions: %v", answer)
	}
	lookup.Type = 2
	if !strings.Contains(fmt.Sprint(d.dispatch(lookup)), "Gannet Grove") {
		t.Fatal("unique name did not resolve")
	}
	lookup.Data.Options[0].Value = json.RawMessage(strconv.Quote(strconv.Itoa(event.ID)))
	if !strings.Contains(fmt.Sprint(d.dispatch(lookup)), "Gannet Grove") {
		t.Fatal("selected suggestion did not resolve")
	}
	var signup discordInteraction
	signup.Type = 3
	signup.Member.User.ID = player
	signup.Data.CustomID = "ctf_announce:" + strconv.Itoa(event.ID)
	if got := d.dispatch(signup)["content"]; got != "No permission." || creates != 0 {
		t.Fatalf("regular member could open a signup: %v, %d threads", got, creates)
	}
	signup.Member.Roles = []string{"512"}
	for _ = range []int{0, 1} {
		if got := d.dispatch(signup)["content"]; !strings.Contains(fmt.Sprint(got), "<#706>") {
			t.Fatalf("forum signup did not open: %v", got)
		}
		if err := d.updateBoard(); err != nil {
			t.Fatal(err)
		}
	}
	if creates != 1 || boardPosts != 1 || boardEdits != 1 {
		t.Fatalf("retries duplicated the thread or board: %d, %d, %d", creates, boardPosts, boardEdits)
	}
	if !strings.HasPrefix(boardContent, "**Clover Station · CTF board**") {
		t.Fatalf("board did not use the server name: %s", boardContent)
	}
	d.pruneEmptySignups(now.Add(3 * time.Hour))
	if deletes != 0 {
		t.Fatal("an empty signup with a short lead time was deleted before the deadline")
	}

	u := discordUser{ID: player, Username: "wren"}
	refusedMembership = true
	refused := d.participate(u, event.ID, true, false)["content"].(string)
	roster, err := db.ListDiscordCTFParticipants(event.ID)
	if !strings.Contains(refused, "retry") || roleOn || len(roster) != 0 || err != nil {
		t.Fatalf("failed thread membership did not roll back the signup: %s, %v, %v", refused, roster, err)
	}
	refusedMembership = false
	got := d.participate(u, event.ID, true, false)["content"].(string)
	if !roleOn || !member || !strings.Contains(got, "Starts <t:") {
		t.Fatalf("late signup did not join role and thread: %s", got)
	}
	d.invites.dir = t.TempDir()
	setup := signup
	setup.Type, setup.Token, setup.GuildID, setup.ApplicationID = 3, "rowan", guild, app
	setup.Data.CustomID = "ctf_invite_form:ctfd:" + strconv.Itoa(event.ID)
	setup.Member.Roles = nil
	if typ, _ := d.initialReply(setup); typ != 4 {
		t.Fatal("non-staff could open invite setup")
	}
	setup.Member.Roles = []string{"512"}
	if typ, _ := d.initialReply(setup); typ != 9 {
		t.Fatal("staff could not open invite setup")
	}
	setup.Type = 5
	setup.Data.CustomID = "ctf_invite_save:ctfd:" + strconv.Itoa(event.ID)
	const sampleToken = "sample-captain-token"
	setup.Data.Components = []discordModalComponent{
		{Component: discordModalField{CustomID: "site", Value: "https://example.org"}},
		{Component: discordModalField{CustomID: "value", Value: sampleToken}},
		{Component: discordModalField{CustomID: "users", Values: []string{player}}},
	}
	if typ, data := d.initialReply(setup); typ != 5 || data["flags"] != 64 {
		t.Fatal("modal response is not private")
	}
	unauthorized := setup
	unauthorized.Member.Roles = nil
	if !strings.Contains(fmt.Sprint(d.dispatch(unauthorized)), "Only staff") {
		t.Fatal("unauthorized submit")
	}
	savedReply := fmt.Sprint(d.dispatch(setup))
	if !strings.Contains(savedReply, "access saved") || strings.Contains(savedReply, sampleToken) {
		t.Fatal("invalid modal response")
	}
	saved, _, err := d.invites.read(event.ID)
	if err != nil || saved.Captain != sampleToken || !saved.DiscordManaged || !saved.allows(setup) {
		t.Fatal("invalid saved setup")
	}

	details := setup
	details.Data.CustomID = "ctf_invite_save:details:" + strconv.Itoa(event.ID)
	const detailsText = "Team Larkspur · use the team login"
	details.Data.Components = []discordModalComponent{
		{Component: discordModalField{CustomID: "notes", Value: detailsText}},
		{Component: discordModalField{CustomID: "login", Value: "https://example.org/team/login"}},
	}
	if reply := fmt.Sprint(d.dispatch(details)); !strings.Contains(reply, "access saved") || strings.Contains(reply, detailsText) {
		t.Fatal("details save echoed private data or failed")
	}
	saved, _, err = d.invites.read(event.ID)
	if err != nil || saved.Details != detailsText || saved.Captain != sampleToken {
		t.Fatal("details edit changed the provider")
	}
	invite := signup
	invite.GuildID = guild
	invite.ApplicationID = app
	invite.Token = "sample"
	invite.Data.CustomID = "ctf_invite:" + strconv.Itoa(event.ID)
	if typ, data := d.initialReply(invite); typ != 5 || data["flags"] != 64 {
		t.Fatal("team invite must be ephemeral")
	}
	// Switch to details-only and verify that neither detection nor provider renewal is needed.
	saved.Site, saved.Captain = "", ""
	if err := d.invites.save(event.ID, saved); err != nil {
		t.Fatal(err)
	}
	if reply := fmt.Sprint(d.dispatch(invite)); !strings.Contains(reply, detailsText) || !strings.Contains(reply, "Open team login") {
		t.Fatal("approved player could not open team details")
	}
	denied := invite
	denied.Member.User.ID = "1101"
	if strings.Contains(fmt.Sprint(d.dispatch(denied)), detailsText) {
		t.Fatal("non-participant received private team details")
	}
	saveInvite := func(user string) {
		body := fmt.Sprintf(`{"site":"https://example.org","invite_url":"https://example.org/join","expires_at":%q,"users":[%q]}`, now.Add(time.Hour).Format(time.RFC3339), user)
		if err := os.WriteFile(d.invites.path(event.ID), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	saveInvite("987")
	if d.dispatch(invite)["components"] != nil {
		t.Fatal("unapproved player received an invite")
	}
	saveInvite(player)
	if d.dispatch(invite)["components"] == nil {
		t.Fatal("approved player did not receive an invite")
	}
	personal := invite
	personal.Data.CustomID = "ctf_registered:" + strconv.Itoa(event.ID)
	if got := fmt.Sprint(d.dispatch(personal)); !strings.Contains(got, "Undo registration") {
		t.Fatal(got)
	}
	personal.Data.CustomID = "ctf_pick"
	personal.Data.Values = []string{"mine"}
	if typ, data := d.initialReply(personal); typ != 5 || data["flags"] != 64 {
		t.Fatal("personal list must be private")
	}
	if got := fmt.Sprint(d.dispatch(personal)); !strings.Contains(got, "Registered ✓") || !strings.Contains(got, "Export calendar") {
		t.Fatal(got)
	}
	personal.Data.Values = []string{strconv.Itoa(event.ID)}
	if got := fmt.Sprint(d.dispatch(personal)); !strings.Contains(got, "Undo registration") {
		t.Fatal(got)
	}
	personal.Data.CustomID = "ctf_calendar:0"
	if got := d.dispatch(personal)["_calendar"]; got == nil || !strings.Contains(string(got.(calendarFile)), "Gannet Grove") {
		t.Fatal("missing calendar")
	}
	other := personal
	other.Member.User.ID = "1101"
	if d.dispatch(other)["_calendar"] != nil {
		t.Fatal("another player could read personal calendar")
	}
	other.Data.CustomID = "ctf_registered:" + strconv.Itoa(event.ID)
	if d.dispatch(other)["components"] != nil {
		t.Fatal("non-participant registered")
	}
	team := d.roster(event.ID, 0)["content"].(string)
	if !strings.Contains(team, "1/1 marked registered") || !strings.Contains(team, "1 signed up") || !strings.Contains(team, "- wren") {
		t.Fatalf("team view did not show the signed up player: %s", team)
	}
	undo := personal
	undo.Data.CustomID = "ctf_unregistered:" + strconv.Itoa(event.ID)
	d.dispatch(undo)
	if !strings.Contains(fmt.Sprint(d.roster(event.ID, 0)), "0/1 marked registered") {
		t.Fatal("registration undo failed")
	}
	fresh := d.details(event.ID, true, false, false)
	if !strings.Contains(fmt.Sprint(fresh), "Silver cups") || starterEdits < 3 {
		t.Fatalf("refresh did not update details and starter: %v", fresh)
	}
	d.remind(now.Add(2*time.Hour + 10*time.Minute))
	d.remind(now.Add(2*time.Hour + 15*time.Minute))
	if len(pings) != 1 || fmt.Sprint(pings[0]["allowed_mentions"].(map[string]any)["roles"]) != "["+role+"]" {
		t.Fatalf("expected one reminder scoped to the event role: %v", pings)
	}

	d.participate(u, event.ID, false, false)
	if d.dispatch(personal)["_calendar"] != nil {
		t.Fatal("left event remained in calendar")
	}
	if d.dispatch(invite)["components"] != nil {
		t.Fatal("former player received invite")
	}
	if roleOn || member {
		t.Fatal("leaving did not clear role and thread membership")
	}
	replied = true
	d.pruneEmptySignups(time.Now().Add(time.Minute))
	if deletes != 0 {
		t.Fatal("a thread with a reply was deleted")
	}
	replied = false
	hiddenHistory = true
	d.pruneEmptySignups(time.Now().Add(time.Minute))
	if deletes != 0 {
		t.Fatal("an unreadable thread was deleted")
	}
	hiddenHistory = false
	d.pruneEmptySignups(time.Now().Add(time.Minute))
	post, err := db.GetDiscordCTFPost(ctx, guild, event.ID)
	if deletes != 1 || post.ThreadID != "" || err != nil {
		t.Fatalf("empty signup was not removed: deletes=%d, post=%+v, err=%v", deletes, post, err)
	}

	if result := d.dispatch(signup)["content"].(string); !strings.Contains(result, "<#706>") {
		t.Fatalf("could not reopen the empty signup for cancellation test: %s", result)
	}
	d.participate(u, event.ID, true, false)
	var cancelAction discordInteraction
	cancelAction.Type, cancelAction.GuildID = 3, guild
	cancelAction.Member.User.ID, cancelAction.Member.Roles = player, []string{"512"}
	cancelAction.Data.CustomID = "ctf_cancel_confirm:" + strconv.Itoa(event.ID)
	if got := d.dispatch(cancelAction)["content"]; got != "Only the server owner can cancel a signup." {
		t.Fatalf("staff member could cancel the signup: %v", got)
	}
	cancelAction.Member.User.ID = owner
	liveOwner = player
	if got := d.dispatch(cancelAction)["content"]; got != "Only the server owner can cancel a signup." {
		t.Fatalf("previous server owner could cancel the signup: %v", got)
	}
	liveOwner = owner
	cancelAction.Data.CustomID = "ctf_cancel:" + strconv.Itoa(event.ID)
	if got := fmt.Sprint(d.dispatch(cancelAction)); !strings.Contains(got, "Confirm cancellation") || !threadExists || !member {
		t.Fatalf("cancel action should ask for confirmation before removing an active signup: %s", got)
	}
	cancelling, denyDelete, replied = true, true, true
	cancelAction.Data.CustomID = "ctf_cancel_confirm:" + strconv.Itoa(event.ID)
	if got := d.dispatch(cancelAction)["content"].(string); !strings.Contains(got, "will retry") {
		t.Fatalf("failed thread delete did not leave cleanup pending: %s", got)
	}
	roster, err = db.ListDiscordCTFParticipants(event.ID)
	if err != nil || len(roster) != 0 {
		t.Fatalf("cancellation did not clear the roster: %v, %v", roster, err)
	}
	if got := d.participate(u, event.ID, true, true)["content"]; got != signupResetMessage {
		t.Fatalf("Join should ask for a retry while cleanup is pending: %v", got)
	}
	if got := d.dispatch(signup)["content"]; got != signupResetMessage {
		t.Fatalf("staff could open a signup while cleanup was pending: %v", got)
	}
	events, err := db.ListDiscordUpcomingCTFEvents(now, now.Add(8*time.Hour), 0, guild)
	if err != nil {
		t.Fatal(err)
	}
	for _, listed := range events {
		if listed.ID == event.ID {
			t.Fatalf("cancelled event %d remains on the Discord board", event.ID)
		}
	}
	if _, err := db.GetCTFEvent(event.ID); err != nil {
		t.Fatalf("cancellation removed the shared CTF catalogue entry: %v", err)
	}
	denyDelete = false
	d.retryCancelledSignups()
	d.retryCancelledSignups()
	post, err = db.GetDiscordCTFPost(ctx, guild, event.ID)
	if deletes != 2 || roleDeletes != 1 || post.ThreadID != "" || err != nil || threadExists || roleOn {
		t.Fatalf("cleanup did not remove the active signup and role once: deletes=%d, roleDeletes=%d, post=%+v, err=%v", deletes, roleDeletes, post, err)
	}
	if _, err := d.ensureSignup(event.ID, role); !errors.Is(err, errDiscordSignupCancelled) {
		t.Fatalf("old role could create a thread after reset: %v", err)
	}
	if _, err := d.ensureEventRole(event, 908); !errors.Is(err, errDiscordSignupCancelled) {
		t.Fatalf("old staff join could create a role after reset: %v", err)
	}
	if _, err := os.Stat(d.invites.path(event.ID)); !os.IsNotExist(err) {
		t.Fatal("invite configuration survived cancellation")
	}
	beforeFreshJoin := creates
	if got := fmt.Sprint(d.participate(u, event.ID, true, false)); !strings.Contains(got, "Joined") || creates != beforeFreshJoin {
		t.Fatalf("a regular member could not join the reset event: %s", got)
	}
	for range []int{0, 1} {
		if got := fmt.Sprint(d.participate(u, event.ID, true, true)); !strings.Contains(got, "Team thread <#706>") ||
			creates != beforeFreshJoin+1 || !threadExists || !roleOn || !member {
			t.Fatalf("staff join did not create exactly one fresh signup thread: %s", got)
		}
	}
	if cancelled, err := db.IsDiscordCTFCancelled(ctx, guild, event.ID); err != nil || cancelled {
		t.Fatalf("reset marker remained after cleanup: %v, %v", cancelled, err)
	}
	d.remind(now.Add(2*time.Hour + 15*time.Minute))
	if len(pings) != 2 {
		t.Fatalf("the previous roster's reminder prevented delivery to the fresh signup: %v", pings)
	}
	if got := fmt.Sprint(d.dispatch(cancelAction)); !strings.Contains(got, "sign up again") {
		t.Fatalf("successful reset should tell the user to use the normal Join button: %s", got)
	}

	evening := time.Date(now.Year(), now.Month(), now.Day(), 19, 0, 0, 0, appLocation()).AddDate(0, 0, 1)
	var manual discordInteraction
	manual.ID, manual.Type, manual.GuildID, manual.ApplicationID, manual.Token = "301", 3, guild, app, "garnet"
	manual.Member.User.ID = player
	manual.Data.CustomID = "ctf_openadd"
	if typ, _ := d.initialReply(manual); typ != 4 {
		t.Fatalf("regular member opened Add a CTF: response %d", typ)
	}
	manual.Member.Roles = []string{"512"}
	if typ, _ := d.initialReply(manual); typ != 9 {
		t.Fatalf("staff could not open Add a CTF: response %d", typ)
	}
	manual.Type = 5
	manual.Data.CustomID = "ctf_add"
	for key, value := range map[string]string{
		"title":  "Clover Vale",
		"start":  evening.Add(time.Hour).Format("2006-01-02 15:04"),
		"finish": evening.Add(3 * time.Hour).Format(time.RFC3339),
		"notes":  "Solo or team.\nPrizes: Medals",
	} {
		manual.Data.Components = append(manual.Data.Components, discordModalComponent{Component: discordModalField{CustomID: key, Value: value}})
	}
	manual.Member.Roles = nil
	if got := d.dispatch(manual)["content"]; got != "Staff can add CTFs." {
		t.Fatalf("regular member was able to submit a CTF: %v", got)
	}
	manual.Member.Roles = []string{"512"}
	for range []int{0, 1} {
		card := fmt.Sprint(d.dispatch(manual))
		if !strings.Contains(card, "Create signup") || !strings.Contains(card, "Medals") || strings.Contains(card, "Refresh from CTFtime") {
			t.Fatalf("manual event card has incorrect actions or details: %s", card)
		}
	}
	d.sendDailyRoundup(evening.Add(-time.Minute))
	if len(roundups) != 0 {
		t.Fatal("roundup posted before the configured time")
	}
	d.sendDailyRoundup(evening)
	d.sendDailyRoundup(evening.Add(time.Minute))
	if len(roundups) != 1 || strings.Count(fmt.Sprint(roundups[0]), "Clover Vale") != 2 ||
		!strings.Contains(fmt.Sprint(roundups[0]), "ctf_browse:months") ||
		!strings.Contains(fmt.Sprint(roundups[0]), "ctf_refresh_roundup") ||
		roundups[0]["enforce_nonce"] != true {
		t.Fatalf("roundup did not include the manual event once with navigation: %v", roundups)
	}
	manualEvents, err := db.ListDiscordUpcomingCTFEvents(evening, evening.Add(2*time.Hour), 0, guild)
	if err != nil || len(manualEvents) != 1 || manualEvents[0].Title != "Clover Vale" {
		t.Fatalf("expected the saved manual event: %v, %v", manualEvents, err)
	}
	signup.Data.CustomID = "ctf_join:" + strconv.Itoa(manualEvents[0].ID)
	signup.Member.Roles = nil
	createsBeforeJoin := creates
	if got := d.dispatch(signup)["content"].(string); !strings.Contains(got, "1 on roster") || creates != createsBeforeJoin {
		t.Fatalf("regular member's signup should save without creating a thread: %s", got)
	}
	signup.Member.Roles = []string{"512"}
	for range []int{0, 1} {
		if got := d.dispatch(signup)["content"].(string); !strings.Contains(got, "Already joined") ||
			!strings.Contains(got, "Team thread <#706>") || !member || !roleOn || creates != createsBeforeJoin+1 {
			t.Fatalf("staff retry should open one thread and add the existing signup: %s", got)
		}
	}
	var refresh discordInteraction
	refresh.Type, refresh.GuildID, refresh.ChannelID = 3, guild, channel
	refresh.Data.CustomID = "ctf_refresh_roundup"
	refresh.Message.ID, refresh.Message.Content, refresh.Message.Author.ID = "808", discordRoundupTitle, player
	d.dispatch(refresh)
	if calendarFetches != 0 || len(roundupEdits) != 0 {
		t.Fatal("Refresh accepted a message that Blue did not author")
	}
	refresh.Message.Author.ID = app
	for range []int{0, 1} {
		if result := d.dispatch(refresh); !strings.Contains(fmt.Sprint(result), "Roundup refreshed") {
			t.Fatalf("could not refresh the original roundup: %v", result)
		}
	}
	if len(roundupEdits) != 2 || len(roundups) != 1 || calendarFetches != 1 ||
		!strings.Contains(fmt.Sprint(roundupEdits[0]), "Gannet Grove refreshed from calendar") ||
		!strings.Contains(fmt.Sprint(roundupEdits[0]), "1 signed up") {
		t.Fatalf("Refresh did not edit the same message using CTFtime and current signups: %v", roundupEdits)
	}
}

func TestDiscordStaffUpdateModal(t *testing.T) {
	d := &discordService{guild: "201", app: "302", admins: map[string]bool{"403": true},
		staffRoles: map[string]bool{"605": true, "706": true}}
	var i discordInteraction
	body := `{"type":3,"guild_id":"201","application_id":"302","token":"heather","member":{"user":{"id":"504"},"roles":["605"]},"data":{"custom_id":"ctf_openupdate:12"}}`
	if err := json.Unmarshal([]byte(body), &i); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{i.Member.Roles[0], "706"} {
		i.Member.Roles = []string{role}
		typ, form := d.initialReply(i)
		if typ != 9 || form["custom_id"] != "ctf_update:12" {
			t.Fatalf("update button did not open the correct form for role %s: %d, %v", role, typ, form)
		}
	}
	i.Member.Roles = []string{"807"}
	if typ, form := d.initialReply(i); typ != 4 || form["flags"] != 64 {
		t.Fatalf("non-staff could open a team update: %d, %v", typ, form)
	}
	i.Member.User.ID = "403"
	if typ, _ := d.initialReply(i); typ != 9 {
		t.Fatalf("allowlisted owner lost access to team updates: response %d", typ)
	}
}

func TestScheduleWindows(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 30, 0, 0, time.UTC)
	if got := scheduleEnd(now, scheduleTwoMonths); !got.Equal(time.Date(2027, 2, 28, 15, 30, 0, 0, time.UTC)) {
		t.Fatal(got)
	}
	if got := scheduleEnd(now, scheduleFortnight); !got.Equal(now.AddDate(0, 0, 14)) {
		t.Fatal(got)
	}
	buttons := discordBoardButtons(true)["components"].([]map[string]any)
	if len(buttons) != 5 || buttons[0]["label"] != "Next 2 weeks" || buttons[1]["label"] != "Next 2 months" || buttons[4]["label"] != "Refresh" {
		t.Fatal(buttons)
	}
	empty := fmt.Sprint(discordSchedule(nil, false, scheduleFortnight, 0, now))
	if !strings.Contains(empty, "Next 2 months") {
		t.Fatal(empty)
	}
	events := make([]database.CTFEvent, 11)
	for n := range events {
		events[n] = database.CTFEvent{ID: n + 1, Title: "test", StartTime: now.AddDate(0, 0, 15+n)}
	}
	long := fmt.Sprint(discordSchedule(events, false, scheduleTwoMonths, 0, now))
	if !strings.Contains(long, "ctf_list:upcoming:0:1") || !strings.Contains(long, "Next 2 weeks") {
		t.Fatal(long)
	}
}
