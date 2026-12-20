package ctf

import (
	"blue/config"
	"blue/database"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type discordTestTransport func(*http.Request) (*http.Response, error)

func (f discordTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscordRolePing(t *testing.T) {
	message := discordRolePing("314", "@everyone <@&271> <@123>")
	mentions := message["allowed_mentions"].(map[string]any)
	if len(mentions["parse"].([]string)) != 0 || fmt.Sprint(mentions["roles"]) != "[314]" || mentions["users"] != nil {
		t.Fatalf("unexpected allowed mentions: %#v", mentions)
	}
	if !strings.HasPrefix(message["content"].(string), "<@&314> ") {
		t.Fatal("event role was not mentioned")
	}
}

func TestDiscordEventRoles(t *testing.T) {
	dsn := os.Getenv("BLUE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set BLUE_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	testDB, err := database.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer testDB.Close()
	oldDB, oldCfg := db, cfg
	db, cfg = testDB, &config.Config{CTFReminderMinutes: 30}
	defer func() { db, cfg = oldDB, oldCfg }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	now := time.Now()
	const guild, channel, role, admin, existing, newcomer = "117", "228", "339", "440", "551", "662"
	event, err := db.UpsertCTFEvent(&database.CTFEvent{
		Title: "Calder Ridge", Format: "Jeopardy", StartTime: now.Add(10 * time.Minute), FinishTime: now.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var creates int
	var roleExists, denyAssignment bool
	members := make(map[string]bool)
	var posts []map[string]any
	response := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}
	d := &discordService{
		ctx: ctx, guild: guild, channel: channel, token: "wicker", admins: map[string]bool{admin: true},
		client: &http.Client{Transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			if r.Header.Get("Authorization") != "Bot wicker" {
				t.Error("missing test authorization")
			}
			const roleJSON = `{"id":"339","permissions":"0","managed":false,"mentionable":false}`
			switch r.Method + " " + r.URL.Path {
			case "POST /api/v10/guilds/" + guild + "/roles":
				creates++
				roleExists = true
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["permissions"] != "0" || body["mentionable"] != false {
					t.Errorf("unsafe role payload: %#v, %v", body, err)
				}
				return response(http.StatusOK, roleJSON)
			case "GET /api/v10/guilds/" + guild + "/roles/" + role:
				if !roleExists {
					return response(http.StatusNotFound, `{"code":10011}`)
				}
				return response(http.StatusOK, roleJSON)
			case "DELETE /api/v10/guilds/" + guild + "/roles/" + role:
				roleExists = false
				members = make(map[string]bool)
				return response(http.StatusNoContent, "")
			case "POST /api/v10/channels/" + channel + "/messages":
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				posts = append(posts, body)
				return response(http.StatusOK, "{}")
			}
			parts := strings.Split(r.URL.Path, "/")
			if len(parts) != 9 || parts[3] != "guilds" || parts[4] != guild || parts[5] != "members" || parts[7] != "roles" || parts[8] != role {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				return response(http.StatusBadRequest, "{}")
			}
			if denyAssignment {
				return response(http.StatusForbidden, `{"code":50013}`)
			}
			members[parts[6]] = r.Method == http.MethodPut
			return response(http.StatusNoContent, "")
		})},
	}

	participant := func(userID string, join bool) string {
		return d.participate(discordUser{ID: userID, Username: "Sorrel"}, event.ID, join, false)["content"].(string)
	}
	if got := participant(existing, true); !strings.HasPrefix(got, "Joined") || creates != 0 {
		t.Fatalf("pre-announcement roster failed: %s", got)
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := d.ensureEventRole(event, 0)
			results <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if creates != 1 || !members[existing] {
		t.Fatalf("wanted one role and backfilled member, got %d roles and %v", creates, members)
	}

	dispatch := func(name, userID, message string) string {
		body := fmt.Sprintf(`{"type":2,"member":{"user":{"id":%q}},"data":{"name":%q,"options":[{"name":"id","value":%d},{"name":"message","value":%q}]}}`, userID, name, event.ID, message)
		var i discordInteraction
		if err := json.Unmarshal([]byte(body), &i); err != nil {
			t.Fatal(err)
		}
		return d.dispatch(i)["content"].(string)
	}
	if got := dispatch("ctfannounce", newcomer, ""); got != "No permission." || len(posts) != 0 {
		t.Fatalf("unauthorized announcement: %s", got)
	}
	if got := dispatch("ctfannounce", admin, ""); !strings.HasPrefix(got, "Posted the signup") || posts[0]["components"] == nil {
		t.Fatalf("announcement failed: %s", got)
	}

	denyAssignment = true
	if got := participant(newcomer, true); !strings.Contains(got, "retry") {
		t.Fatalf("failed role assignment appeared to succeed: %s", got)
	}
	people, err := db.ListDiscordCTFParticipants(event.ID)
	if err != nil || len(people) != 1 {
		t.Fatalf("failed assignment changed roster: %v, %v", people, err)
	}
	denyAssignment = false
	if got := participant(newcomer, true); !strings.Contains(got, "Event pings are on") || !members[newcomer] {
		t.Fatalf("join failed: %s", got)
	}
	if got := participant(newcomer, false); !strings.Contains(got, "Event pings are off") || members[newcomer] {
		t.Fatalf("leave failed: %s", got)
	}
	if got := dispatch("ctfupdate", admin, "Meet in ten. @everyone <@&999>"); !strings.HasPrefix(got, "Posted the event update") {
		t.Fatalf("update failed: %s", got)
	}
	d.remind(now)
	d.remind(now)
	if len(posts) != 3 {
		t.Fatalf("wanted one signup, update and reminder, got %d posts", len(posts))
	}
	for _, p := range posts[1:] {
		mentions := p["allowed_mentions"].(map[string]any)
		if fmt.Sprint(mentions["roles"]) != "["+role+"]" || fmt.Sprint(mentions["parse"]) != "[]" || mentions["users"] != nil {
			t.Fatalf("unexpected update or reminder mentions: %#v", mentions)
		}
	}
	d.retireEventRoles(event.FinishTime.Add(time.Second))
	stored, err := db.GetDiscordEventRole(ctx, guild, event.ID)
	if err != nil || stored != "" || roleExists {
		t.Fatalf("role cleanup failed: role %q, Discord exists %t, %v", stored, roleExists, err)
	}
	people, err = db.ListDiscordCTFParticipants(event.ID)
	wantID, _ := strconv.ParseInt(existing, 10, 64)
	if err != nil || len(people) != 1 || people[0].UserID != wantID {
		t.Fatalf("cleanup changed roster: %v, %v", people, err)
	}
}

func TestDiscordGatewayInteraction(t *testing.T) {
	var calls []string
	d := &discordService{
		ctx: context.Background(), app: "114", guild: "225",
		client: &http.Client{Transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, r.Method+" "+r.URL.Path)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			switch r.Method {
			case http.MethodPost:
				if body["type"] != float64(5) || body["data"].(map[string]any)["flags"] != float64(64) {
					t.Fatalf("expected an ephemeral deferred response, got %#v", body)
				}
			case http.MethodPatch:
				if !strings.Contains(body["content"].(string), "the CTF board") {
					t.Fatalf("expected command output, got %#v", body)
				}
			}
			return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		})},
	}
	d.gatewayInteraction([]byte(`{"type":2,"id":"336","application_id":"114","guild_id":"225","token":"opal","member":{"user":{"id":"447"}},"data":{"name":"ctfhelp"}}`))
	if fmt.Sprint(calls) != "[POST /api/v10/interactions/336/opal/callback PATCH /api/v10/webhooks/114/opal/messages/@original]" {
		t.Fatalf("unexpected Gateway requests: %v", calls)
	}
}

func TestDiscordCommandRegistrationRetriesRateLimit(t *testing.T) {
	calls := 0
	d := &discordService{
		ctx: context.Background(), app: "114", guild: "225",
		client: &http.Client{Transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			status, body := http.StatusCreated, "{}"
			if calls == 1 {
				status, body = http.StatusTooManyRequests, `{"retry_after":0.001}`
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		})},
	}
	if err := d.registerCommand(discordCommand("ctfhelp", "Show help")); err != nil || calls != 2 {
		t.Fatalf("registration returned %v after %d requests", err, calls)
	}
}
