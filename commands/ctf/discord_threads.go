package ctf

import (
	"blue/database"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	discordUnknownChannel      = 10003
	discordUnknownMessage      = 10008
	discordUnknownThreadMember = 10033
	discordArchivedThread      = 50083
)

type discordThread struct {
	ID          string    `json:"id"`
	ParentID    string    `json:"parent_id"`
	OwnerID     string    `json:"owner_id"`
	Type        int       `json:"type"`
	MemberCount *int      `json:"member_count"`
	Member      *struct{} `json:"member"`
	Message     struct {
		ID string `json:"id"`
	} `json:"message"`
	Metadata struct {
		Archived bool `json:"archived"`
		Locked   bool `json:"locked"`
	} `json:"thread_metadata"`
}

func (thread discordThread) emptyExceptBot() bool {
	return thread.MemberCount != nil && (*thread.MemberCount == 0 || (*thread.MemberCount == 1 && thread.Member != nil))
}

func (d *discordService) updateActiveThread(threadID string, method, path string, body any, reopen bool) error {
	err := d.request(method, path, body, true)
	var apiErr *discordAPIError
	if !reopen || !errors.As(err, &apiErr) || apiErr.Code != discordArchivedThread {
		return err
	}
	var thread discordThread
	if err := d.requestJSON(http.MethodGet, "/channels/"+threadID, nil, true, &thread); err != nil {
		return err
	}
	if thread.Metadata.Locked {
		return errors.New("thread is locked by staff")
	}
	if err := d.request(http.MethodPatch, "/channels/"+threadID, map[string]any{"archived": false}, true); err != nil {
		return err
	}
	return d.request(method, path, body, true)
}

func (d *discordService) setThreadMember(threadID, userID string, join, active bool) error {
	if _, err := discordRosterID(threadID); err != nil {
		return err
	}
	method := http.MethodDelete
	if join {
		method = http.MethodPut
	}
	path := "/channels/" + threadID + "/thread-members/" + userID
	err := d.updateActiveThread(threadID, method, path, nil, active)
	var apiErr *discordAPIError
	if !join && (isDiscordNotFound(err, discordUnknownThreadMember) || isDiscordNotFound(err, discordUnknownMember) ||
		isDiscordNotFound(err, discordUnknownChannel) || (!active && errors.As(err, &apiErr) && apiErr.Code == discordArchivedThread)) {
		return nil
	}
	return err
}

func (d *discordService) validPost(post database.DiscordCTFPost) bool {
	_, threadErr := discordRosterID(post.ThreadID)
	_, messageErr := discordRosterID(post.MessageID)
	return threadErr == nil && messageErr == nil
}

func discordSignupCard(event database.CTFEvent, now time.Time) map[string]any {
	content := "**Team signup** · Join to get a spot, follow this thread, and receive event reminders."
	if !event.FinishTime.After(now) {
		content = "**Event finished**"
	}
	return discordEventCard(content, event, now)
}

func (d *discordService) editSignup(post database.DiscordCTFPost, event database.CTFEvent) error {
	if !d.validPost(post) {
		return errors.New("invalid Discord CTF post")
	}
	now := time.Now()
	return d.updateActiveThread(post.ThreadID, http.MethodPatch, "/channels/"+post.ThreadID+"/messages/"+post.MessageID,
		discordSignupCard(event, now), event.FinishTime.After(now))
}

func (d *discordService) ensureSignup(id int, expectedRoleID string) (database.DiscordCTFPost, error) {
	var post database.DiscordCTFPost
	err := db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		if err := requireEventRole(tx, expectedRoleID); err != nil {
			return err
		}
		expired, err := tx.Expired(time.Now())
		if err != nil {
			return err
		}
		if expired {
			return errDiscordEventEnded
		}
		event, err := tx.Details()
		if err != nil {
			return err
		}
		post, err = tx.Post()
		if err != nil {
			return err
		}
		if post.ThreadID != "" {
			err = d.editSignup(post, *event)
			if !isDiscordNotFound(err, discordUnknownChannel) {
				return err
			}
		}
		var thread discordThread
		name := discordLimit(fmt.Sprintf("CTF %d · %s", id, strings.Join(strings.Fields(discordPlain(event.Title)), " ")), 100)
		body := map[string]any{"name": name, "message": discordSignupCard(*event, time.Now())}
		if d.forumTag != "" {
			body["applied_tags"] = []string{d.forumTag}
		}
		if err := d.requestJSON(http.MethodPost, "/channels/"+d.forum+"/threads", body, true, &thread); err != nil {
			return err
		}
		post = database.DiscordCTFPost{ThreadID: thread.ID, MessageID: thread.Message.ID}
		if !d.validPost(post) || thread.ParentID != d.forum || thread.OwnerID != d.app || thread.Type != 11 {
			return errors.New("unexpected Discord forum post response")
		}
		if err := tx.SavePost(post); err != nil {
			// The post is ours and has not been published by Blue as a usable signup.
			if deleteErr := d.request(http.MethodDelete, "/channels/"+post.ThreadID, nil, true); deleteErr != nil {
				log.Printf("Discord could not clean up incomplete signup %s: %v", post.ThreadID, deleteErr)
			}
			return err
		}
		return nil
	})
	if err != nil {
		return database.DiscordCTFPost{}, err
	}

	// Commit the post ID before backfilling so a retried announcement reuses the post.
	err = db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		current, err := tx.Post()
		if err != nil {
			return err
		}
		if current != post {
			return errDiscordSignupCancelled
		}
		people, err := tx.Participants()
		if err != nil {
			return err
		}
		for _, person := range people {
			err := d.setThreadMember(post.ThreadID, strconv.FormatInt(person.UserID, 10), true, true)
			if err != nil && !isDiscordNotFound(err, discordUnknownMember) {
				return err
			}
		}
		return nil
	})
	return post, err
}

