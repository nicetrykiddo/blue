package ctf

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func TestDiscordSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil { t.Fatal(err) }
	now := time.Now()
	body := []byte("{\"type\":1}")
	ts := strconv.FormatInt(now.Unix(), 10)
	sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
	if !verifyDiscord(pub, ts, sig, body, now) { t.Fatal("valid signature rejected") }
	if verifyDiscord(pub, ts, sig, []byte("{}"), now) { t.Fatal("tampered body accepted") }
	if verifyDiscord(pub, ts, sig, body, now.Add(6*time.Minute)) { t.Fatal("stale signature accepted") }
}

func TestDiscordRosterID(t *testing.T) {
	id, err := discordRosterID("123456789012345678")
	if err != nil || id != -123456789012345678 { t.Fatalf("unexpected ID %d: %v", id, err) }
	for _, s := range []string{"", "0", "-1", "0123", "x", "9223372036854775808"} {
		if _, err := discordRosterID(s); err == nil { t.Fatalf("accepted %q", s) }
	}
}
