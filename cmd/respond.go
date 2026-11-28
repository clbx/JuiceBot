package cmd

import (
	"log"

	"github.com/bwmarrin/discordgo"
)

// respond replies to a slash command with plain text. Mentions are explicitly
// whitelisted to nothing — a zero-value MessageAllowedMentions allows none — so
// player names echoed out of the game or the DB can never ping anyone.
func respond(s *discordgo.Session, i *discordgo.InteractionCreate, content string) {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         content,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	})
	if err != nil {
		log.Printf("failed to respond to %s interaction: %v", i.ApplicationCommandData().Name, err)
	}
}

// deferResponse acknowledges an interaction within Discord's three second
// window so the real reply can take as long as it needs, posting a "thinking"
// placeholder that editResponse later replaces. The error is returned so a
// caller holding an unusable token can give up instead of doing work that
// nobody will ever see.
func deferResponse(s *discordgo.Session, i *discordgo.InteractionCreate) error {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	})
	if err != nil {
		log.Printf("failed to defer %s interaction: %v", i.ApplicationCommandData().Name, err)
	}
	return err
}

// editResponse replaces a deferred interaction's placeholder with the final
// text. Mentions are whitelisted to nothing exactly as in respond, so names
// echoed out of Steam or the DB can never ping anyone. Every path out of a
// deferred handler has to reach this, error paths included — otherwise the
// placeholder is left sitting there as "thinking" forever.
func editResponse(s *discordgo.Session, i *discordgo.InteractionCreate, content string) {
	// WebhookEdit.Content is a *string, so it needs an addressable local.
	_, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Content:         &content,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		log.Printf("failed to edit %s interaction response: %v", i.ApplicationCommandData().Name, err)
	}
}
