package ctf

import (
	"blue/database"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ctftimeEvent struct {
	ID           int    `json:"id"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	URL          string `json:"url"`
	CTFTimeURL   string `json:"ctftime_url"`
	Format       string `json:"format"`
	Prizes       string `json:"prizes"`
	Restrictions string `json:"restrictions"`
	Location     string `json:"location"`
	Logo         string `json:"logo"`
	Onsite       bool   `json:"onsite"`
	Participants int    `json:"participants"`
	Start        string `json:"start"`
	Finish       string `json:"finish"`
}

type ctfRefreshFailure struct {
	at  time.Time
	err error
}

var ctfSync = struct {
	sync.Mutex
	last   map[string]time.Time
	failed map[string]ctfRefreshFailure
}{last: make(map[string]time.Time), failed: make(map[string]ctfRefreshFailure)}

func refreshUpcomingEvents(now time.Time, days int, limit int) ([]database.CTFEvent, error) {
	return refreshEvents(now.Add(-2*time.Hour), now.AddDate(0, 0, days), limit)
}

func refreshEventsIfStale(key string, start, finish time.Time, limit int) ([]database.CTFEvent, error) {
	return refreshEventsWithAge(key, start, finish, limit, 15*time.Minute)
}

func refreshEventsWithAge(key string, start, finish time.Time, limit int, maxAge time.Duration) ([]database.CTFEvent, error) {
	ctfSync.Lock()
	defer ctfSync.Unlock()
	if failure := ctfSync.failed[key]; time.Since(failure.at) < time.Minute {
		return nil, failure.err
	}
	if time.Since(ctfSync.last[key]) < maxAge {
		return nil, nil
	}
	events, err := refreshEvents(start, finish, limit)
	if err == nil {
		ctfSync.last[key] = time.Now()
		delete(ctfSync.failed, key)
	} else {
		ctfSync.failed[key] = ctfRefreshFailure{at: time.Now(), err: err}
	}
	return events, err
}

func refreshUpcomingEventsIfStale(now time.Time, days, limit int) ([]database.CTFEvent, error) {
	return refreshEventsIfStale("upcoming", now.Add(-2*time.Hour), now.AddDate(0, 0, days), limit)
}

func refreshEvents(start, finish time.Time, limit int) ([]database.CTFEvent, error) {
	if db == nil {
		return nil, fmt.Errorf("ctf storage is not initialized")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	events, err := fetchCTFTimeEvents(ctx, start.UTC(), finish.UTC(), limit)
	if err != nil {
		return nil, err
	}

	saved := make([]database.CTFEvent, 0, len(events))
	for i := range events {
		event, err := db.UpsertCTFEvent(&events[i])
		if err != nil {
			log.Printf("Error saving CTFtime event %s: %v", events[i].Title, err)
			continue
		}
		saved = append(saved, *event)
	}

	return saved, nil
}

func fetchCTFTimeEvents(ctx context.Context, start, finish time.Time, limit int) ([]database.CTFEvent, error) {
	values := url.Values{}
	values.Set("limit", strconv.Itoa(limit))
	values.Set("start", strconv.FormatInt(start.Unix(), 10))
	values.Set("finish", strconv.FormatInt(finish.Unix(), 10))

	var remote []ctftimeEvent
	if err := readCTFTime(ctx, ctftimeEventsURL+"?"+values.Encode(), &remote); err != nil {
		return nil, err
	}
	events := make([]database.CTFEvent, 0, len(remote))
	for _, item := range remote {
		if item.Onsite {
			continue
		}
		event, err := item.event()
		if err != nil {
			log.Printf("Skipping CTFtime event %q: %v", item.Title, err)
			continue
		}
		events = append(events, event)
	}
	return events, nil
}

func readCTFTime(ctx context.Context, endpoint string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "OtterCopper/1.0")
	request.Header.Set("Accept", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("ctftime returned HTTP %d", response.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(out)
}

func (item ctftimeEvent) event() (database.CTFEvent, error) {
	startTime, startErr := time.Parse(time.RFC3339, item.Start)
	finishTime, finishErr := time.Parse(time.RFC3339, item.Finish)
	if item.ID <= 0 || startErr != nil || finishErr != nil || !finishTime.After(startTime) || strings.TrimSpace(item.Title) == "" {
		return database.CTFEvent{}, fmt.Errorf("invalid event details")
	}
	return database.CTFEvent{
		CTFTimeID:           sql.NullInt64{Int64: int64(item.ID), Valid: true},
		Source:              "ctftime",
		Title:               strings.TrimSpace(item.Title),
		Description:         strings.TrimSpace(item.Description),
		URL:                 strings.TrimSpace(item.URL),
		CTFTimeURL:          strings.TrimSpace(item.CTFTimeURL),
		Format:              strings.TrimSpace(item.Format),
		Prizes:              strings.TrimSpace(item.Prizes),
		Restrictions:        strings.TrimSpace(item.Restrictions),
		Location:            strings.TrimSpace(item.Location),
		Logo:                strings.TrimSpace(item.Logo),
		Onsite:              item.Onsite,
		CTFTimeParticipants: item.Participants,
		StartTime:           startTime,
		FinishTime:          finishTime,
	}, nil
}

func refreshCTFTimeEvent(ctx context.Context, id int64) error {
	key := "event:" + strconv.FormatInt(id, 10)
	ctfSync.Lock()
	defer ctfSync.Unlock()
	if time.Since(ctfSync.last[key]) < time.Minute {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var remote ctftimeEvent
	if err := readCTFTime(ctx, ctftimeEventsURL+strconv.FormatInt(id, 10)+"/", &remote); err != nil {
		return err
	}
	event, err := remote.event()
	if err != nil {
		return err
	}
	if event.CTFTimeID.Int64 != id {
		return fmt.Errorf("CTFtime returned a different event")
	}
	if _, err := db.UpsertCTFEvent(&event); err != nil {
		return err
	}
	ctfSync.last[key] = time.Now()
	return nil
}