func (d *discordService) syncSignup(id int) error {
	return db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		post, err := tx.Post()
		if err != nil || post.ThreadID == "" {
			return err
		}
		event, err := tx.Details()
		if err != nil {
			return err
		}
		return d.editSignup(post, *event)
	})
}

func requireEventRole(tx *database.DiscordEvent, expectedRoleID string) error {
	roleID, err := tx.Role()
	if err != nil {
		return err
	}
	if roleID != expectedRoleID {
		return errDiscordSignupCancelled
	}
	return nil
}

func (d *discordService) postEventMessage(id int, expectedRoleID string, message map[string]any) (string, error) {
	channel := d.channel
	err := db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		if err := requireEventRole(tx, expectedRoleID); err != nil {
			return err
		}
		var err error
		channel, err = d.postEventMessageTx(tx, message)
		return err
	})
	return channel, err
}

func (d *discordService) postEventMessageTx(tx *database.DiscordEvent, message map[string]any) (string, error) {
	post, err := tx.Post()
	if err != nil {
		return "", err
	}
	if post.ThreadID == "" {
		return d.channel, d.request(http.MethodPost, "/channels/"+d.channel+"/messages", message, true)
	}
	if !d.validPost(post) {
		return "", errors.New("invalid Discord event thread")
	}
	channel := post.ThreadID
	return channel, d.updateActiveThread(channel, http.MethodPost, "/channels/"+channel+"/messages", message, true)
}

func (d *discordService) pruneEmptySignups(now time.Time) {
	ids, err := db.ListPrunableDiscordCTFPosts(d.ctx, d.guild, now)
	if err != nil {
		log.Printf("Discord empty signup lookup: %v", err)
		return
	}
	for _, id := range ids {
		err := db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
			prunable, err := tx.Prunable(now)
			if err != nil || !prunable {
				return err
			}
			post, err := tx.Post()
			if err != nil || post.ThreadID == "" {
				return err
			}
			deleted, err := d.deleteEmptySignup(post)
			if err != nil || !deleted {
				return err
			}
			return tx.ClearPost()
		})
		if err != nil {
			log.Printf("Discord empty signup %d: %v", id, err)
		}
	}
}

func (d *discordService) deleteEmptySignup(post database.DiscordCTFPost) (bool, error) {
	if !d.validPost(post) {
		return false, errors.New("invalid Discord CTF post")
	}
	path := "/channels/" + post.ThreadID
	var thread discordThread
	err := d.requestJSON(http.MethodGet, path, nil, true, &thread)
	if isDiscordNotFound(err, discordUnknownChannel) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if thread.ID != post.ThreadID || thread.ParentID != d.forum || thread.OwnerID != d.app ||
		thread.Type != 11 || !thread.emptyExceptBot() || thread.Metadata.Locked {
		return false, nil
	}
	hasReplies := func() (bool, error) {
		const pageSize = 25
		sawStarter := false
		query := path + "/messages?limit=" + strconv.Itoa(pageSize)
		for {
			var messages []struct {
				ID   string `json:"id"`
				Type int    `json:"type"`
			}
			if err := d.requestJSON(http.MethodGet, query, nil, true, &messages); err != nil {
				return false, err
			}
			for _, message := range messages {
				if message.ID == post.MessageID {
					sawStarter = true
				} else if message.Type != 1 && message.Type != 2 {
					// Discord inserts recipient-add and recipient-remove notices for thread membership changes.
					return true, nil
				}
			}
			if len(messages) < pageSize {
				// An empty history can also mean Blue does not have access to read it.
				return !sawStarter, nil
			}
			before := messages[len(messages)-1].ID
			if _, err := discordRosterID(before); err != nil {
				return true, err
			}
			next := path + "/messages?limit=" + strconv.Itoa(pageSize) + "&before=" + before
			if next == query {
				return true, errors.New("Discord returned the same thread history page")
			}
			query = next
		}
	}
	if replies, err := hasReplies(); err != nil || replies {
		return false, err
	}
	// Freeze ordinary joins and replies, then check again before deleting.
	if err := d.request(http.MethodPatch, path, map[string]any{"archived": true, "locked": true}, true); err != nil {
		return false, err
	}
	deleted := false
	defer func() {
		if !deleted {
			if err := d.request(http.MethodPatch, path, map[string]any{"archived": thread.Metadata.Archived, "locked": false}, true); err != nil {
				log.Printf("Discord could not restore signup thread %s after checking it: %v", post.ThreadID, err)
			}
		}
	}()
	var frozen discordThread
	if err := d.requestJSON(http.MethodGet, path, nil, true, &frozen); err != nil {
		return false, err
	}
	if !frozen.Metadata.Locked || !frozen.Metadata.Archived || !frozen.emptyExceptBot() {
		return false, nil
	}
	if replies, err := hasReplies(); err != nil || replies {
		return false, err
	}
	err = d.request(http.MethodDelete, path, nil, true)
	deleted = err == nil || isDiscordNotFound(err, discordUnknownChannel)
	if deleted {
		err = nil
	}
	return deleted, err
}
