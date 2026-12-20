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

Blue provides a button-driven Discord CTF board, event threads, and reminders.
Telegram uses its existing webhook. Both platforms share the event catalogue
and store their rosters and deliveries separately.

1. Create a bot in the [Discord Developer Portal](https://discord.com/developers/applications).
   Install it in the server with the `bot` and `applications.commands` scopes.
2. Give Blue **Manage Roles** and **Read Message History**, and keep its bot
   role above the event roles it creates. In the board text channel, allow
   **View Channel**, **Send Messages**, and **Embed Links**. In the event
   forum, also allow **Create Posts**, **Send Messages in Posts**, **Manage
   Posts**, and **Mention @everyone, @here, and All Roles**. Blue limits
   notifications to the event's opt-in role.
3. Set `DISCORD_BOT_TOKEN`, `DISCORD_APPLICATION_ID`, `DISCORD_GUILD_ID`,
   `DISCORD_CTF_CHANNEL_ID` (board text channel), `DISCORD_CTF_FORUM_ID`
   (signup forum), and `DISCORD_ADMIN_USER_IDS` in the deployment environment.
   Set `DISCORD_CTF_FORUM_TAG_ID` if the forum requires an existing tag.
4. Choose how to receive interactions. Guild commands register on startup.
   - For the outbound Gateway, set `DISCORD_GATEWAY=true` and leave the
     application's **Interactions Endpoint URL** empty.
   - For HTTPS, set `DISCORD_PUBLIC_KEY` and route
     `POST /discord/interactions` to Blue. Set the public route as the
     application's **Interactions Endpoint URL** for signed PING verification.

### Running an event

- Blue posts a daily roundup for the next two weeks at `DISCORD_CTF_DAILY_TIME`
  (00:00 in `TIMEZONE` by default). The roundup and pinned board link to
  **Next 2 weeks**, **Next 2 months**, and **Live now**. The event
  picker opens details and signups. Longer private lists have page buttons.
  **Refresh** updates the roundup in place using CTFtime and the current roster.
- Staff can choose **Add a CTF** to list an event missing from CTFtime. Use
  local times in `TIMEZONE` or ISO timestamps with offsets. The organizer site,
  description and prizes are optional. The saved card can open a team signup.
- Staff can choose **Create signup** to create or update a single forum thread
  per event. Use **Ping the team** to send an update to the event role.
  A staff member who joins from an event card also opens the thread if needed.
  Set `DISCORD_STAFF_ROLE_IDS` to the comma-separated role IDs that can run
  events. Users in `DISCORD_ADMIN_USER_IDS` can also run events and sync the board.
- **Join and get reminders** and **Leave** manage the roster, event role and
  thread membership. **View team** shows who signed up.
  The event site may be unpublished or registration may be closed. Team signup
  is available independently, and **Refresh from CTFtime** updates the card and
  the original signup post when the organizer changes the published details.
- The reminder runs at the configured lead time. If the first team member joins
  inside that window, Blue sends the reminder on the next check before the start.
  Join confirmations also show how soon the event starts.
- New empty threads have 24 hours to collect signups, or until the event ends if
  sooner. Blue checks again when the last signup leaves. It deletes its own
  empty posts only after checking thread members and replies and retains the
  forum history for threads that people are using.
- The server owner can choose **Cancel signup** on an event card or use
  `/ctfcancel event`. Confirming clears the roster and reminder history and deletes
  the signup thread and role. The event stays in the catalogue. After cleanup,
  **Join and get reminders** starts a fresh signup while the event is open.
- Slash commands remain shortcuts.
  An existing role bot can continue to handle general CTF and HTB subscriptions.

### Local checks

Run `go test ./...`. Set `BLUE_TEST_DATABASE_URL` to a disposable PostgreSQL
database to include the event, thread and cleanup integration tests. It uses a simulated
Discord API and makes no Discord requests.

### Private website invitations

Staff can open **Manage team access** from an event card on the Discord board. Use
a Discord form to set a link or code, connect CTFd, or configure an invite API. **Team details** accepts a team name, instructions or
shared team credential and an optional login link. Details work alongside
an invite or on their own. Players need to join on Discord and be on the
access list before opening them.
API tokens entered here pass through Discord. Blue keeps them server-side and
never echoes them. Blank people and role selections preserve existing access.

For VPS setup, install `deploy/blue-invite` in /usr/local/bin on the VPS. Run
`blue-invite` to pick a live or upcoming competition by name and date.
The picker starts with two weeks. Press **m** for two calendar months or **w** to return.
Use `blue-invite --list --months` for the longer list or `blue-invite x3` to filter by part of a name, or `blue-invite --list`
to browse without making changes. Numeric IDs still work. The picker reads
the calendar using `/root/blue/blue --list-events` on the VPS. Discord commands
also suggest event names as you type. Confirm the
competition's actual HTTPS origin independently. Enter trusted Discord role
or user IDs for that event. Signed-up players must match one of these IDs
or be the server owner or a configured Blue admin. Staff alone cannot fetch
a link. **Team access** returns a private reply. A recipient can still
forward a link. Leaving prevents new requests but cannot revoke an issued link.

- Use detect only to check site branding without credentials. Detection uses
  the configured homepage, ignores calendar URLs and refuses redirects.
  Ambiguous branding, custom themes or closed sites may require manual setup.
- For standard CTFd, use a captain API token dedicated to that competition.
  Blue generates an invite on demand and checks every five minutes while
  there are signups. It refreshes after 23 hours and retries failures after
  ten minutes. Standard links expire after 24 hours. Reconfigure if the
  token is revoked. Check service logs for event numbers with setup errors.
- For other sites, supply a regular team invitation and its UTC expiry.
  Replace it with the same command when needed. Use **Team details** for shared rCTF login instructions.

The operator file at `/etc/blue/invites/<guild>/<event>.json` contains
plaintext credentials with owner-only permissions. Keep it out of backups
and source control. Blue removes it on cancellation or after event end.
Revoke the token at the provider to invalidate it. The website invite
does not verify website membership or change Discord thread visibility.

**Other providers.** Blue recognizes public branding for CTFd, rCTF, GZCTF,
AppSecFlag, HTB CTF, picoCTF and MetaCTF. Recognition provides instructions.
For known hosted domains, the event URL alone can select public instructions.
A branded page never authorizes an API or selects where credentials go.

- Choose **k** to distribute an ordinary team invitation code until a UTC
  deadline. This works independently of the provider.
- Choose **a** for an organizer-documented endpoint that issues reusable
  invitations. Supply the same-origin path, GET or POST (empty JSON object),
  optional bearer token, dotted JSON field containing the absolute same-site
  invitation URL or plain code, and either an RFC3339 expiration field or
  lifetime in minutes. For example, a response containing
  `{"data":{"join":"https://example.org/j/123","until":"2030-02-01T18:00:00Z"}}`
  uses fields `data.join` and `data.until`. Use fixed lifetime only when each
  request issues a fresh invitation. Blue refreshes with 10% of the lifetime
  remaining, capped at one hour, on the five-minute check or next request.
  Never configure a destructive rotation, single-use invite, account login
  endpoint or shared team token. Custom authentication, form workflows and
  captain approval still require the platform's own process.

### Personal schedule and registration

**My CTFs** on the board, the daily event dropdown and the confirmation after
joining opens a private list of your live and upcoming events. It includes
events beyond the public calendar window. Pick an event to see its details.

After actually registering on the organizer site, press **I’m registered**.
**View team** shows self-reported counts and individual statuses to people who
can view the roster. Open the event again from My CTFs to undo your status.
Leaving or cancellation removes the status. It grants no permissions and
does not verify, register or unregister anyone on an external website.

**Add to calendar** exports one event. **Export calendar** in My CTFs exports
all joined events, including other pages. The private reply includes an ICS
file and a Google Calendar shortcut for a single event. Blue needs Attach
Files in the channel. Downloads are snapshots, so check for changes before
the event and update your calendar as needed.
