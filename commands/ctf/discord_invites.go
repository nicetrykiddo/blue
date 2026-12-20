package ctf

import (
	"blue/database"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Credentials stay bound to the origin explicitly entered at setup.
type inviteConfig struct {
	Details        string          `json:"details,omitempty"`
	Login          string          `json:"login_url,omitempty"`
	DiscordManaged bool            `json:"discord_managed,omitempty"`
	Code           string          `json:"team_code"`
	Provider       *inviteProvider `json:"provider"`
	Site           string          `json:"site"`
	Captain        string          `json:"ctfd_token"`
	Link           string          `json:"invite_url"`
	Until          time.Time       `json:"expires_at"`
	Users          []string        `json:"users"`
	Roles          []string        `json:"roles"`
}
type inviteResult struct {
	key                [32]byte
	link, code, status string
	retry, expires     time.Time
}
type teamInvites struct {
	dir       string
	transport http.RoundTripper
	cache     sync.Map // event ID -> inviteResult, written under WithDiscordEvent
}

func (m *teamInvites) path(id int) string {
	return filepath.Join(m.dir, strconv.Itoa(id)+".json")
}
func (m *teamInvites) clear(id int) error {
	m.cache.Delete(id)
	if m.dir == "" {
		return nil
	}
	err := os.Remove(m.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func (m *teamInvites) read(id int) (inviteConfig, [32]byte, error) {
	var c inviteConfig
	var key [32]byte
	if m.dir == "" {
		return c, key, os.ErrNotExist
	}
	file, err := os.Open(m.path(id))
	if err != nil {
		return c, key, err
	}
	defer file.Close()
	stat, err := file.Stat()
	invalid := errors.New("invalid invite configuration")
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 || stat.Size() > 16384 {
		return c, key, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, 16385))
	if err != nil {
		return c, key, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return c, key, invalid
	}
	if discordTextLength(c.Details) > 1400 || c.Login != "" && !validTeamLogin(c.Login) {
		return c, key, invalid
	}
	if c.Site == "" && !c.hasInviteMethod() {
		return c, sha256.Sum256(data), nil
	}
	c.Site = strings.TrimSuffix(c.Site, "/")
	site, err := url.Parse(c.Site)
	if err != nil || site.Scheme != "https" || site.Hostname() == "" || site.User != nil || c.Site != "https://"+site.Host || (c.Captain != "" && c.Link != "") {
		return c, key, invalid
	}
	modes := 0
	for _, v := range []bool{c.Provider != nil, c.Code != "", c.Link != "", c.Captain != ""} {
		if v {
			modes++
		}
	}
	if modes > 1 || c.Provider != nil && !c.Provider.valid() || c.Code != "" && (!teamCode.MatchString(c.Code) || c.Until.IsZero()) || c.Link != "" && (!validTeamLink(c.Site, c.Link) || c.Until.IsZero()) {
		return c, key, invalid
	}
	return c, sha256.Sum256(data), nil
}
func (c inviteConfig) allows(i discordInteraction) bool {
	if slices.Contains(c.Users, i.Member.User.ID) {
		return true
	}
	for _, role := range i.Member.Roles {
		if slices.Contains(c.Roles, role) {
			return true
		}
	}
	return false
}

func (m *teamInvites) resolve(ctx context.Context, id int, c inviteConfig, key [32]byte, now time.Time) (out inviteResult) {
	old, _ := m.cache.Load(id)
	prev, _ := old.(inviteResult)
	if prev.key == key && now.Before(prev.retry) {
		return prev
	}
	out = inviteResult{key: key, retry: now.Add(10 * time.Minute), status: "Team invite unavailable. Ask the captain to check setup."}
	defer func() {
		// A temporary provider outage should not invalidate a still usable link.
		if prev.key == key && out.link == "" && out.code == "" && now.Before(prev.expires) {
			out.link, out.code, out.expires = prev.link, prev.code, prev.expires
			if out.retry.After(out.expires) {
				out.retry = out.expires
			}
		}
		m.cache.Store(id, out)
	}()
	if c.Link != "" || c.Code != "" {
		if !now.Before(c.Until) {
			out.status = "Invite expired. Ask the captain for a new link."
			return out
		}
		out.link, out.code, out.expires, out.retry = c.Link, c.Code, c.Until, c.Until
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	client := http.Client{Transport: m.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.DiscordManaged && m.transport == nil {
		client.Transport = &discordInviteTransport
	}
	if c.Provider != nil {
		return c.Provider.renew(ctx, &client, c.Site, now, out)
	}
	if name := hostedPlatform(c.Site); name != "" {
		out.status = platformInstructions(name)
		return out
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Site+"/", nil)
	if err != nil {
		return out
	}
	res, err := client.Do(req)
	if err != nil {
		return out
	}
	page, err := io.ReadAll(io.LimitReader(res.Body, 512<<10))
	res.Body.Close()
	if err != nil || res.StatusCode != 200 {
		return out
	}
	name := invitePlatform(string(page))
	if name != "CTFd" || c.Captain == "" {
		prev = inviteResult{}
		out.status = platformInstructions(name)
		return out
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.Site+"/api/v1/teams/me/members", strings.NewReader("{}"))
	if err != nil {
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Token "+c.Captain)
	res, err = client.Do(req)
	if err != nil {
		return out
	}
	defer res.Body.Close()
	var reply struct {
		Success bool
		Data    struct{ Code string }
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 16384)).Decode(&reply) != nil || !reply.Success {
		return out
	}
	code := reply.Data.Code
	if code == "" || len(code) > 400 || strings.Contains(code, c.Captain) {
		return out
	}
	link := c.Site + "/teams/invite?code=" + url.QueryEscape(code)
	if len(link) > 512 {
		return out
	}
	out.link, out.retry, out.expires = link, now.Add(23*time.Hour), now.Add(24*time.Hour-time.Minute)
	out.status = ""
	return out
}

func (d *discordService) teamInvite(i discordInteraction, id int) map[string]any {
	answer := discordText("Join this event first. Invites are limited to approved players.")
	uid, err := discordRosterID(i.Member.User.ID)
	if err != nil {
		return answer
	}
	err = db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		joined, err := tx.HasParticipant(uid)
		if err != nil || !joined {
			return err
		}
		event, err := tx.Details()
		if err != nil {
			return err
		}
		if !event.FinishTime.After(time.Now()) {
			answer = discordText("This CTF has ended.")
			return nil
		}
		c, key, err := d.invites.read(id)
		if err != nil {
			answer = discordText("No team invite is ready yet. Your signup is saved.")
			// Public registration instructions require no credentials or network requests.
			if site, parseErr := url.Parse(event.URL); parseErr == nil && site.Scheme == "https" && site.User == nil {
				if name := hostedPlatform("https://" + site.Host); name != "" {
					answer = discordText(platformInstructions(name))
				}
			}
			return nil
		}
		if !d.isOwner(i) && !d.admins[i.Member.User.ID] && !c.allows(i) {
			return nil
		}
		details := c.Details
		var buttons []map[string]any
		if c.Login != "" {
			buttons = append(buttons, map[string]any{"type": 2, "style": 5, "label": "Open team login", "url": c.Login})
		}
		if c.hasInviteMethod() || c.Site != "" && details == "" && c.Login == "" {
			result := d.invites.resolve(d.ctx, id, c, key, time.Now())
			status := result.status
			if result.expires.After(time.Now()) {
				if result.code != "" {
					status = "Website team code · `" + result.code + "`"
					buttons = append(buttons, map[string]any{"type": 2, "style": 5, "label": "Competition site", "url": c.Site})
				} else if result.link != "" {
					status = "Use the button to join the website team."
					if result.link != c.Login {
						buttons = append(buttons, map[string]any{"type": 2, "style": 5, "label": "Join website team", "url": result.link})
					}
				}
			}
			details = strings.TrimSpace(details + "\n\n" + status)
		}
		if !event.FinishTime.After(time.Now()) {
			return nil
		}
		if details == "" {
			details = "No team details have been added yet."
			if len(buttons) > 0 {
				details = "Use the button to open the team login."
			}
		}
		answer = discordText(details)
		answer["flags"] = 4 // Suppress link previews for private team details.
		if len(buttons) > 0 {
			answer["components"] = []map[string]any{discordRow(buttons...)}
		}

		return nil
	})
	if err != nil {
		return discordText("Invite unavailable. Please try again later.")
	}
	return answer
}

// Run separately from reminders. Idle events need no fresh invite.
func (d *discordService) maintainInvites() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		entries, err := os.ReadDir(d.invites.dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Print("Cannot read team invite directory")
		}
		for _, entry := range entries {
			id, err := strconv.Atoi(strings.TrimSuffix(entry.Name(), ".json"))
			if err != nil || id <= 0 || entry.Name() != strconv.Itoa(id)+".json" || !entry.Type().IsRegular() {
				continue
			}
			err = db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
				event, err := tx.Details()
				if err != nil {
					return err
				}
				if !event.FinishTime.After(time.Now()) {
					return d.invites.clear(id)
				}
				if event.VoteCount == 0 {
					return nil
				}
				if err := discordSignupOpen(tx); err != nil {
					return err
				}
				c, key, err := d.invites.read(id)
				if err != nil {
					return err
				}
				if !c.hasInviteMethod() {
					return nil
				}
				r := d.invites.resolve(d.ctx, id, c, key, time.Now())
				if r.link == "" && r.code == "" && (c.Captain != "" || c.Provider != nil || c.Link != "" || c.Code != "") {
					return errors.New("renewal unavailable")
				}
				return nil
			})
			if err != nil {
				log.Printf("Check team invite setup for event %d", id)
			}
		}
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c inviteConfig) hasInviteMethod() bool {
	return c.Link != "" || c.Code != "" || c.Captain != "" || c.Provider != nil
}

func validTeamLogin(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.User == nil && publicInviteHostname(u.Hostname()) &&
		(u.Port() == "" || u.Port() == "443") && len(link) <= 512 && !strings.ContainsAny(link, " \r\n\t\\")
}
