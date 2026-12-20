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
	discordUnknownRole   = 10011
	discordUnknownMember = 10007
)

var errDiscordEventEnded = errors.New("Discord CTF has ended")

type discordRole struct {
	ID          string `json:"id"`
	Permissions string `json:"permissions"`
	Managed     bool   `json:"managed"`
	Mentionable bool   `json:"mentionable"`
}

func (d *discordService) rolePath(roleID string) string {
	return "/guilds/" + d.guild + "/roles/" + roleID
}

func (d *discordService) checkEventRole(roleID string) error {
	if _, err := discordRosterID(roleID); err != nil {
		return err
	}
	var role discordRole
	if err := d.requestJSON(http.MethodGet, d.rolePath(roleID), nil, true, &role); err != nil {
		return err
	}
	if role.ID != roleID || role.Permissions != "0" || role.Managed || role.Mentionable {
		return errors.New("event role is no longer a private, permission-free ping role")
	}
	return nil
}

func (d *discordService) setEventRole(roleID, userID string, join bool) error {
	if _, err := discordRosterID(roleID); err != nil {
		return err
	}
	method := http.MethodDelete
	if join {
		method = http.MethodPut
	}
	err := d.request(method, "/guilds/"+d.guild+"/members/"+userID+"/roles/"+roleID, nil, true)
	if !join && (isDiscordNotFound(err, discordUnknownRole) || isDiscordNotFound(err, discordUnknownMember)) {
		return nil
	}
	return err
}

func (d *discordService) deleteEventRole(roleID string) error {
	if _, err := discordRosterID(roleID); err != nil {
		return err
	}
	err := d.request(http.MethodDelete, d.rolePath(roleID), nil, true)
	if isDiscordNotFound(err, discordUnknownRole) {
		return nil
	}
	return err
}

func (d *discordService) ensureEventRole(event *database.CTFEvent, joiningUser int64) (string, error) {
	var roleID string
	err := db.WithDiscordEvent(d.ctx, d.guild, event.ID, func(tx *database.DiscordEvent) error {
		if err := discordSignupOpen(tx); err != nil {
			return err
		}
		if joiningUser != 0 {
			stillJoined, err := tx.HasParticipant(joiningUser)
			if err != nil {
				return err
			}
			if !stillJoined {
				return errDiscordSignupCancelled
			}
		}
		expired, err := tx.Expired(time.Now())
		if err != nil {
			return err
		}
		if expired {
			return errDiscordEventEnded
		}
		roleID, err = tx.Role()
		if err != nil {
			return err
		}
		if roleID != "" {
			err = d.checkEventRole(roleID)
			if !isDiscordNotFound(err, discordUnknownRole) {
				return err
			}
		}

		people, err := tx.Participants()
		if err != nil {
			return err
		}
		name := discordLimit(fmt.Sprintf("CTF %d · %s", event.ID, strings.Join(strings.Fields(event.Title), " ")), 48)
		body := map[string]any{"name": name, "permissions": "0", "mentionable": false, "hoist": false}
		var role discordRole
		if err := d.requestJSON(http.MethodPost, "/guilds/"+d.guild+"/roles", body, true, &role); err != nil {
			return err
		}
		if _, err := discordRosterID(role.ID); err != nil {
			return errors.New("Discord did not return a valid event role ID")
		}
		roleID = role.ID

		var setupErr error
		for _, person := range people {
			setupErr = d.setEventRole(roleID, strconv.FormatInt(person.UserID, 10), true)
			if isDiscordNotFound(setupErr, discordUnknownMember) {
				setupErr = nil
			}
			if setupErr != nil {
				break
			}
		}
		if setupErr == nil {
			setupErr = tx.SaveRole(roleID)
		}
		if setupErr != nil {
			if err := d.deleteEventRole(roleID); err != nil {
				log.Printf("Discord could not remove incomplete event role %s: %v", roleID, err)
			}
		}
		return setupErr
	})
	return roleID, err
}

func discordRolePing(roleID, message string) map[string]any {
	body := discordText("<@&" + roleID + "> " + message)
	body["allowed_mentions"] = map[string]any{"parse": []string{}, "roles": []string{roleID}}
	return body
}

func (d *discordService) eventCommand(command string, eventID int, text string) map[string]any {
	event, err := db.GetDiscordCTFEvent(eventID)
	if err != nil {
		return discordText("CTF not found.")
	}
	if !event.FinishTime.After(time.Now()) {
		return discordText("This CTF has ended.")
	}
	var message map[string]any
	var roleID string
	if command == "ctfannounce" {
		roleID, err = d.ensureEventRole(event, 0)
		if err != nil {
			if errors.Is(err, errDiscordSignupCancelled) {
				return discordText(signupResetMessage)
			}
			if errors.Is(err, errDiscordEventEnded) {
				return discordText("This CTF has ended.")
			}
			log.Printf("Discord signup setup for event %d: %v", eventID, err)
			return discordText("Could not set up the event role. Check Blue's Manage Roles permission and role order, then retry.")
		}
		if d.forum != "" {
			post, err := d.ensureSignup(eventID, roleID)
			if err != nil {
				if errors.Is(err, errDiscordSignupCancelled) {
					return discordText(signupResetMessage)
				}
				log.Printf("Discord signup thread for event %d: %v", eventID, err)
				return discordText("Could not finish the signup thread. Check Blue's permissions in the CTF forum and retry.")
			}
			return discordText("Posted the signup in <#" + post.ThreadID + ">.")
		}
		message = discordSignupCard(*event, time.Now())
	} else {
		text = strings.TrimSpace(text)
		if text == "" || len([]rune(text)) > 1000 {
			return discordText("Enter an update of 1 to 1,000 characters.")
		}
		roleID, err = db.GetDiscordEventRole(d.ctx, d.guild, eventID)
		if err != nil {
			return discordText("Could not load the event role.")
		}
		if roleID == "" {
			return discordText("Run /ctfannounce for this event first.")
		}
		if err := d.checkEventRole(roleID); err != nil {
			if isDiscordNotFound(err, discordUnknownRole) {
				return discordText("The event role is missing. Run /ctfannounce to recreate it.")
			}
			return discordText("Could not verify that the event role is safe to ping.")
		}
		message = discordRolePing(roleID, fmt.Sprintf("**%s**\n%s", discordLimit(event.Title, 200), text))
	}
	channel, err := d.postEventMessage(eventID, roleID, message)
	if errors.Is(err, errDiscordSignupCancelled) {
		return discordText(signupResetMessage)
	}
	if err != nil {
		log.Printf("Discord %s for event %d: %v", command, eventID, err)
		return discordText("Could not post in the CTF channel or thread.")
	}
	if command == "ctfannounce" {
		return discordText("Posted the signup in <#" + channel + ">.")
	}
	return discordText("Posted the event update in <#" + channel + ">.")
}

func (d *discordService) retireEventRoles(now time.Time) {
	ids, err := db.ListExpiredDiscordEventRoles(d.ctx, d.guild, now)
	if err != nil {
		log.Printf("Discord expired event roles: %v", err)
		return
	}
	for _, id := range ids {
		if err := db.WithDiscordEvent(d.ctx, d.guild, id, func(tx *database.DiscordEvent) error {
			expired, err := tx.Expired(now)
			if err != nil || !expired {
				return err
			}
			roleID, err := tx.Role()
			if err != nil || roleID == "" {
				return err
			}
			if err := d.deleteEventRole(roleID); err != nil {
				return err
			}
			return tx.ClearRole()
		}); err != nil {
			log.Printf("Discord could not retire event role for %d: %v", id, err)
		}
	}
}
