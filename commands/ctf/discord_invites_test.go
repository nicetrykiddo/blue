package ctf

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCaptainInviteLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	c := inviteConfig{Site: "https://example.org", Captain: "sample-value"}
	key := sha256.Sum256([]byte("first"))
	page := "Powered by CTFd"
	posts := 0
	status := 200
	m := teamInvites{transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "example.org" || r.URL.Scheme != "https" {
			t.Fatal("foreign destination")
		}
		res := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(page))}
		if r.Method == "GET" {
			if r.Header.Get("Authorization") != "" || r.URL.Path != "/" {
				t.Fatal("unexpected request during detection")
			}
			return res, nil
		}
		posts++
		if r.Method != "POST" || r.URL.Path != "/api/v1/teams/me/members" || r.Header.Get("Authorization") != "Token "+c.Captain {
			t.Fatal("incorrect captain request")
		}
		res.StatusCode = status
		res.Header.Set("Location", "https://example.net/")
		res.Body = io.NopCloser(strings.NewReader(`{"success":true,"data":{"code":"x+y"}}`))
		return res, nil
	})}
	resolve := func(at time.Time) inviteResult { return m.resolve(ctx, 1, c, key, at) }
	first := resolve(now)
	if first.link != "https://example.org/teams/invite?code=x%2By" || resolve(now.Add(time.Hour)).link != first.link || posts != 1 {
		t.Fatal("bad initial invite or cache")
	}
	status = 307
	if resolve(now.Add(23*time.Hour)).link != first.link || posts != 2 {
		t.Fatal("lost valid fallback")
	}
	if resolve(now.Add(24*time.Hour)).link != "" || posts != 3 {
		t.Fatal("reused expired link")
	}
	status = 200
	if resolve(now.Add(25*time.Hour)).link == "" || posts != 4 {
		t.Fatal("did not retry")
	}
	for _, p := range []string{"Powered by rCTF", "Powered by CTFd and powered by rCTF", "registration not open"} {
		page = p
		key = sha256.Sum256([]byte(p))
		if resolve(now).link != "" || posts != 4 {
			t.Fatal("wrong platform received captain request")
		}
	}
}
func TestInviteFile(t *testing.T) {
	m := teamInvites{dir: t.TempDir()}
	write := func(body string) {
		if err := os.WriteFile(m.path(5), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{`{"site":"http://example.org"}`, `{"site":"https://example.org","invite_url":"https://example.net/other","expires_at":"2030-01-01T00:00:00Z"}`, `{"site":"https://example.org/path"}`, `{"site":"https://example.org","invite_url":"https://example.org/path"}`} {
		write(value)
		if _, _, err := m.read(5); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
	write(`{"site":"https://example.org","invite_url":"https://example.org/join","expires_at":"2030-01-01T00:00:00Z","roles":["508"]}`)
	c, k, err := m.read(5)
	if err != nil {
		t.Fatal(err)
	}
	var i discordInteraction
	if c.allows(i) {
		t.Fatal("allowed unknown player")
	}
	i.Member.Roles = []string{"508"}
	if !c.allows(i) {
		t.Fatal("role denied")
	}
	if m.resolve(context.Background(), 5, c, k, c.Until.Add(-time.Minute)).link == "" || m.resolve(context.Background(), 5, c, k, c.Until).link != "" {
		t.Fatal("manual expiry failed")
	}
	if err := os.Chmod(m.path(5), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.read(5); err == nil {
		t.Fatal("public file accepted")
	}
	if err := m.clear(5); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.cache.Load(5); ok {
		t.Fatal("cache survives reset")
	}
}

func TestInviteProviders(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := inviteProvider{Path: "/teams/42/invite", Method: "POST", Field: "data.url", Expiry: "data.expires", Format: "url", Token: "example-value"}
	c := inviteConfig{Site: "https://example.org", Provider: &p}
	payload := `{"data":{"url":"https://example.org/i/123","expires":"2026-01-01T13:00:00Z"}}`
	calls := 0
	m := teamInvites{transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != c.Site+p.Path || r.Method != p.Method || r.Header.Get("Authorization") != "Bearer example-value" {
			t.Fatal("unexpected provider request")
		}
		return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})}
	get := func(id int, at time.Time) inviteResult {
		return m.resolve(context.Background(), id, c, sha256.Sum256([]byte("key")), at)
	}
	if get(1, now).link == "" || get(1, now.Add(53*time.Minute)).link == "" || calls != 1 {
		t.Fatal("invite was not cached")
	}
	payload = `{"data":{"url":"https://example.org/i/new","expires":"2026-01-01T13:54:00Z"}}`
	if get(1, now.Add(54*time.Minute)).link != "https://example.org/i/new" || calls != 2 {
		t.Fatal("did not renew")
	}
	for j, v := range []string{"https://example.org.evil.org/join", "https://example.org@example.net/", "https://example.org/example-value", "http://example.org/invite"} {
		payload = `{"data":{"url":"` + v + `","expires":"2026-01-01T13:00:00Z"}}`
		if get(2+j, now).link != "" {
			t.Fatal("unsafe link")
		}
	}
	p.Method, p.Expiry, p.Minutes, p.Format, p.Field = "GET", "", 30, "code", "invite"
	payload = `{"invite":"ABC-987"}`
	if result := get(10, now); result.code != "ABC-987" || !result.expires.Equal(now.Add(30*time.Minute)) {
		t.Fatal("invalid code or lifetime")
	}
	payload = `{"invite":"@everyone"}`
	if get(10, now.Add(30*time.Minute)).code != "" {
		t.Fatal("invalid or expired code")
	}
	p.Path = "//example.com/elsewhere"
	if p.valid() {
		t.Fatal("invalid provider host")
	}
}
func TestPlatformGuides(t *testing.T) {
	for _, g := range platformGuides {
		for _, m := range g.markers {
			if invitePlatform(m) != g.name {
				t.Fatalf("incorrect guide for %s", g.name)
			}
		}
	}
	if hostedPlatform("https://ctf.hackthebox.com") != "Hack The Box" || hostedPlatform("https://ctf.hackthebox.com.example.org") != "" {
		t.Fatal("unexpected host match")
	}
}
