package ctf

import (
	"blue/database"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func inviteSetupEvent(customID string) (int, string) {
	parts := strings.Split(customID, ":")
	if len(parts) != 3 {
		return 0, ""
	}
	id, err := strconv.Atoi(parts[2])
	if err != nil || id <= 0 || id > 2147483647 {
		return 0, ""
	}
	switch parts[1] {
	case "link", "code", "ctfd", "api", "details":
		return id, parts[1]
	}
	return 0, ""
}

func inviteSetupModal(id int, mode string) map[string]any {
	field := func(key, label, hint string, max int, required bool) map[string]any {
		return map[string]any{"type": 18, "label": label, "description": hint, "component": map[string]any{
			"type": 4, "custom_id": key, "style": 1, "max_length": max, "required": required,
		}}
	}
	rows := []map[string]any{}
	if mode != "link" && mode != "details" {
		rows = append(rows, field("site", "Competition website", "HTTPS address of the competition platform", 256, true))
	}
	if mode == "details" {
		notes := field("notes", "Team details", "Enter the team name, login instructions or shared team credential.", 1400, false)
		notes["component"].(map[string]any)["style"] = 2
		rows = append(rows, notes, field("login", "Team login link (optional)", "Paste an HTTPS link. Blank clears the saved link.", 512, false))
	} else if mode == "api" {
		rows = append(rows,
			field("value", "API bearer token (optional)", "Use the token issued by the competition platform.", 512, false),
			field("endpoint", "API method and path", "For example, POST /api/team/invite", 256, true),
			field("result", "Response format, fields and expiry", "For example, url data.link data.expiry or code data.code 60 (minutes)", 256, true))
	} else if mode == "ctfd" {
		rows = append(rows, field("value", "CTFd captain API token", "Discord passes this token to Blue. Blue never displays it.", 512, true))
	} else {
		label := "Team invite link"
		if mode == "code" {
			label = "Team invitation code"
		}
		rows = append(rows, field("value", label, "Use a team invitation issued by the organizer", 512, true),
			field("expires", "Expires (optional)", "YYYY-MM-DD HH:MM in "+appLocation().String()+". Blank uses the event end.", 40, false))
	}
	selectField := func(key, label string, kind int) map[string]any {
		return map[string]any{"type": 18, "label": label, "description": "Leave blank to keep existing access.", "component": map[string]any{
			"type": kind, "custom_id": key, "min_values": 0, "max_values": 20, "required": false,
		}}
	}
	rows = append(rows, selectField("roles", "Allowed roles (optional)", 6))
	if mode != "api" {
		rows = append(rows, selectField("users", "Allowed people (optional)", 5))
	}
	return map[string]any{"custom_id": fmt.Sprintf("ctf_invite_save:%s:%d", mode, id), "title": "Manage team access", "components": rows}
}

func (d *discordService) saveTeamInvite(i discordInteraction, id int, mode string) map[string]any {
	if !d.canManageCTF(i) {
		return discordText("Only staff can manage team invites.")
	}
	fields := map[string]string{}
	selections := map[string][]string{}
	for _, row := range i.Data.Components {
		fields[row.Component.CustomID] = strings.TrimSpace(row.Component.Value)
		selections[row.Component.CustomID] = row.Component.Values
		for _, field := range row.Components {
			fields[field.CustomID] = strings.TrimSpace(field.Value)
		}
	}
	var issue string
	err := db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		event, err := tx.Details()
		if err != nil {
			return err
		}
		if !event.FinishTime.After(time.Now()) {
			issue = "This CTF has already ended."
			return nil
		}
		current, _, err := d.invites.read(id)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		config := current
		if mode == "details" {
			config.Details, config.Login = fields["notes"], fields["login"]
			if discordTextLength(config.Details) > 1400 || config.Login != "" && !validTeamLogin(config.Login) {
				issue = "Enter up to 1,400 characters and use a public HTTPS login link."
				return nil
			}
		} else if issue = configureInvite(&config, fields, mode, event.FinishTime); issue != "" {
			return nil
		}
		for _, key := range []string{"users", "roles"} {
			ids := selections[key]
			if len(ids) == 0 {
				continue
			}
			for _, target := range ids {
				if _, err := discordRosterID(target); err != nil || target == d.guild {
					issue = "Choose specific people or roles. @everyone cannot be added."
					return nil
				}
			}
			if key == "roles" {
				config.Roles = ids
			} else {
				config.Users = ids
			}
		}
		return d.invites.save(id, config)
	})
	if err != nil {
		return discordText("Could not save this event’s invite settings. The previous settings were kept if the save did not complete.")
	}
	if issue != "" {
		return discordText(issue)
	}
	return discordText("Team access saved. Approved players can open **Team access** after joining.")
}

