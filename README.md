# Telegram Bot

A simple Telegram bot built with Go using only the Telegram Bot API.

## Structure

- `main.go` - Entry point and webhook HTTP server
- `config/` - Configuration management
- `api/` - Telegram API wrapper
- `models/` - Data structures for Telegram types
- `handlers/` - Message and command handlers

## Setup

bruh


## Discord (optional)

Blue supports Discord CTF slash commands, Join/Leave buttons, a shared event
catalogue, separate participant storage, daily digests, and start reminders. Telegram remains
required and continues to use its existing webhook. No additional Go dependencies.

1. Create an application and bot at https://discord.com/developers/applications.
2. Invite the bot to your server using the bot and applications.commands scopes.
   Give it View Channel, Send Messages, and Embed Links in the CTF text channel.
3. Populate DISCORD_BOT_TOKEN, DISCORD_APPLICATION_ID, DISCORD_PUBLIC_KEY,
   DISCORD_GUILD_ID, and optionally DISCORD_CTF_CHANNEL_ID and
   DISCORD_ADMIN_USER_IDS in .env (see .env.example). Never commit real tokens.
4. Deploy/restart Blue and route POST /discord/interactions through your HTTPS
   reverse proxy to the existing Go HTTP service. Set the Discord application's
   Interactions Endpoint URL to https://your-domain/discord/interactions.
   Discord verifies the signed PING on that endpoint.
5. Guild slash commands register on startup. Use /livectfs, /upcomingctfs,
   /ctf id, /ctfroster id, /imout id, /ctfhelp or admin-only /ctfsync.

The first five events are shown per list. Discord delivery deduplication is
independent of Telegram. Discord uses discord_ctf_participants and
discord_deliveries; Telegram uses its existing tables. The CTF event catalogue
is shared, but votes, roster counts, reminders and platform user IDs are not.
On startup, existing negative Discord IDs are moved atomically into the new
roster with positive IDs; existing Telegram votes remain untouched.
Discord forum posts, manual event editing/creation, and live refresh of already
posted buttons or Telegram topics from Discord actions are not implemented.
Discord reminders are sent to the configured text channel and mention its
Discord participants. Existing Telegram-specific commands stay on Telegram.
