package ctf

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/bwmarrin/discordgo"
)

func (d *discordService) startGateway() error {
	session, err := discordgo.New("Bot " + d.token)
	if err != nil {
		return errors.New("could not create Discord Gateway session")
	}
	session.Client.Timeout = 12 * time.Second
	session.StateEnabled = false
	session.Identify.Intents = discordgo.IntentsGuilds
	session.AddHandler(func(_ *discordgo.Session, event *discordgo.Event) {
		if event.Type == "INTERACTION_CREATE" {
			d.gatewayInteraction(event.RawData)
		}
	})
	go func() {
		for d.ctx.Err() == nil {
			if err := session.Open(); err == nil {
				log.Println("Discord Gateway connected")
				<-d.ctx.Done()
				_ = session.Close()
				return
			}
			log.Println("Discord Gateway connection failed; retrying")
			select {
			case <-d.ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
		}
	}()
	return nil
}

func (d *discordService) gatewayInteraction(body []byte) {
	var i discordInteraction
	if json.Unmarshal(body, &i) != nil || !validInteractionToken(i.Token) {
		return
	}
	if _, err := discordRosterID(i.ID); err != nil {
		return
	}
	typ, data := d.initialReply(i)
	if typ == 0 {
		return
	}
	if err := d.request(http.MethodPost, "/interactions/"+i.ID+"/"+i.Token+"/callback",
		discordCallback(typ, data), false); err != nil {
		log.Printf("Discord Gateway acknowledgement: %v", err)
		return
	}
	if typ == 5 || typ == 6 {
		d.finishInteraction(i)
	}
}
