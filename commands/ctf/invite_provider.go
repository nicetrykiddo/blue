package ctf

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// A provider is explicitly bound to one operator-approved origin. Public
// page content can never select an authenticated endpoint or change its host.
type inviteProvider struct {
	Path    string `json:"path"`
	Method  string `json:"method"`
	Token   string `json:"bearer_token"`
	Field   string `json:"field"`
	Format  string `json:"format"`
	Expiry  string `json:"expiry_field"`
	Minutes int    `json:"ttl_minutes"`
}

var teamCode = regexp.MustCompile("^[A-Za-z0-9._:+/=-]{1,256}$")
var jsonField = regexp.MustCompile(`^[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)*$`)

func (p inviteProvider) valid() bool {
	u, err := url.ParseRequestURI(p.Path)
	if err != nil || !strings.HasPrefix(p.Path, "/") || strings.HasPrefix(p.Path, "//") || u.IsAbs() || u.RawQuery != "" || strings.ContainsAny(p.Path, "#\\") {
		return false
	}
	if p.Method != "GET" && p.Method != "POST" || p.Format != "url" && p.Format != "code" || !jsonField.MatchString(p.Field) {
		return false
	}
	if p.Expiry != "" {
		return p.Minutes == 0 && jsonField.MatchString(p.Expiry)
	}
	return p.Minutes >= 10 && p.Minutes <= 525600
}
func providerValue(v any, path string) string {
	for _, k := range strings.Split(path, ".") {
		obj, _ := v.(map[string]any)
		v = obj[k]
	}
	s, _ := v.(string)
	return s
}
func (p inviteProvider) renew(ctx context.Context, client *http.Client, site string, now time.Time, out inviteResult) inviteResult {
	if !p.valid() {
		return out
	}
	var body io.Reader
	if p.Method == "POST" {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, p.Method, site+p.Path, body)
	if err != nil {
		return out
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.Token != "" {
		req.Header.Set("Authorization", "Bearer "+p.Token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	var obj map[string]any
	if resp.StatusCode != 200 && resp.StatusCode != 201 || json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&obj) != nil || obj["success"] == false {
		return out
	}
	value := providerValue(obj, p.Field)
	if value == "" || p.Token != "" && strings.Contains(value, p.Token) {
		return out
	}
	until := now.Add(time.Duration(p.Minutes) * time.Minute)
	if p.Expiry != "" {
		until, err = time.Parse(time.RFC3339, providerValue(obj, p.Expiry))
		if err != nil {
			return out
		}
	}
	if until.Sub(now) < time.Minute {
		return out
	}
	if p.Format == "code" {
		if !teamCode.MatchString(value) {
			return out
		}
		out.code = value
	} else {
		if !validTeamLink(site, value) {
			return out
		}
		out.link = value
	}
	out.status = ""
	out.expires = until
	margin := until.Sub(now) / 10
	if margin > time.Hour {
		margin = time.Hour
	}
	out.retry = until.Add(-margin)
	return out
}

func validTeamLink(site, link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.User == nil && u.Scheme == "https" && "https://"+u.Host == site && len(link) <= 512 && !strings.ContainsAny(link, " \\")
}

type platformGuide struct {
	name         string
	markers      []string
	instructions string
}

var platformGuides = []platformGuide{
	{"CTFd", []string{"powered by ctfd", "ctfd.init(", "https://ctfd.io"}, "CTFd detected. The captain hasn't connected team invites yet."},
	{"rCTF", []string{"powered by rctf", "rctf.osec.io", "github.com/redpwn/rctf", "window.rctf"}, "rCTF uses a shared team login. Ask the captain for access."},
	{"GZCTF", []string{"powered by gzctf", "github.com/gztimewalker/gzctf", "gzctf.gzti.me"}, "GZCTF detected. Check the Teams page or ask the captain for the event's registration instructions."},
	{"Hack The Box", []string{"powered by hack the box", "<title>htb ctf", "<title>hack the box ctf"}, "For standard HTB CTFs, sign in, find the team in My Teams and request to join. The captain approves requests."},
	{"AppSecFlag", []string{"powered by appsecflag", "<title>appsecflag"}, "Sign in to AppSecFlag and use the CTF code and Team Invite Code supplied by the organizer."},
	{"picoCTF", []string{"<title>picoctf", "powered by picoctf"}, "picoCTF detected. Check the competition's team registration page or ask the captain for instructions."},
	{"MetaCTF", []string{"<title>metactf", "powered by metactf"}, "MetaCTF detected. Ask the captain for your event's team invitation."},
}

func invitePlatform(page string) string {
	s := strings.ToLower(page)
	name := "unknown"
	for _, g := range platformGuides {
		for _, marker := range g.markers {
			if strings.Contains(s, marker) {
				if name != "unknown" {
					return "unknown"
				}
				name = g.name
				break
			}
		}
	}
	return name
}
func platformInstructions(name string) string {
	for _, g := range platformGuides {
		if g.name == name {
			return g.instructions
		}
	}
	return "No automatic invites configured for this site. Ask the captain for a team invite."
}
func hostedPlatform(site string) string {
	switch site {
	case "https://ctf.hackthebox.com":
		return "Hack The Box"
	case "https://play.picoctf.org", "https://picoctf.org":
		return "picoCTF"
	case "https://metactf.com", "https://compete.metactf.com":
		return "MetaCTF"
	}
	return ""
}