func (m *teamInvites) save(id int, config inviteConfig) error {
	if m.dir == "" {
		return errors.New("invite directory unavailable")
	}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(m.dir, ".invite-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), m.path(id)); err != nil {
		return err
	}
	m.cache.Delete(id)
	return nil
}

func publicInviteHostname(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") {
		return false
	}
	_, err := netip.ParseAddr(host)
	return err != nil
}

// Resolve and pin the address used for each connection. This keeps a staff
// configurator from directing server-side requests to internal services.
var discordInviteTransport = http.Transport{
	DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil || port != "443" || !publicInviteHostname(host) {
			return nil, errors.New("invalid invite destination")
		}
		addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, errors.New("could not resolve invite destination")
		}
		dialer := net.Dialer{}
		for _, address := range addresses {
			ip := address.Unmap()
			if !publicInviteAddress(ip) {
				continue
			}
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errors.New("no reachable public invite destination")
	},
	MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second,
}

var blockedInviteNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2002::/16"),
}

func publicInviteAddress(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	// Accept IPv6 global unicast allocation only, excluding transition prefixes.
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, n := range blockedInviteNetworks {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

func configureInvite(config *inviteConfig, fields map[string]string, mode string, end time.Time) string {
	config.Link, config.Code, config.Captain, config.Provider, config.Until = "", "", "", nil, time.Time{}
	config.DiscordManaged = true

	value := fields["value"]
	address := fields["site"]
	if mode == "link" {
		address = value
	}
	website, err := url.Parse(address)
	if err != nil || website.Scheme != "https" || website.User != nil || !publicInviteHostname(website.Hostname()) || website.Port() != "" && website.Port() != "443" {
		return "Enter an HTTPS address on a public competition website."
	}
	config.Site = "https://" + website.Host
	switch mode {
	case "link":
		if !validTeamLink(config.Site, value) || website.EscapedPath() == "" && website.RawQuery == "" {
			return "Enter the full team invite link."
		}
		config.Link = value
	case "code":
		if !teamCode.MatchString(value) {
			return "Enter a valid team invitation code."
		}
		config.Code = value
	case "api":
		endpoint, result := strings.Fields(fields["endpoint"]), strings.Fields(fields["result"])
		if len(endpoint) != 2 || len(result) != 3 || strings.ContainsAny(value, " \r\n\t") {
			return "Enter a method and path, followed by a response format, JSON field and expiry field or lifetime."
		}
		provider := inviteProvider{Method: strings.ToUpper(endpoint[0]), Path: endpoint[1], Token: value, Format: result[0], Field: result[1]}
		if minutes, err := strconv.Atoi(result[2]); err == nil {
			provider.Minutes = minutes
		} else {
			provider.Expiry = result[2]
		}
		if !provider.valid() {
			return "The invite API settings are invalid. Check the endpoint and response fields."
		}
		config.Provider = &provider
	case "ctfd":
		if value == "" || len(value) > 512 || strings.ContainsAny(value, " \r\n\t") {
			return "Enter a valid captain API token."
		}
		config.Captain = value
	}
	if mode == "link" || mode == "code" {
		config.Until = end
		if expires := fields["expires"]; expires != "" {
			deadline, err := time.ParseInLocation("2006-01-02 15:04", expires, appLocation())
			if err != nil || !deadline.After(time.Now()) {
				return "Enter a future expiry in YYYY-MM-DD HH:MM format."
			}
			if deadline.Before(config.Until) {
				config.Until = deadline
			}
		}
	}
	return ""
}
