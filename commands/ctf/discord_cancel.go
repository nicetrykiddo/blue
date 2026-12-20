package ctf

import (
	"blue/database"
	"errors"
	"log"
	"net/http"
	"strconv"
)

var errDiscordSignupCancelled = errors.New("Discord CTF signup reset")

const signupResetMessage = "The signup is being reset or has just been cleared. Try again from the event card."

type discordGuildInfo struct {
	OwnerID string `json:"owner_id"`
	Name    string `json:"name"`
}

func (d *discordService) guildInfo() (discordGuildInfo, error) {
	var guild discordGuildInfo
	if err := d.requestJSON(http.MethodGet, "/guilds/"+d.guild, nil, true, &guild); err != nil {
		return discordGuildInfo{}, err
	}
	_, err := discordRosterID(guild.OwnerID)
	return guild, err
}

func (d *discordService) isOwner(i discordInteraction) bool {
	return d.owner != "" && i.GuildID == d.guild && i.Member.User.ID == d.owner
}

func discordSignupOpen(tx *database.DiscordEvent) error {
	cancelled, err := tx.Cancelled()
	if cancelled {
		return errDiscordSignupCancelled
	}
	return err
}

func (d *discordService) cancelPrompt(id int) map[string]any {
	event, err := db.GetDiscordCTFEvent(id)
	if err != nil {
		return discordText("CTF not found.")
	}
	out := discordText("**Cancel signups for " + discordLimit(discordInline(event.Title), 160) + "?**\nThis clears the roster, invite configuration and reminders and permanently deletes the signup thread, its messages, and the event role. Anyone can join again from the calendar.")
	out["components"] = []map[string]any{discordRow(
		discordButton("Confirm cancellation", "ctf_cancel_confirm:"+strconv.Itoa(id), 4, false),
		discordButton("Keep signup", "ctf_cancel_keep", 2, false),
	)}
	return out
}

func (d *discordService) confirmCancel(i discordInteraction, id int) map[string]any {
	result := func(message string) map[string]any {
		out := discordText(message)
		out["components"] = []any{}
		return out
	}
	// Check live ownership again before deleting Discord resources.
	guild, err := d.guildInfo()
	if err != nil {
		return result("Could not verify server ownership. Open the cancel action and try again.")
	}
	if guild.OwnerID != i.Member.User.ID {
		return result("Only the server owner can cancel a signup.")
	}
	err = db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
		return tx.CancelSignup()
	})
	if err != nil {
		log.Printf("Discord could not cancel signup %d: %v", id, err)
		return result("Could not cancel the signup. Please retry.")
	}
	if err := d.cleanupCancelledSignup(id); err != nil {
		log.Printf("Discord cleanup for cancelled signup %d: %v", id, err)
		return result("Roster cleared. Blue will retry deleting the thread and role. Join will be available as soon as cleanup finishes.")
	}
	return result("The signup was reset. Use **Join and get reminders** on the event card to sign up again.")
}

func (d *discordService) cleanupCancelledSignup(id int) error {
	return db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error { return d.cleanupCancelledSignupTx(tx, id) })
}

func (d *discordService) cleanupCancelledSignupTx(tx *database.DiscordEvent, id int) error {
	cancelled, err := tx.Cancelled()
	if err != nil || !cancelled {
		return err
	}
	if err := d.invites.clear(id); err != nil {
		return err
	}
	post, err := tx.Post()
	if err != nil {
		return err
	}
	if post.ThreadID != "" {
		if err := d.removeCancelledThread(post); err != nil {
			return err
		}
		if err := tx.ClearPost(); err != nil {
			return err
		}
	}
	roleID, err := tx.Role()
	if err != nil {
		return err
	}
	if roleID != "" {
		err = d.checkEventRole(roleID)
		if err == nil {
			err = d.deleteEventRole(roleID)
		}
		if err != nil && !isDiscordNotFound(err, discordUnknownRole) {
			return err
		}
		if err := tx.ClearRole(); err != nil {
			return err
		}
	}
	return tx.FinishSignupReset(d.channel)
}

func (d *discordService) removeCancelledThread(post database.DiscordCTFPost) error {
	if !d.validPost(post) {
		return errors.New("invalid signup post")
	}
	path := "/channels/" + post.ThreadID
	var thread discordThread
	err := d.requestJSON(http.MethodGet, path, nil, true, &thread)
	if isDiscordNotFound(err, discordUnknownChannel) {
		return nil
	}
	if err != nil {
		return err
	}
	if thread.ID != post.ThreadID || thread.ParentID != d.forum || thread.OwnerID != d.app || thread.Type != 11 {
		return errors.New("refused to delete a thread that Blue did not create in the signup forum")
	}
	err = d.request(http.MethodDelete, path, nil, true)
	if isDiscordNotFound(err, discordUnknownChannel) {
		return nil
	}
	return err
}

func (d *discordService) retryCancelledSignups() {
	ids, err := db.ListDiscordCTFCleanup(d.ctx, d.guild)
	if err != nil {
		log.Printf("Discord cancelled signup lookup: %v", err)
		return
	}
	for _, id := range ids {
		if err := d.cleanupCancelledSignup(id); err != nil {
			log.Printf("Discord cleanup for cancelled signup %d: %v", id, err)
		}
	}
}
