package ctf

import (
	"blue/database"
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPersonalCalendar(t *testing.T) {
	start := time.Date(2026, 12, 31, 23, 30, 0, 0, time.FixedZone("IST", 19800))
	events := []database.PersonalEvent{
		{ID: 11, Title: "A,B;C\r\n" + strings.Repeat("🎉", 40), Start: start, End: start.Add(48 * time.Hour)},
		{ID: 22, Title: "Second", Start: start, End: start.Add(time.Hour)},
	}
	data := makeCalendar(events, "123", start)
	for _, line := range strings.Split(string(data), "\r\n") {
		if !utf8.ValidString(line) || len(line) > 75 {
			t.Fatalf("invalid folded line: %s", line)
		}
	}
	for _, want := range []string{"DTSTART:20261231T180000Z", "DTEND:20270102T180000Z", "UID:123-22@blue.invalid", `SUMMARY:A\,B\;C `, "END:VCALENDAR\r\n"} {
		if !strings.Contains(string(data), want) {
			t.Fatal(want)
		}
	}
	payload, kind, err := calendarPayload(discordText("Calendar"), data)
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(kind)
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(payload, params["boundary"])
	if p, err := reader.NextPart(); err != nil || p.FormName() != "payload_json" {
		t.Fatal("missing JSON")
	}
	f, err := reader.NextPart()
	if err != nil || f.FormName() != "files[0]" || f.FileName() != "blue.ics" {
		t.Fatal("missing calendar attachment")
	}
	received, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(received, data) {
		t.Fatal("calendar changed during upload")
	}
}
