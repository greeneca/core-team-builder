# Agent Context — read this first

This file exists so a future AI session (or new contributor) can get up to speed
quickly. Keep it current when the architecture changes.

## What this project is

`core-team-builder` helps design and organize a **trial core team** for *The
Elder Scrolls Online*. It provides accounts + login and **teams**: a user can
own multiple teams and share them with others (viewer/editor roles). Each team
has a trial schedule (days + a UTC time shown in each viewer's own zone) and one
or more **rosters** — a roster is a fixed 12-player lineup (name,
discord handle, role, ESO class, and a per-player build: either a subclassed set
of 3 skill lines or 2 class masteries) that also owns its own **encounters**
(Default, Trash, or a trial boss, each holding a per-player gear/skills loadout)
and **groupings** (named sets of numbered groups for mechanics, e.g. ice cages or
slayer stacks). A team always has exactly one **active** roster
(`teams.active_roster_id`) — the one the Discord bot uses and the web app shows
by default — and the app can create/rename/copy/delete/activate rosters (see
"Rosters model"). A team can set two **Discord bot footers** (free-form text the
bot appends to its `/coreteam post` overview and its build-details DM). Each
team also keeps a **member pool** — prospective players who signed up via the
bot's `/coreteam recruit` post (an interactive DM gathers their availability,
roles, and classes) or were added manually, visualized on a Members page. The
UI autosaves changes (no Save buttons).

## Stack at a glance

| Layer    | Tech                         | Location     |
|----------|------------------------------|--------------|
| Frontend | static HTML/CSS/JS + nginx   | `frontend/`  |
| Backend  | Go (stdlib `net/http` mux)   | `backend/`   |
| Database | PostgreSQL 16                | `database/`  |
| Orchestr | Docker Compose               | `docker-compose.yml` |

- Go module path: `github.com/core-team-builder/backend` (Go 1.25).
- Key deps: `jackc/pgx/v5` (Postgres), `golang-jwt/jwt/v5` (tokens),
  `golang.org/x/crypto/bcrypt` (passwords), `bwmarrin/discordgo` (Discord bot).
- Binaries (`backend/cmd/`): `server` (API), `seed` (migrations + test user),
  `bot` (Discord bot — see "Discord bot" below).

## How auth works (current)

1. `POST /api/register` or `POST /api/login` → backend verifies/creates user,
   returns a short-lived **access token** (JWT) plus a long-lived **refresh
   token** and the user (`{ token, refresh_token, user }`). The `user` includes
   an `is_admin` flag.
2. Frontend stores both tokens in `localStorage` (`ctb_token` /
   `ctb_refresh_token`) and sends the access token as
   `Authorization: Bearer <token>` on protected calls.
3. `auth.Middleware` validates the access token and injects the user ID into the
   request context. `GET /api/me` is the example protected route.
4. **Refresh / logout** (`016_refresh_tokens.sql`): access tokens are stateless
   JWTs (default 15m, `JWT_TTL`); refresh tokens are opaque random strings stored
   **only as a SHA-256 hash** in `refresh_tokens` (default 30d, `REFRESH_TTL`).
   `POST /api/refresh` rotates the pair (revokes the old refresh row, issues a new
   one); `POST /api/logout` revokes the presented refresh token. A background
   hourly sweep (`startTokenCleanup` in `cmd/server/main.go`) prunes expired
   refresh **and** password-reset rows. `RefreshTokenStore`
   (`backend/internal/models/refresh_token.go`) handles persistence.
5. **Forgot / reset password** (`021_password_resets.sql`): `POST /api/forgot-password`
   takes an email and **always** returns a generic message (no account
   enumeration). When the email matches a user it invalidates that user's prior
   reset tokens, mints a new opaque token (stored **only as a SHA-256 hash** in
   `password_resets`, single-use, default 1h `PASSWORD_RESET_TTL`), and emails a
   link to `<APP_BASE_URL>/reset.html?token=…` in the background.
   `POST /api/reset-password` validates the new password against the policy,
   consumes the token (atomic single-use), updates the hash, and revokes all of
   the user's refresh tokens (sign-out-everywhere). Email goes through the
   `email.Mailer` abstraction (`backend/internal/email/`): an `SMTPMailer` when
   `SMTP_HOST` is set, else a `LogMailer` that logs the message (dev). Handlers
   live in `backend/internal/handlers/password_reset.go`; persistence in
   `PasswordResetStore` (`backend/internal/models/password_reset.go`).

6. **Sign in with Discord** (OAuth2; `backend/internal/handlers/discord_oauth.go`):
   when `DISCORD_CLIENT_ID`/`DISCORD_CLIENT_SECRET` are set the login page shows a
   "Continue with Discord" button. `GET /api/auth/discord/login` sets a short-lived
   HttpOnly CSRF **state cookie** and redirects to Discord;
   `GET /api/auth/discord/callback` verifies the state, exchanges the code for the
   Discord identity (`identify email` scopes), then resolves the app account:
   (a) if the Discord ID is **already linked**, sign that user in; (b) else if the
   Discord **email (verified)** matches an existing account, **auto-link** and sign
   in (refused if that account is already linked to a different Discord, or if the
   email is unverified); (c) else **create a new account** (honoring the
   registration toggle; first-ever user still bootstraps as admin). New accounts
   are **passwordless** (`UserStore.CreateDiscordUser` stores an unusable
   `password_hash`; users can set one later via forgot-password) and have their
   `discord_user_id` set, so **the bot's `/coreteam` commands work with no manual
   `/coreteam link`**. The callback redirects to `<APP_BASE_URL>/discord.html#…`
   with the freshly issued tokens in the **URL fragment** (never sent to a server);
   `frontend/js/discord.js` stores the session and continues into the app. Errors
   come back as `login.html?discord_error=<code>`.

Passwords: bcrypt `auth.DefaultBcryptCost` (12), length 12–72 bytes
(`auth.MinPasswordLength` / `MaxPasswordLength`; the cap is bcrypt's own limit,
past which it silently ignores input, so oversized passwords are rejected rather
than truncated). The work factor is lowerable **only from a test binary** via
`auth.SetBcryptCostForTests` (guarded by `testing.Testing()`, so it panics in
the server/bot/seed binaries) — there is deliberately no env var or config field
for it. Hashes only ever leave via `password_hash`
column; the `User` JSON model hides it (`json:"-"`).

## Admin & user management (current)

- **Admin flag** (`015_admin_and_settings.sql`): `users.is_admin BOOLEAN`. Admins
  can manage other users and toggle public self-registration. The `User` model
  exposes it as `is_admin`; `GET /api/me` returns it so the UI can gate features.
- **Becoming an admin**: the **first account ever registered** bootstraps the
  system and is always allowed *and* made admin (regardless of the registration
  toggle). The **seed/test user is always admin** — the seeder upserts it with
  `is_admin = true` (promoting an existing test user on re-run). Otherwise admins
  grant/revoke the flag via the UI.
- **Registration toggle**: a key/value `app_settings` table holds global config;
  the `registration_enabled` key (default `'true'`) controls public
  self-registration. `SettingsStore` (`backend/internal/models/settings.go`)
  reads/writes it. `POST /api/register` honors the toggle for every account after
  the first (returns `403` when disabled). The unauthenticated
  `GET /api/registration-status` lets the login page hide the Register tab when
  it's off (the backend still enforces it). The same response includes
  `discord_enabled` so the page can show/hide the "Continue with Discord" button.
  Discord sign-up also honors the toggle (new Discord accounts are blocked when
  registration is disabled; existing/linked users can still sign in).
- **Admin endpoints** (JWT-protected; `requireAdmin` in
  `backend/internal/handlers/admin.go` returns `403` for non-admins):
  - `GET /api/admin/users` — list all users.
  - `POST /api/admin/users` — create a user `{ username, email, password,
    is_admin }` (bypasses the registration toggle).
  - `DELETE /api/admin/users/{id}` — remove a user (cascades to their teams).
  - `PUT /api/admin/users/{id}/admin` — set/clear a user's admin flag.
  - `GET/PUT /api/admin/settings` — read/update `{ registration_enabled }`.
  - **Guards**: you cannot delete your own account, and you cannot delete or
    demote the **last remaining admin**.
- **UI** (`app.js` / `index.html`): admins see a **Manage Users** button in the
  topbar that opens `#admin-modal` — a self-registration toggle, an add-user
  form (with an Admin checkbox), and a user list with per-row admin toggle +
  Remove. The login page (`auth.js`) hides the Register tab when registration is
  disabled.

## Teams model (current)

- **Tables** (`002_teams.sql`): `teams` (owner + name), `team_members`
  (sharing; the owner is a row with role `owner`), `players` (12 rows per team,
  one per `slot` 1–12). `004_team_schedule.sql` adds the trial schedule to
  `teams`: `schedule_days TEXT[]` (e.g. `{mon,wed}`) and `schedule_time`
  (`"HH:MM"` 24h **in UTC**, `''` when unset). Day keys validated against
  `ValidDays`. (`005_team_timezone.sql` added a `schedule_timezone` column that
  `010_drop_schedule_timezone.sql` later removes — see Timezones below.)
- **Timezones** (`064_team_schedule_timezone.sql`): `schedule_days` +
  `schedule_time` are **wall-clock values in `teams.schedule_timezone`** (an IANA
  zone such as `America/New_York`), so a run keeps the same local hour when DST
  starts or ends. `''` marks a **legacy** row whose days/time are still UTC. The
  bot computes the next run in that zone (`discordfmt.NextRunUnix(days, hhmm, tz)`,
  built from each candidate's calendar date, not +24h). The frontend shows the
  schedule in each viewer's own zone (`formatSchedule` / `convertWallTimeFull`
  in `data.js`, `storedScheduleInViewerZone` in `app.js`); on save, `metaPayload`
  re-sends the stored schedule untouched when the inputs still match it, and
  otherwise stores the editor's inputs **in the editor's zone** (this also
  upgrades a legacy UTC schedule, same instant, the first time it is saved).
  The handler validates the zone with `time.LoadLocation`; the server embeds
  `time/tzdata` so zones work in the Alpine image. The viewer-side display
  conversion still uses today's offset, so it can show an hour off for a viewer
  in a zone whose DST differs from the schedule zone's. (Older history: the zone
  column was once dropped in `010_drop_schedule_timezone.sql` and a
  `team_timezones` list in `031_drop_team_timezones.sql`.)
- **Access**: a single `team_members` lookup yields the caller's role —
  `owner`, `editor`, or `viewer`. Owners and editors can rename a team and edit
  players; **viewers are read-only**; **only the owner** can delete the team or
  manage sharing (add/remove members, change a member's role). Inaccessible
  teams return `404` (not `403`) so other users' teams are not revealed; viewers
  attempting an edit get `403`.
- **Sharing roles**: `POST /api/teams/{id}/share` takes `{ username, role }`
  where role is `viewer` or `editor` (defaults to `editor`). It is an upsert, so
  re-sharing changes an existing member's role. Allow-list: `ValidShareRoles`
  in `team.go`; role constants `RoleOwner`/`RoleEditor`/`RoleViewer`. Migration
  `003_share_roles.sql` converts legacy `member` rows to `editor`.
- **Copy on create**: `POST /api/teams` accepts an optional `copy_from` team id;
  when set, `TeamStore.Create` seeds the new team from that source — its trial
  schedule and **every roster** (preserving which is active), each with its full
  12-player lineup and every encounter (with per-player loadouts) and grouping
  (`copyPlayersTx`/`copyEncountersTx`/`copyGroupingsTx`). Sharing/membership is
  **never** copied; the new team is owned solely by the creator. The handler validates the
  caller can access the source (`teams.Access`) and reports a missing/forbidden
  source as a generic error so other users' teams stay hidden. The new-team form
  has a **"Copy from team"** picker whose first option, "None (empty team)",
  creates a blank team.
- **Players**: each slot has `name`, `discord_handle`, `role`, `class`, plus a
  subclassing build (`006_player_subclass.sql`). Empty fields = unset. Classes
  are validated against the allow-list in
  `backend/internal/models/eso.go` (`ValidClasses`) — the ESO game
  reference data + build validators live in `eso.go`, separate from the team
  persistence layer in `team.go`:
  - roles: **per-team and customizable** (`042_team_roles.sql`). A team owns a
    `roles JSONB` set of `{key, label, base}` objects (default Tank/Healer/DPS/
    Support DPS, see `models.DefaultTeamRoles`). `base` is the **color category**
    (one of `tank`/`healer`/`dps`/`support_dps`, `models.ValidRoleBases`) that
    drives the roster's role color coding, so a **custom** role with an arbitrary
    key still renders in a known `--role-*` color. The roster role picker reads
    from this set, and `handleUpdateTeam` validates each player's role against the
    team's own role keys (not a global allow-list) and each role's `base` against
    `ValidRoleBases` (empty base derives from the key, else `DefaultRoleBase`).
    Add/remove roles from the **Configure page** ("Roles"); the add row has a
    base/color picker, and each role chip is accented with its base color. A role
    can't be removed while a player is assigned to it. The editor is shown in
    every mode, including simple-signup pre-made runs (players pick one of the
    team's roster roles to be auto-placed against). The **Discord post flows** are role-aware: both
    the `/coreteam post` overview and the pre-made `/coreteam signup` post +
    controls render each role using the team's own role set via `Team.RoleLabel`,
    `Team.OrderedRoleKeys`, and `Team.EffectiveRoles` (see `cmd/bot/premade.go`
    and `internal/discordfmt`), so custom roles show their labels. Roles are
    always **ordered by color base** — tank, then healer, support DPS, DPS, then
    anything else (`models.roleBaseOrder`); within a base the team's defined order
    is kept. The web UI mirrors this for display via `orderedTeamRoles()` /
    `ROLE_BASE_ORDER` (the stored order in `currentTeam.roles` is left as added).
    Both Discord post flows also show a per-role emoji by base (`Team.RoleEmoji` /
    `models.roleBaseEmoji`: tank 🛡️, healer ❇️, support DPS ⚒️, DPS ⚔️) on the
    roster group headers; the signup posts add it to waitlist lines and the
    claim/waitlist selects too.
    `ValidRoles` in `eso.go` remains the fixed set only for the member pool and
    the Discord recruit intake flow (`cmd/bot/intake.go`), which are intentionally
    left on the standard roles.
  - classes: `arcanist`, `dragonknight`, `necromancer`, `nightblade`,
    `sorcerer`, `templar`, `warden` (plus `""`). The frontend mirrors these
    plus display labels in `frontend/js/data.js` (`CLASSES`); `DEFAULT_TEAM_ROLES`
    holds the fallback roster roles (each with a color `base`) and `ROLE_BASES`
    the color-category options for the picker.
  - New teams default the 12 roles to 2 tanks, 2 healers, 8 dps
    (`defaultPlayerRole` in `team.go`).
  - Each roster slot is color-coded by role: the slot carries a `data-role`
    attribute (set in `renderRoster` and updated on change) holding the role's
    **base** color category (via `roleBase()` in `app.js`, not the raw role key)
    and the `.player-slot[data-role="…"]` CSS applies a tinted background + left
    accent bar using the `--role-*` tokens in `styles.css`. The player jump-nav
    and the role-chip editor are colored the same way.
  - **Copy from slot**: each slot (editors only) has a **"Copy from…"** button
    that opens the `#copy-slot-modal` picker (roster → encounter → player) and
    pulls that player's build + loadout **into** this slot — everything
    **except** name and discord handle (role/class/race/subclass/werewolf +
    active build + gear/skills/potions/CP/crit dmg/pen sources/mundus/armor).
    The source may live on **another roster or encounter** of the same team, not
    just the open one; the dialog defaults to the current roster + encounter and
    hides a picker when there's only one choice (the roster picker is also
    hidden for templates, which are locked to their active roster). The open
    roster/encounter is read from the **live DOM** (so unsaved edits copy too);
    other sources are fetched via `getRoster`/`listEncounters`/`getEncounter`
    and cached for as long as the dialog stays open (`openCopySlotDialog` /
    `runCopySlotDialog` / `copyIntoSlot` in `app.js`). Only the target's
    **currently selected** encounter is written, and both the team and that
    encounter are saved.
- **Slot notes** (`063_player_notes.sql`): `players.notes TEXT` (≤500 runes,
  `maxPlayerNotesLen`) — a resizable textarea at the bottom of each roster slot.
  When non-empty, `discordfmt.PlayerDetail` adds a `__Notes__` section to the
  Build Details DM. Not copied by "Copy from slot" (it is per-player); cleared by
  "Clear slot".
- **Floating jump nav** (desktop only, `≥1280px`): `#player-nav` is fixed to the
  left edge with quick links to the top, the Group Buffs card, and each player
  slot (name + role, role-colored). Built by `renderPlayerNav()` from the live
  roster and refreshed on name/role edits; clicking scrolls the target into view.
- **Subclassing** (`006_player_subclass.sql`): each player has `subclassed`
  (bool) plus two mutually exclusive build sets:
  - `subclassed = true` → `skill_line_1..3`, each one of the **21 class skill
    lines** (3 per class). Validated via `ValidSkillLines` / `ValidSkillLine`,
    plus `ValidateSkillLines(class, lines)`: lines must be unique; if the class
    is set and ≥1 line is chosen, ≥1 line must be from that class (fully-empty
    subclass builds are allowed); and ≤1 line from any other class
    (`SkillLineClass` maps line→class). The UI mirrors this via `skillLineClass`
    + `validateBuilds` before each autosave.
  - `subclassed = false` → `mastery_1..2`, drawn from the **5 class masteries of
    the player's class** (`MasteriesByClass` / `ValidMastery(class, m)`).
  - The backend validates only the active set and **blanks the inactive set** on
    save, so the two never coexist. The UI (`frontend/js/data.js`) mirrors these
    as `SKILL_LINE_GROUPS`/`SKILL_LINES` and `MASTERIES_BY_CLASS`/`MASTERIES`,
    and the roster shows a "Subclassed" checkbox that swaps between 3 skill-line
    dropdowns and 2 class-mastery dropdowns (mastery options follow the class).
- **Werewolf** (`043_player_werewolf.sql`): each player has a `werewolf` bool with
  a roster toggle next to "Subclassed". When checked it adds the default werewolf
  skills (`models.WerewolfDefaultSkills` / `WEREWOLF_DEFAULT_SKILLS`) to that
  slot's `encounter_loadouts.skills`; unchecking removes the full Werewolf skill
  line (`models.WerewolfSkills`). The flag applies to **every** encounter on the
  roster: the UI updates the currently-shown encounter's skill chips for immediate
  feedback, and `TeamStore.SavePlayer` reconciles all of the **roster's**
  encounters for that slot (`reconcileWerewolfSkillsTx`). The `/coreteam post`
  overview and `/coreteam signup` post tag a werewolf slot with **`WW`** before
  its gear. Note: because reconciliation runs on every per-slot save, a
  non-werewolf slot can't keep a manually-added werewolf-line skill.
- **Endpoints** (all JWT-protected): `GET/POST /api/teams`,
  `GET/PUT/DELETE /api/teams/{id}`, `POST /api/teams/{id}/share`,
  `DELETE /api/teams/{id}/members/{userID}` (owner removes a member),
  `DELETE /api/teams/{id}/membership` (a shared member leaves the team
  themselves; the owner can't — they delete it instead; returns 204). Mutations
  return the full refreshed team.
- **Encounters toggle** (`017_team_encounters_enabled.sql`):
  `teams.encounters_enabled BOOLEAN` (default **false**) controls whether the UI
  surfaces the multi-encounter section. When off, the encounters card + chip
  selector are hidden and only the first encounter is shown; the team still keeps
  ≥1 encounter in the DB. An editor opts in per team via the topbar/section
  toggle.
- **Auto-share with member pool** (`034_team_auto_share_pool.sql`):
  `teams.auto_share_pool_viewers BOOLEAN` (default **false**) — a "Features" (Configure page)
  checkbox. When **on**, the team is automatically shared as **viewer** with the
  app accounts of everyone in its **member pool** (`team_roster_members`), current
  and future. A pool member only becomes a viewer once their Discord identity is
  tied to an app account (i.e. they've signed in / linked via Discord), since
  sharing needs a real `users` row. Reconciliation happens at three points, all
  idempotent and **non-destructive** (`ON CONFLICT DO NOTHING`, so owner/editor
  roles are never downgraded): on team save while the flag is on
  (`TeamStore.SharePoolMembers`), when a user signs in / links via Discord
  (`TeamStore.ShareAutoTeamsForDiscord`, called from the OAuth callback and bot
  `/coreteam link`), and when a member finishes the bot signup flow
  (`SharePoolMembers` from `cmd/bot` `signupFinish`). Turning the flag **off**
  does nothing — it never revokes already-granted shares; it just stops new pool
  members from being shared with unless re-enabled.
- **Pre-made trial run / template** (`035_team_premade.sql`): `teams.pre_made
  BOOLEAN` (default **false**) + `teams.premade_post TEXT` (default `''`, ≤2000
  runes). A pre-made team is a "signup template". Template status can be set **at
  creation time** via the teams page's **+ New Template** button (creates the
  team, then promotes it with a save that sets `pre_made=true` and
  `simple_signup=true` — simple signup is the template default), **or toggled
  later** with the **Convert to template / Convert to team** button in the team
  detail page's "Features" (Configure page) section (editors only). Convert flips only
  `pre_made` and persists it via the normal team save; the roster and all other
  data are preserved, and `simple_signup` is left unchanged (so a converted team
  keeps its per-slot builds unless simple signup is turned on). The teams page
  lists templates in their own collapsible **Templates** section, separate from
  standard teams. When a team is a template, the detail UI shows its own
  "Pre-made Run Post" card and **hides** (non-destructively) the trial schedule,
  Discord Bot Texts, per-player Discord handles, the Members Pool button, and the
  auto-share toggle — none of that applies. The bot side (signups, scheduling) is
  documented under "Discord bot" → "Pre-made trial runs" below.
- **Simple signup** (`037_team_simple_signup.sql`, default flipped to **true** in
  `051_team_advanced_signup_default.sql`): `teams.simple_signup BOOLEAN`
  (default **true** — simple signup is the default for new teams/templates). The
  web UI surfaces this **inverted**, as an "**Advanced signup** (per slot)"
  checkbox in "Features" (Configure page) (shown only when the team is a template); the box is
  **unchecked by default** (`advancedToggle.checked = !simple_signup`). Advanced
  on (`simple_signup=false`) = "specific" signup (the post shows each slot's
  class/gear, a "get build details" dropdown is offered, and players claim an
  exact slot). Advanced off (`simple_signup=true`) = "simple" signup: the post
  hides class/gear and the details dropdown, the claim select lists **roles** (with
  open counts), and claiming takes the first open slot matching the chosen role
  (`handlePremadeClaim` → `claimSimple`, retrying on slot races). When simple
  signup is on, the **Encounters Enabled** toggle is hidden (encounters don't
  apply to a name/role-only template). On a leave / role switch / un-sign the
  remaining claimants are **packed up** within each role so empty slots stay at
  the bottom (`compactSimpleSignups` → `compactedSimpleAssignment` →
  `PremadeStore.ReplaceSignups`); specific signup never compacts (slots there
  carry deliberately-chosen builds).
- **Simple signup style** (`057_team_simple_signup_style.sql`):
  `teams.simple_signup_style TEXT` (default **`'dropdown'`**), a "Simple signup
  layout" `<select>` in "Features" (Configure page) shown only for a **simple** template.
  Chooses how a simple-signup run post presents its controls (advanced signup is
  unaffected): `'dropdown'` (the current single consolidated dropdown),
  `'buttons'` (one **color-coded button per role** — `roleButtonStyle`:
  tank→blurple, healer→green, dps & support_dps→red, custom→neutral — plus a
  separate **Maybe** tentative button), or `'ephemeral'` (a single green **Sign
  up** button — `premadeSignupButtonRow` → `premade_signup_open` — that opens the
  same consolidated dropdown **privately/ephemerally** for the presser instead of
  on the post). Normalized server-side (`models.NormalizeSimpleSignupStyle`,
  unknown → `'dropdown'`). See the bot's `premadeComponents` /
  `premadeRoleButtonRows` / `premadeSignupButtonRow` below.
- **Waitlist** (`038_premade_waitlist.sql`): `teams.waitlist_enabled BOOLEAN`
  (default **false**) — a "Features" (Configure page) checkbox shown only when **Pre-made** is
  on. When on, a "Join a waitlist (role is full)" select appears on the post for
  any **full** role; joining queues the user (`premade_waitlist`, FIFO per role).
  When a claimed slot frees up — on **leave** (`handlePremadeLeave`) **or** when a
  user **switches** to a different slot (`handlePremadeClaim`/`claimSimple`, which
  vacates their prior slot) — `promoteFreedSlot` calls `PromoteToSlot` to move the
  head of that slot's role queue into the open slot and the bot DMs them. Holding
  a slot supersedes waiting (claiming clears your waitlist entry).
- **Discord bot footers** (`018_team_signup_note.sql`,
  `019_team_detailed_header.sql`, renamed by `029_team_bot_footers.sql`): each
  team carries `post_footer TEXT` (appended to the bot's `/coreteam post`
  overview) and `dm_footer TEXT` (appended to the "Build Details" DM),
  both free-form (default `''`, ≤2000 runes, validated in the team handler) and
  edited from the "Discord bot footers" controls on the team page. The footers
  are consumed by the bot only (`discordfmt.BuildPost` / `discordfmt.PlayerDetail`);
  the old web-app clipboard export (detailed post / condensed list) was removed.
- **Save-all**: `PUT /api/teams/{id}` is the team **metadata** save — body is
  `{ name, schedule_days, schedule_time,
  encounters_enabled, post_footer, dm_footer, signup_post, auto_share_pool_viewers, pre_made, premade_post, simple_signup, waitlist_enabled, simple_signup_style, roles }`
  and the backend (`TeamStore.Save`) updates only team meta (it no longer touches
  players). Roster lineups are saved **per slot** via
  `PUT /api/teams/{id}/players/{slot}` (optional `?roster_id=`, default active),
  so the UI sends `players: []` here. `schedule_time` is sent in
  UTC (the UI converts from the viewer's current zone,
  `Intl.DateTimeFormat().resolvedOptions().timeZone`, before saving). Players,
  encounters, and groupings are **not** part of this call — they belong to a
  roster and have their own roster-scoped endpoints (see "Rosters model" below).
- **Schedule change vs. posted runs**: a post's run date is locked at first post
  time (`discord_posts.run_at`), so `handleUpdateTeam` calls
  `DiscordStore.RescheduleUpcomingPosts` when `schedule_days`/`schedule_time`
  change. It moves the team's not-yet-started posts to the new next run, clears
  their ping/reminder flags, marks them for re-render, and re-points
  `team_auto_post.auto_posted_run_at` so auto post doesn't post again. Started
  posts are left alone. Skipped when the new schedule has no concrete next run.
- **Autosave (UI)**: there are no Save buttons. Changes are persisted
  automatically and debounced/coalesced (~700ms) via `scheduleAutosave` in
  `app.js`: text inputs save on `change` (blur — "input finished"), while
  selects/checkboxes/toggles and loadout chips save immediately. Autosaves do
  **not** re-render the view (so focus / in-progress edits are preserved); a small
  inline `save-status` shows "Saving…/Saved", errors use a toast, and Ctrl/Cmd+S
  forces an immediate save.

## Rosters model (current)

- **What it is** (`048_rosters.sql`): a **roster** is a named 12-player lineup
  within a team. A team can hold up to **50** rosters
  (`models.MaxRostersPerTeam`) and always points at exactly one **active** roster
  (`teams.active_roster_id`). Each roster fully owns its composition — its
  `players`, `encounters` (+ loadouts), and `groupings` all key off `roster_id`
  (the old per-team `team_id` columns were moved onto rosters in the migration).
- **Migration**: `048_rosters.sql` adds `rosters`, adds `teams.active_roster_id`,
  backfills one `'Main'` roster per existing team (set active) owning its existing
  players/encounters/groupings, swaps the `team_id` columns to `roster_id`, and
  rewrites `notify_team_change()` so those tables still resolve a team id (via
  `rosters`) for the realtime feed (plus a new `rosters` change trigger).
- **Backend**: `models.Roster` + `RosterStore` (`internal/models/roster.go`):
  `ListForTeam`, `Get` (with players), `Create(teamID, name, copyFromRosterID)`
  (seeds 12 default slots + a Default encounter, or copies players/encounters/
  groupings from another roster on the **same** team via `copyPlayersTx` /
  `copyEncountersTx` / `copyGroupingsTx`), `Rename`, `SetActive`, `Delete`
  (blocks the **last** roster, promotes a new active when needed),
  `ActiveForTeam`, `TeamForRoster`. `TeamStore.Get` now resolves the active
  roster, loads its players into `team.Players` (so the bot/`discordfmt` are
  unchanged), and returns the roster list in `team.Rosters`.
- **Routes** (`handlers/rosters.go`): `GET/POST /api/teams/{id}/rosters`
  (create takes `{name, copy_from}`), `GET/PUT/DELETE /api/teams/{id}/rosters/{rid}`,
  `POST /api/teams/{id}/rosters/{rid}/activate`. The **roster-scoped collection**
  endpoints — `players/{slot}`, `encounters` (list/create), `groupings`
  (list/create) — take an optional **`?roster_id=`** query and default to the
  active roster via `resolveRoster`; resource endpoints addressed by id
  (`encounters/{eid}`, `groupings/{gid}`, loadouts) resolve their roster from the
  resource. `rosterAccess` verifies an `{rid}` belongs to the team.
- **Bot**: always uses the active roster — `loadTeamData` calls
  `encounters.ListForRoster(team.ActiveRosterID)` /
  `groupings.ListForRoster(team.ActiveRosterID)` and `team.Players` is already the
  active roster's lineup.
- **Frontend** (`app.js`): a `currentRosterId` (defaults to the active roster on
  open) threads into every roster-scoped API call. A **rosters bar**
  (`renderRosterBar`, `#rosters-panel`) lists rosters as chips: click to switch
  (`selectRoster` reloads that roster's lineup/encounters/groupings), ★ to
  activate (`activateRosterFlow`), and ✎/✕ to rename/delete the selected one;
  "+ New roster" reveals an inline form (`#add-roster-form`, `openRosterForm`)
  with a free-text name input and a "Copy From" picker (`populateRosterCopyFromSelect`,
  defaulting to the current roster, or "None (empty roster)"); submitting runs
  `createRosterFlow`. This mirrors the add-encounter flow. Hidden for templates
  (pre-made runs are locked to the active roster — see `applyPreMadeMode`).

## Encounters model (current)

- **Tables** (`007_encounters.sql` + `048_rosters.sql`): `encounters` (per-**roster**
  named fights keyed by `roster_id`, with
  `position` for ordering) and `encounter_loadouts` (one row per
  `(encounter_id, slot 1–12)` holding `gear TEXT[]` and `skills TEXT[]` —
  ordered, free-form lists of master-data keys). Both cascade on team/encounter
  delete. Every roster always has **at least one** encounter named `Default`:
  it is created with each roster (`createDefaultEncounterTx`, by `RosterStore`/
  `TeamStore.Create`), and the migration backfills existing teams.
- **Names**: an encounter's name must be in `models.ValidEncounterNames` —
  `Default`, `Trash`, or any ESO trial boss, grouped by trial in
  `models.EncounterNameGroups`. The frontend mirrors this in
  `frontend/js/data.js` (`ENCOUNTER_NAME_GROUPS`). This is **seed** data meant to
  grow; keep the Go groups and the JS groups in sync.
- **Selection rules** (`models.ValidateEncounterSelection`, enforced on
  create/rename): names are **unique** per roster, and all non-`General`
  encounters must belong to a **single trial** (the `General` group — Default,
  Trash — is always allowed alongside one trial). A unique index on
  `encounters(roster_id, name)` (`048_rosters.sql`) backstops uniqueness. The
  frontend filters the add/rename dropdown to only valid choices via
  `validEncounterGroups` / `encounterTrial` in `data.js` (used by
  `populateEncounterNameSelect`).
- **Copy on create**: the create request accepts an optional `copy_from`
  encounter id; when set, `EncounterStore.Create` copies that encounter's
  per-player gear/skills slot-for-slot into the new one (the SQL join on
  `encounters.roster_id` guarantees same-roster copies only; the handler resolves
  the target roster via `?roster_id=`/active and validates the source). The
  add-encounter form has a
  **"Copy gear & skills from"** picker whose first option, "None (empty
  encounter)", creates a blank encounter.
- **Loadouts hold three lists**: each `(encounter, slot)` loadout has `gear`,
  `skills`, **and `potions`** (`011_loadout_potions.sql` adds the `potions TEXT[]`
  column). All three are free-form, ordered key lists treated identically by the
  store/handler (`Loadout.Potions`, sanitized via `SanitizeLoadoutItems`) and the
  copy-on-create logic. The frontend renders a third searchable picker/chip
  column per slot driven by `LOADOUT_TYPES.potions` (master data `POTION_GROUPS`/
  `POTIONS` in `data.js`).
- **Crit inputs on the loadout** (`012_loadout_crit.sql`): each `(encounter,
  slot)` loadout also carries `cp_blue TEXT[]` (slotted blue/Warfare CP),
  `crit_dmg TEXT[]` (crit-damage source passives; added as `weapons`, renamed by
  `022_loadout_crit_dmg_rename.sql`), `mundus TEXT`, and `armor_heavy/medium/light
  SMALLINT` (0–7). `cp_blue`/`crit_dmg` reuse the chip machinery
  (`LOADOUT_TYPES.cp_blue`/`.crit_dmg`); mundus is a `<select>` and armor are
  number steppers. These feed the crit calculator (see "Crit damage model").
  `players.race` (`013_player_race.sql`, validated by `models.ValidRace`) is the
  roster-level crit input.
- **Penetration input on the loadout** (`014_loadout_pen_extra.sql`): each
  `(encounter, slot)` loadout also carries `pen_extra TEXT[]` — a chip column
  (`LOADOUT_TYPES.pen_extra`, master data `PEN_EXTRA_SOURCES` in `data.js`) for
  flat penetration sources that aren't otherwise derivable (Crusher enchant,
  Sharpened trait, Mace/Maul, generic set-piece bonuses). These plus reused
  inputs feed the penetration calculator (see "Penetration model").
- **Scribing inputs** (`032_loadout_scribed_buffs.sql`,
  `033_loadout_banner_bearer_focus.sql`): each `(encounter, slot)` loadout also
  carries `scribed_buffs TEXT[]` and `banner_bearer_focus TEXT`. ESO **scribing**
  grimoires let a player attach a group buff to a slotted scribed skill; when a
  loadout slots a grimoire skill (`GRIMOIRE_SKILLS` in `data.js`) the roster
  reveals a **Scribed buffs** chip column (`LOADOUT_TYPES.scribed_buffs`, options
  `SCRIBED_BUFFS`) recording which group buffs that skill provides — these count
  toward the Group Buffs coverage card (the `scribed` source category; note
  `minor_breach` instead feeds the penetration calculator as a group source).
  When the **Banner Bearer** grimoire is slotted, a single `banner_bearer_focus`
  `<select>` (`BANNER_BEARER_FOCUS`) records the chosen Focus Script; it is
  **informational only** (shown in the UI and Discord export, feeds no
  calculation).
- **Loadout items** (gear sets, skills, potions, cp_blue, crit_dmg, pen_extra,
  scribed_buffs): stored as keys; the backend does **not**
  validate them against a master list (free-form, defensively sanitized via
  `SanitizeLoadoutItems`: trimmed, non-empty, ≤100 chars, ≤30 items). The
  searchable dropdowns, labels, and gear tooltips live entirely in the frontend
  master data (`GEAR_SET_GROUPS` — gear grouped by set type (5pc, monster,
  arena, mythic) — and `SKILL_GROUPS` — skills grouped by skill line — in
  `frontend/js/gear-skills.js` (split out from `data.js` for ease of updating;
  loaded before it), each with a flat `GEAR_SETS`/`SKILLS` derived from it for
  lookups);
  unknown keys fall back to the raw value. Both pickers use the in-house
  `createSearchableSelect` component (`js/components.js`) — a dropdown with full
  free-text search **and** group headers. Skills supply one header per skill
  line; gear one header per set type. Expand the seed there. Both gear sets and
  skills carry a `desc`, shown as a floating tooltip (`initTooltips` in
  `components.js`, driven by a `data-tip` attribute) on both the picker options
  **and** the selected chips. Tooltips can be turned off via the topbar
  **Tooltips** checkbox; the choice persists in `localStorage`
  (`ctb_tooltips_disabled`) via `setTooltipsEnabled`. The **Encounters** panel
  title carries a small circled-`i` `.info-indicator` (focusable, with a
  `data-tip`) that explains how encounters work; it uses the same tooltip engine,
  so it also respects the Tooltips toggle.
- **Access/permissions**: mirror the roster — any role can read; editors/owner
  can add, rename, delete, and edit loadouts; viewers are read-only. A roster
  cannot delete its **last** encounter.
- **Endpoints** (all JWT-protected, nested under a team):
  `GET/POST /api/teams/{id}/encounters` (take an optional `?roster_id=`, default
  active), `GET/PUT/DELETE /api/teams/{id}/encounters/{eid}`,
  `PUT /api/teams/{id}/encounters/{eid}/loadouts`. Mutations return the refreshed
  encounter (with its 12 loadouts).
- **UI**: encounters are integrated into the single team detail page (there is
  **no** separate encounter screen). The **Encounters** panel mirrors the rosters
  panel (`renderEncountersBar`): a bar of `.roster-chip` chips, one per encounter,
  plus an `+ Add Encounter` button. Clicking a chip's label (`selectEncounter`)
  makes it the active encounter; the selected chip exposes inline **rename** (✎,
  `openEncounterRename`) and **delete** (✕, `deleteEncounterFlow`) actions — there
  is no "star/active" action (that concept belongs to rosters only), and ✕ is
  hidden when only one encounter remains. Rename reveals an inline allow-listed
  name picker (`#encounter-rename-row`); `+ Add Encounter` reveals the
  `#add-encounter-form` (name + "copy gear & skills from" pickers). Selecting an
  encounter loads its loadouts and refreshes the per-player gear/skill chips
  inline in the roster — each roster slot renders a `[data-loadout]` block (Gear +
  Skills searchable lists) below its subclass/class-mastery section
  (`renderRosterLoadouts`). Loadouts autosave on chip add/remove (or Ctrl/Cmd+S);
  `selectEncounter` flushes any pending loadout autosave before switching so
  unsaved edits are never dropped. The panel is a standalone titled box
  (`#encounters-panel`, `.encounters-panel`, header "Encounters") that lives as a
  direct child of the detail section so its containing block spans the roster,
  letting it stay pinned while scrolling. It is the only `position: sticky` panel.
  It pins just beneath the **sticky topbar** at `top: var(--topbar-height)` (the
  topbar is also
  `position: sticky`; `syncTopbarHeight` in `app.js` measures it into that CSS
  var on load/resize). `setupEncounterStickiness` watches a zero-height
  `#encounters-sentinel` via `IntersectionObserver` (top `rootMargin` = topbar
  height) and toggles an `.is-stuck` class once the panel pins, which adds
  elevation so it visibly **floats** while scrolling.
  The topbar brand ("Core Team Builder", `#brand-home`) is a link back to the
  teams list (SPA navigation, with an `index.html` no-JS fallback). See
  **Autosave (UI)** above.

## Groupings model (current)

- **What it is** (`020_groupings.sql`): a **grouping** splits a roster's lineup
  into a set of numbered groups for trial mechanics (e.g. "ice cages", "slayer
  stacks"). A roster may have several groupings; each has a `name`, a `group_count`
  (1–12), and a `position` for ordering. Each numbered group has an optional
  `name` (blank → UI shows "Group N") and any number of player slots. A player
  may belong to **at most one group per grouping** — enforced by the
  `grouping_members` primary key `(grouping_id, player_slot)`.
- **Tables**: `groupings` (per-**roster** since `048_rosters.sql`, keyed by
  `roster_id`; name/group_count/position),
  `grouping_groups` (`(grouping_id, group_number)` PK → per-group name), and
  `grouping_members` (`(grouping_id, player_slot)` PK → which group a slot is in).
  All cascade on roster/grouping delete. `GroupingStore`
  (`backend/internal/models/grouping.go`) always returns a full set of
  `group_count` groups (blanks filled in) so the client gets a complete shape.
- **Limits**: `maxGroupingsPerTeam` (10, in `handlers.go`) caps groupings per
  team (`409` when exceeded); `MaxGroupsPerGrouping` (12) and `clampGroupCount`
  bound the group count; grouping/group names are capped (`maxGroupingNameLen`
  100, `maxGroupNameLen` 50). The update handler rejects a slot appearing in two
  groups (`400`).
- **Copy on create**: `copyGroupingsTx` (in `grouping.go`) copies all groupings
  (names, group names, member assignments) when a **roster** is copied (which also
  happens when a team is created with `copy_from`, alongside the players/encounters
  copy).
- **Access/permissions**: mirror the roster — any role reads; editors/owner add,
  rename, delete, and edit; viewers are read-only.
- **Endpoints** (all JWT-protected, nested under a team):
  `GET/POST /api/teams/{id}/groupings` (take an optional `?roster_id=`, default
  active), `GET/PUT/DELETE /api/teams/{id}/groupings/{gid}`. The `PUT` body is
  `{ name, group_count, groups: [{ group_number, name, slots: [...] }] }` and
  replaces the grouping's name, count, per-group names, and **all** member
  assignments in one transaction (`GroupingStore.Save`).
- **UI** (`app.js` / `index.html`): a **Groupings** card on the team detail page
  lists each grouping as its own sub-card (group-count control + per-group blocks,
  each with a name input, removable player chips, and an "+ Add player…" dropdown
  of slots not yet assigned in that grouping). Each grouping autosaves
  on its own debounce (`scheduleGroupingSave` / `saveGroupingNow`); structural
  edits (add/remove player, change group count) re-render while name edits save
  without re-rendering to preserve focus. `renderGroupings` reads the live roster
  for slot labels. Groupings are also included in the Discord bot's post overview.

## Positioning images (current)

- **What it is** (`056_roster_images.sql`): fight-positioning reference
  screenshots (boss room diagrams, stack points, etc.) attached to a **roster**.
  The Discord bot posts them — with captions — into a run's discussion thread when
  the thread is created, via the shared `postPositioningImages` helper: for
  pre-made runs / advanced signup (`createRunThread`) **and** the `/coreteam post`
  overview thread (`startPostThread`), so players know where to stand. Stored
  inline as `bytea` (no persistent volume on the backend; Postgres persists via
  `db-data`).
- **Table**: `roster_images` (keyed by `roster_id`; `position`, `caption`,
  `content_type`, `byte_size`, `data`). `RosterImageStore`
  (`backend/internal/models/roster_image.go`). Copied with a roster via
  `copyRosterImagesTx` (also when a team is copied).
- **Limits/validation**: `maxImageBytes` (5 MB) and `maxRosterImagesPerRoster`
  (10) in `handlers.go`; the content type is **sniffed** from the bytes
  (`http.DetectContentType`) and must be png/jpeg/gif/webp. Uploads get a larger
  request-body cap in both nginx (`^/api/teams/[0-9]+/images` → 6m) and the
  backend (`maxImageUploadBody`, applied in `withMaxBytes`).
- **Endpoints** (JWT-protected): `GET /api/teams/{id}/images` (list, optional
  `?roster_id=`), multipart `POST` (upload, field `image` + optional `caption`),
  `PUT /images/{imgID}` (caption), `DELETE /images/{imgID}`, and
  `GET /images/{imgID}/raw` (raw bytes; also bearer-protected, so the frontend
  fetches with auth via `api._sendRaw` and renders through an object URL).
- **UI** (`app.js` / `index.html`): an **Images** card at the bottom of the team
  detail page (with an "Images" side-nav jump link) — thumbnail grid, per-image
  caption (autosaved on a debounce, `scheduleImageCaptionSave`), upload via a
  hidden file input, and delete. **Hidden for simple-signup templates**
  (`applySimpleSignupMode`).

## Discord bot (current)

- **What it is** (`027_discord.sql`): a separate Go binary (`backend/cmd/bot`,
  built into the same image and run via the `bot` compose **profile**) that
  connects out to the Discord gateway with `bwmarrin/discordgo`. It shares the
  database (same stores) but exposes **no inbound port**. It registers the
  `/coreteam` slash command (plus two top-level aliases `/post` and `/signup`
  that dispatch to the same handlers as `/coreteam post` and `/coreteam signup`
  — see `botCommands` in `commands.go` and the `data.Name` switch in
  `onCommand`). `/coreteam` subcommands:
  - `link code:<code>` — links the invoking Discord user to an app account using
    a one-time code generated in the web UI.
  - `setup` — (Manage Channels) binds the current channel to one of the linked
    user's teams, or creates a new team. Shows a select menu; "Create a new team"
    opens a modal for the name.
  - `post` — (Manage Channels, a `/coreteam permissions` role, or server admin —
    `canPostTeamContent`, since the bound team belongs to whoever ran `setup`,
    not to every server member) posts the team's **overview** as a boxed embed: title (team name),
    a single dynamic schedule timestamp (`<t:unix:F>`/`<t:unix:R>`, shown in each
    viewer's own timezone — no more per-tz list). The **run date is locked at
    first post time**: `handlePost` computes the next-run instant once, shows it,
    and stores it as `discord_posts.run_at` (see below); every re-render
    (`renderPostUpdate` → `GetPostRunAt` → `BuildPost`'s `runAtUnix`) reuses that
    fixed value instead of recomputing from the (possibly changed) team schedule,
    so the advertised date never drifts — and once that run is **past**, the "Next
    run" line is dropped entirely rather than rolling forward to the next
    occurrence. (Posts with no concrete schedule store a NULL `run_at`/`runAtUnix`
    0, so `BuildPost` falls back to the live next-run computation, then the plain
    day/time text.) Then the roster grouped by role with
    abbreviated gear (Markdown lines, one player each, RSVP icon beside the name;
    each role header shows a `(filled/total)` count, where a slot is "filled" when
    someone is covering it — an assigned player who hasn't declined, or any slot a
    filler took; an open slot, or an assigned player who marked "not coming" with
    no filler yet, still needs a signup). Lines are in slot order but **don't show
    slot numbers** — players go by name, and the role headers carry the counts.
    (The pre-made run post still numbers its roster, so `formatGroupings` takes a
    `showSlotNumbers` flag: `BuildPost` passes `false`, `BuildPremadePost` `true`.)
    A slot with neither a player nor a handle still falls back to its `Slot N`
    *name* (`who` / `exportSlotName`), so it isn't a nameless line. Each
    player's name is the **resolved Discord display name** for their handle:
    ID/mention handles — `<@id>`, `<@!id>`, a bare numeric id, or an `@id` (an
    `@` before a numeric id) — are looked up live (guild nick → global name →
    username, cached in `handleNameCache`, resolved by `resolveRosterNames` /
    `discordIDFromHandle`), and plain `@username` text handles are shown as the
    username (minus the `@`). A failed live lookup is logged and falls back to the
    raw handle.
    a **Fill list** section, and groupings. Carries a button row
    (**✅ Coming**, **❌ Not Coming** (RSVP), **Build Details**, **🛡️
    Manage**) plus a
    **signup dropdown** (`post_fill_select`) whenever the roster has any fillable
    slots (open slots, or slots whose assigned player marked themselves **not
    coming**). Built by `discordfmt.BuildPost`; the bot wraps the parts in the
    embed and attaches the controls via `postComponents(team, fills, marks,
    locked)`. Once the locked run time has **passed** (`postLocked(runAtUnix)`,
    from the same locked `run_at`), signups **close**: the RSVP buttons and the
    signup dropdown render **disabled** (the dropdown's placeholder becomes
    "Signups are closed — this run has started"), while **Build Details**
    and **Manage** stay active (Manage is a generic entry point, so it opens
    regardless and marks the actions signups have closed for). The `handleRSVP` /
    `handlePostFill` / manage-RSVP handlers also re-check
    `postSignupsClosed` server-side, so a stale client that still shows enabled
    controls can't record a late signup — the interaction just re-renders the
    post into its locked state.
  - `recruit` — posts a team's **recruitment post** as an embed (the team's
    free-form `signup_post` body, or a default prompt) with a single **I'm
    Interested** button. Pressing it starts an interactive **DM intake flow**
    (see Member pool below). Built by `handleSignupPost` / `signupComponents`.
    Does **not** require the channel to be bound: if this channel is bound to a
    team it recruits for that team (gated by `canPostTeamContent`, same bar as
    `post`); otherwise it shows the runner an ephemeral
    picker of their (non-premade) teams (`recruit_select` → `handleRecruitSelect`)
    and posts for the chosen one. The team id is encoded on the button
    (`signup_join:<teamID>`) so the intake works in unbound channels;
    `signupJoinTeamID` falls back to the channel binding for older bare-id posts.
    (Formerly named `signup`; the command's internal `signup_*` component custom
    IDs and `signup_post` column are unchanged.)
  - `signup` — posts a one-off **pre-made trial run** (see "Pre-made trial runs"
    below). Implemented in `backend/cmd/bot/premade.go`. (Formerly named
    `premade`; the internal `premade_*` custom IDs and tables are unchanged.)
  - `roll` — posts a **randomly chosen ESO trial** as a boxed embed (trial name +
    its bosses) with a single **Re-roll** button that re-picks in place. The post
    is public, but **only the poster can re-roll**: their Discord ID is encoded in
    the button's custom ID (`roll_reroll:<id>`) and checked on press (others get
    an ephemeral notice). The pool is every group in `models.EncounterNameGroups`
    except `General`. Needs no team binding. Implemented in
    `backend/cmd/bot/roll.go` (`handleRoll` / `handleRollReroll`).
  - `login` — posts a public message linking to the web app (`APP_BASE_URL`).
    Replies ephemerally if `APP_BASE_URL` is unconfigured (`handleLogin`).
  - `status` / `unset` — show / remove the channel's team binding.
  - `permissions add|remove|list` — (Manage Server) manages the per-guild set of
    Discord roles allowed to use a signup run's restricted buttons (**Edit run** /
    **Delete run**) and the overview post's **Manage** button. Stored
    in `discord_edit_roles` (keyed by `guild_id`,
    `role_id`); read by `hasDesignatedEditRole`, via `canPressRestricted` (runs)
    and `canActAsRunAdmin` (posts). A subcommand **group** dispatched in
    `onCommand` to `handlePermissions`. Regardless of the list, each run's
    original poster and server admins can always edit/delete.
  - `actionlog set|off|status` — (Manage Server) designates the channel this
    guild mirrors signup activity to (see "Action log" below). Stored in
    `discord_action_log_channels` (keyed by `guild_id`, so one channel per
    server); a subcommand **group** dispatched in `onCommand` to
    `handleActionLog` (`backend/cmd/bot/actionlog.go`). `set` writes the row and
    then posts a confirmation in the chosen channel — that post doubles as a
    permission check, and a failure warns the runner the log would be silent.
  - `help` — DMs the runner a **command guide** (`backend/cmd/bot/help.go`): an
    overview embed (intro, the web app link from `APP_BASE_URL`, an "add me to
    your server" link from `BOT_INVITE_URL` — the Discord authorization URL for
    the bot's own application — a "questions or feedback" invite to the
    project's Discord from `SUPPORT_DISCORD_URL`, plus "report a
    bug"/"source code" links built from `REPO_URL`, default
    `https://github.com/greeneca/core-team-builder`) and a one-line summary of
    every command, followed by a select menu (`help_select` → `handleHelpSelect`)
    that renders any command's full detail in place. Falls back to an ephemeral
    reply with the same guide when the user's DMs are closed (`handleHelp`).
  - **Flows in DMs** (`backend/cmd/bot/post_dm.go`) — the post's two multi-step
    buttons, **Build Details** and **Manage**, run in the presser's DMs rather
    than in an ephemeral reply, so the conversation persists and browsing a roster
    doesn't litter the trial channel. Discord still needs the press answered
    within 3s and a DM isn't an interaction response, so `openFlowInDM`
    acknowledges with a **deferred message update** — invisible, and safe only
    because these flows never edit the post *through* the interaction (they call
    `refreshPostMessage` instead) — then sends the DM. A user with DMs closed
    can't be reached, so the same step goes out as an **ephemeral follow-up** and
    the flow continues there; from step two on the paths are identical, since
    `updateFlowStep` just rewrites whichever message the control sits on. One-shot
    **rejections and load errors stay ephemeral** rather than becoming DMs.
    A DM interaction carries no guild and its channel is the DM, so the post's
    guild/channel/message travel in the follow-up custom IDs as a `postOrigin`
    (`encode`/`parsePostOrigin`); three snowflakes plus a prefix and arguments fit
    inside Discord's 100-character custom-ID limit.
  - **Build Details** button (`get_my_details` — the ID predates the rename from
    "Get My Build Details", and is kept so already-posted buttons keep routing;
    `backend/cmd/bot/post_details.go`) → matches the presser to a
    roster slot (by Discord ID/mention in `players.discord_handle`, else
    case-insensitive username/global name); if no handle matches, it falls back to
    the open slot the user signed up to fill on this post (`fillSignupPlayer` over
    `discord_post_fills`), so fillers get their build too.
    DMs them their build as a **boxed embed** (title + description) with underlined per-data-type headers
    (`discordfmt.PlayerDetail` returns `(title, description)`), with the picker
    below attached to that same DM (see "Flows in DMs"). Order: Player, Class & Race, Build, then one
    section per encounter (the encounter-name header is omitted when there's only
    one), and finally a **Requirements** section holding **Self-Required (after
    group buffs)** (penetration + crit damage) and, when the team doesn't cover
    them group-wide, a **Self Buffs** list of the self-providable Major/Minor buffs
    each player must bring themselves (`BUFFS` entries flagged `selfBuff: true` in
    `data.js`).
  - **Build-details picker**
    (`post_details_pick:<guildID>:<channelID>:<messageID>:<ownSlot>`,
    `handleDetailsPick`) → the select attached to that DM, for looking up **any**
    slot's build.
    Open to everyone who can see the post (which already lists the roster with
    abbreviated gear), and it's the whole answer for a presser with no slot of
    their own — no handle match, or on the general fill list — instead of the
    dead-end note they used to get, so a prospective filler can read what an open
    slot expects before signing up. `detailsSlotOptions` therefore lists **all**
    slots, open ones included ("Open slot N"), capped at Discord's 25-option
    limit and marking the presser's own slot. Each pick **rewrites the same DM**
    in place (embed + picker), so looking through several players doesn't fill the
    conversation with copies; the trade-off is that only the most recent build
    stays on screen. The presser's own slot rides in the custom ID (`0` = none) to
    stay marked across re-renders — the DM isn't the post, so `fillSignupPlayer`
    can't be re-run to re-derive it. Nothing here touches signups, so unlike the
    RSVP/fill controls it has no `postLocked` gate.
  - **✅ Coming / ❌ Not Coming** buttons → record the presser's attendance for
    that specific post (`discord_rsvps`, keyed by message ID), then edit the post
    in place. Re-rendering runs in **two passes** (`renderPostUpdate` =
    `renderPostUpdateFast` + `renderPostUpdateFull`) so the presser's change shows
    instantly without risking Discord's 3-second deadline: the **fast pass**
    rebuilds from DB state using only **cached** display names
    (`rosterNamesFromCache` — no REST) and delivers the change as the
    interaction's in-place `InteractionResponseUpdateMessage` (its
    acknowledgement); the **full pass** then resolves names over REST
    (`resolveRosterNames`, a fan-out that alone can exceed the deadline on a cold
    cache), re-reads the roster/fills (picking up side effects like a displaced
    filler), and edits the post again via the webhook edit
    (`InteractionResponseEdit`). `handleRSVP` runs its slow best-effort side
    effects (fill-list DMs) **between** the two passes so they don't delay the
    acknowledgement. A fast-pass build failure means the interaction isn't
    acknowledged yet, so callers fall back to a fresh `ephemeral` notice. The post
    is fully re-rendered
    so each responder's status shows as a **✅/❌ icon beside their name** in the
    roster (matched to a slot by Discord ID/handle; no-response shows 🟡). The
    roster is plain Markdown (not a code block) so the icons render; there is no
    separate Attendance list, and responders who don't match a roster slot are
    omitted. A user has one RSVP per post; pressing the other button switches it.
    Re-posting starts a fresh tally.
  - **Signup dropdown** (`post_fill_select`, `handlePostFill`) → lets anyone sign
    up to cover a **fillable slot** or join the general **fill list**. A slot is
    fillable when it's **open** (a roster slot with no `discord_handle`) or its
    assigned player marked themselves **not coming** (RSVP ❌, an "absent" slot —
    `isFillableSlot` checks the live roster + RSVP marks). Options list each
    fillable, unclaimed slot (absent slots labelled "Fill for <name>") plus
    **Join the fill list** and **Remove my signup**; the dropdown is **always
    shown** (even on a fully staffed post) so people can volunteer as backups when
    no slot is open. Users already on the roster (matched
    via `matchPlayer`) are blocked from filling a slot or joining the fill list
    (they don't need to). Picking a slot stores a row in `discord_post_fills`
    (validated against the live roster + RSVPs; a taken slot returns
    `ErrSlotTaken`); a filled slot then renders the filler's name with a
    `` `fill` `` tag (or `` `fill for <name>` `` when covering an absent player)
    and an **automatic ✅** (signing up to fill counts as coming, independent of
    RSVPs). Fill-list backups appear in the **Fill list** section. A user holds at
    most one signup per post, so each choice replaces the prior one; the post is
    re-rendered in place via `renderPostUpdate` (shared with the RSVP buttons). No
    account link is required (like RSVPs).
  - **Manage** button (`post_manage`, `backend/cmd/bot/post_manage.go`)
    → the run admin's entry point for acting on the post rather than on their own
    attendance. Access is `canActAsRunAdmin` — `canPressRestricted` minus its
    owner check, since a `/coreteam post` overview records no poster: a Discord
    server admin (Manage Server / Administrator) or a member holding a role
    designated via `/coreteam permissions`. The button is shown to everyone
    (Discord can't hide a button per-user) and unauthorized pressers get an
    ephemeral rejection, matching **Edit run** — rejections stay in the channel
    rather than becoming a DM, since they're one-shot answers. Pressing it DMs an
    **action menu** (`postManageActions`, `post_manage_action`); **adding a manage
    action means adding an option there plus a case in
    `handlePostManageAction`** — the button, the permission gate and the routing
    don't change. Discord can't disable an individual select option, so an action
    that isn't currently available stays listed with a description saying why and
    its handler rejects it too. The gate is re-checked at **every** step, so a
    revoked role takes effect mid-flow; that matters more here than it would for
    an ephemeral, because a Manage DM sticks around and its buttons keep working
    until something says otherwise. The button press reads the interaction's
    member (`canActAsRunAdmin`); the DM steps have no member, so they re-derive
    the same bar over REST (`canActAsRunAdminInGuild`:
    `Session.UserChannelPermissions` against the post's channel for
    Administrator/Manage Server, then `GuildMember` roles against
    `discord_edit_roles`).
  - **RSVP for a player** (the one manage action today) → lets an admin answer
    for someone who can't (or didn't) press the buttons themselves. Two more
    steps in the same DM: a picker of the roster players **with a
    `discord_handle` set** (each option showing its current response), then
    **Coming** / **Not Coming**. Because the flow acts from its own DM — the
    interaction's message is *that*, not the post — the `postOrigin` and the
    chosen slot ride along in the follow-up controls' custom IDs, and the post is
    refreshed by editing it directly (`refreshPostMessage`) rather than through
    the interaction response. The action-log actor comes from
    `postManageActor` (a REST nickname lookup) rather than
    `interactionDisplayName`, which has no member to read in a DM.
    `postRSVPTarget` resolves the slot's handle to the identity to record under
    (mirroring `matchPlayer` in reverse, so the row always maps back to the slot);
    a text handle matching nobody in the server falls back to a synthetic
    `n:<name>` id (the premade convention), which `clearRivalSlotRSVPs` keeps from
    coexisting with the player's own row and `pingPostAttendees` skips as
    non-mentionable. The result is otherwise indistinguishable from a self-press:
    same `discord_rsvps` row, same ✅/❌ mark, same side effects below, and the
    player can override it by pressing the buttons themselves.
  - **Returning player reclaims their slot**: when a roster player is marked **✅
    Coming** and someone had signed up to fill their slot while they were out,
    `displaceFillerForReturningPlayer` moves that filler to the fill list
    (`DiscordStore.MoveFillToList`, slot → `PostFillList`) and DMs them that
    they've been bumped to backup (`dmFillerDisplaced`). Best-effort: failures are
    logged and never block the RSVP or post refresh.
  - **Slot opens for backups**: when a roster player is marked **❌ Not Coming**,
    `notifyFillListOfOpening` DMs everyone on the general fill list that their
    slot opened so they can sign up from the post (`dmFillListOpening`). Skipped
    when that player isn't on the roster or the slot already has a filler.
    Best-effort (logged only). Both side effects are keyed to the player the RSVP
    is *for*, so they behave the same whether the player pressed the button or an
    admin did it for them.
  - **Post links in DMs**: notification DMs (`dmFillerDisplaced`,
    `dmFillListOpening`, premade `dmPromoted`) and the premade `/coreteam signup`
    final confirmation DM append a Discord jump link back to the post via
    `messageURL`/`postLinkSuffix`. The link is omitted when the channel/message
    aren't known so the message still reads cleanly.
- **"Posted by" footer**: both the `/coreteam post` overview and the premade
  `/coreteam signup` run post carry a Discord **embed footer** ("Posted by
  <name>") noting who posted. The overview uses the poster's server nickname when
  known (`interactionDisplayName` → `i.Member.Nick`, else global name/username),
  preserved across RSVP/fill updates by carrying the existing embed footer
  forward in `renderPostUpdate`; the run post resolves it from the run's
  `created_by` via `DiscordStore.GetLink` (`premadePoster`), so it survives the
  DB-driven re-renders too.
- **Account linking**: `users.discord_user_id` (unique) / `discord_username` link
  an app account to a Discord identity. The web UI ("Link Discord" topbar button,
  `#discord-modal`) calls `POST /api/discord/link-code` to mint a short,
  single-use code stored **only as a SHA-256 hash** in `discord_link_codes`
  (15-min TTL, mirrors `password_resets`); the bot's `/coreteam link` consumes it
  (`DiscordStore.ConsumeLinkCode` → `LinkUser`). `GET`/`DELETE /api/discord/link`
  report/clear the link. The hourly `startTokenCleanup` sweep also prunes expired
  link codes. **Note**: accounts created via "Sign in with Discord" (see the auth
  section) already have `discord_user_id` set, so they skip the link-code step
  entirely; the code flow remains for password accounts that want to link.
- **Channel bindings**: `discord_channels` maps `channel_id` → `team_id` (upsert;
  `DiscordStore.BindChannel`/`GetChannelTeam`/`UnbindChannel`).
- **RSVPs**: `discord_rsvps` (`028_discord_rsvps.sql`) stores one row per
  `(message_id, discord_user_id)` with a `'yes'`/`'no'` status
  (`DiscordStore.SetRSVP`/`ListRSVPs`/`DeleteRSVP`). Both the responder's
  **username** and
  **global name** are captured (`discord_global_name` added in
  `050_discord_rsvp_global_name.sql`) so `rsvpMarks` can match an RSVP back to a
  roster slot whose `discord_handle` is set to either form — mirroring the live
  user the "Build Details" button sees. (Storing only the display name
  meant a handle set to the username never got a ✅.) `discord_user_id` is
  normally a real snowflake, but an admin RSVPing for a roster handle that
  matches nobody in the server writes a synthetic `n:<name>` id (see "RSVP for a
  player" above) — treat the column as an opaque identity key, not a mentionable
  user id.
- **Post fill signups**: `discord_post_fills` (`046_discord_post_fills.sql`)
  stores one row per `(message_id, discord_user_id)` with a `slot` (`0` =
  `models.PostFillList` general fill list; `> 0` = a specific open roster slot,
  unique per message via a partial index). Backs the post's signup dropdown
  (`DiscordStore.ClaimFill`/`LeaveFill`/`ListFills`); like RSVPs it's keyed by
  message ID so re-posting starts fresh.
- **Posted overviews (pre-run ping + RSVP reminder)**: `discord_posts`
  (`049_discord_posts.sql`, `053_discord_posts_rsvp_reminder.sql`) tracks each
  `/coreteam post` overview by `message_id` with its `channel_id`, the discussion
  `thread_id` opened off it, the computed `run_at` (next-run time **locked at
  first post time** — `RecordPost` COALESCEs on conflict so it never moves, and
  `GetPostRunAt` reads it back for both the scheduler and the embed's locked date;
  `NULL` when there's no concrete schedule, so neither fires),
  `pinged_at`, and `reminded_at`. The bot opens the thread on post; the scheduler
  then does two things off `run_at`:
  - **~48 h before** (`DueReminders`/`MarkPostReminded` →
    `remindPostNonResponders`): nudges the **assigned roster members who haven't
    RSVP'd** yet, mentioning everyone whose stored handle resolves to a Discord
    user (via `resolveHandleID`, which searches the guild for `@username`
    handles) and naming anyone unresolvable. Lands in the thread if present, else
    the channel. Fires once (catch-up safe; also fires immediately when a post is
    created inside the 48 h window), and is marked done even on failure.
  - **~15 min before** (`DuePostPings`/`MarkPostPinged`): pings everyone who
    RSVP'd `yes` or signed up to fill, in the thread.
  Both scheduled actions first check the tracked message still exists
  (`postRemoved` → `session.ChannelMessage`, 404 = gone): if the overview post
  was **deleted**, they send nothing and call `MarkPostGone` (sets both
  `pinged_at` and `reminded_at`) so neither the reminder nor the ping fires
  again.
  (`DiscordStore.RecordPost`/`SetPostThread`.) Keyed by message ID so re-posting
  starts fresh.
- **Post refresh on any active-roster/team change** (`061_…`, `062_post_refresh_on_any_active_change.sql`):
  a posted overview renders the team's *active* roster, so changing it must
  update posts for runs that haven't started. A trigger on
  `teams.active_roster_id` (fires on activate **and** on delete-promotion, only
  when the value really changes) sets `discord_posts.refresh_requested_at` for
  the team's posts with `run_at > now()` (team found via the channel binding).
  The scheduler's `refreshPostsTick` (`DuePostRefreshes`) re-renders each with
  `refreshPostMessage` (RSVPs, fills, and the footer are kept), then
  `ClearPostRefresh` — a compare-and-clear on the request time, so a change that
  lands mid-render is picked up next pass. A deleted message is marked gone; other
  failures retry after 5 min. Already-started runs are never touched. Note: fills
  are keyed by roster *slot*, so a fill on a slot stays on that slot number.
  `062` widened the marking beyond the switch itself: triggers on `teams` (any real
  change besides `updated_at`) and on `rosters`/`players`/`encounters`/
  `encounter_loadouts`/`groupings`/`grouping_groups`/`grouping_members` (only rows
  of the team's **active** roster) mark upcoming posts. Edits to a non-active roster
  mark nothing.

- **Auto post / auto delete** (`060_team_auto_post.sql`, `models/auto_post.go`,
  `handlers/auto_post.go`, `cmd/bot/autopost.go`): two opt-in features set on the
  **Configure page → Features** (hidden for templates). They live in their own
  table `team_auto_post` (one row per team, created on first save) and save
  through `GET`/`PUT /api/teams/{id}/auto-post`, **not** the team autosave
  (the Configure page's change handler skips `#auto-post-settings`). Durations
  are stored in **minutes** (60–43200, i.e. 1 hour–30 days; CHECK-backed) and
  the UI shows them as hours or days.
  - **Auto post**: the scheduler (`autoPostTick`) posts the `/coreteam post`
    overview in the chosen channel `auto_post_lead_minutes` before the next run
    (`autoPostDue`: inside the lead window, before the run starts, and not
    already posted for that run — `auto_posted_run_at` records the run instant,
    set *before* the thread is opened so a failure can't double-post). The post
    goes through the same embed/components/thread flow as the command
    (`trackPostThread`), footer "Posted by auto post". A failed send is retried
    after 5 min (`autoPostRetryAt`, in memory). The chosen channel must be bound
    to the team: checked on save **and** by the scheduler's join on
    `discord_channels.team_id`, so a channel re-bound to another team stops
    posting. The dropdown is the team's bound channels; `discord_channels.channel_name`
    is stored by `/coreteam setup` and backfilled at bot start.
  - **Auto delete**: `autoDeleteTick` deletes a tracked post and its thread
    `auto_delete_delay_minutes` after its `run_at` (post → team via its channel's
    binding), then sets `discord_posts.auto_deleted_at` (and `MarkPostGone`).
    Only posts less than 24 h past due are picked up, so enabling the feature
    never sweeps away old posts. Failures (missing Manage Messages/Threads) are
    logged and not retried.

- **Action log**: `discord_action_log_channels` (`058_discord_action_log.sql`)
  holds one row per guild — the channel that server mirrors signup activity to
  (no row = logging off; `DiscordStore.SetActionLogChannel`/
  `GetActionLogChannel`/`ClearActionLogChannel`). Everything lives in
  `backend/cmd/bot/actionlog.go`: `logAction` looks up the guild's channel and
  posts an embed titled with the post — hyperlinked to it, which is the entry's
  only link — over a single "**who** did what" line;
  `logRunAction` (pre-made runs, using the run's own guild/channel/message so it
  works from the DM edit flow too) and `logPostAction` (`/coreteam post`
  overviews, taking the title off the post's own embed) are the two wrappers
  call sites use. Logged actions: signing up for a slot or role, switching
  slot/role, un-signing, joining a waitlist, going tentative, both RSVP buttons,
  an admin RSVPing on a player's behalf ("RSVP'd **Coming** on behalf of
  **…**"), the overview's fill dropdown (fill a slot / join the fill list /
  remove a signup), and the editor actions behind **Edit run** (signing up another
  player, removing a signup, deleting the run — the delete entries' titles
  aren't linked, since the post is gone). Every call site logs **after** the interaction
  has been acknowledged and re-rendered, and every failure (lookup or delivery)
  is logged to stderr only — the action log must never delay or break the action
  it records.
- **Label data (codegen)**: the bot formats posts using
  `backend/internal/discordfmt` (`BuildPost` for the overview embed + `PlayerDetail`
  for the build-details DM, plus the GROUP-source half of `computePenCoverage` /
  `computeCritCoverage` for the DM's self-required pen/crit and the missing
  self-buffs list), which reads
  labels/abbreviations and the crit/pen coverage tables from
  `backend/internal/esoref`. `esoref/data_gen.go` is **code-generated** from the
  frontend's single-source data (`frontend/js/gear-skills.js` + `data.js`) by
  `tools/gen-esoref/gen.js` — it emits the label maps plus the structured
  `CritGroupSources` / `PenGroupSources` / `PenExtraSources` / `Buffs` tables and
  the `CritCap` / `CritBase` / `PenTarget` / … constants (types are hand-written
  in `esoref/pencrit.go`). Run `node tools/gen-esoref/gen.js` (or `go generate
  ./internal/esoref`) whenever that frontend data changes, then commit the result.
- **Config**: `DISCORD_BOT_TOKEN` (required to run the bot), optional
  `DISCORD_APP_ID` and `DISCORD_GUILD_ID` (set the guild ID for instant,
  dev-friendly command registration; empty = global), and `APP_BASE_URL` (the
  public web-app URL the bot links to when inviting a finished signup to sign in;
  stored as `bot.appBaseURL`). Loaded in `config.go`
  (`Config.Discord`), wired via `docker-compose.yml` + `.env`. Run the bot with
  `docker compose --profile bot up`. See `docs/DEPLOYMENT.md` for the Discord
  developer-portal setup (create app + bot, invite with the `bot` and
  `applications.commands` scopes). "Sign in with Discord" is a **separate,
  server-side** feature configured with `DISCORD_CLIENT_ID` /
  `DISCORD_CLIENT_SECRET` / `DISCORD_OAUTH_REDIRECT_URL` (`config.DiscordOAuth`,
  used by `cmd/server`, not the bot).

## Pre-made trial runs (current)

A **pre-made trial run** is a one-off, scheduled event built from a team that has
the `pre_made` flag on (see "Pre-made trial run" under Teams). Tables in
`036_premade_runs.sql`; store in `backend/internal/models/premade.go`
(`PremadeStore`); bot flow + scheduler in `backend/cmd/bot/premade.go` and
`backend/cmd/bot/scheduler.go`.

- **Command** (`/coreteam signup`, `handlePremade`): resolves the runner's
  **linked** app account (`GetUserByDiscordID`), confirms they have at least one
  **runnable template** here (`listRunnablePremadeTeams` = owned/editable
  pre-made teams **plus** templates published to this guild), then opens a **DM
  conversation** (the slash command itself only replies "check your DMs"). The
  conversation lives in `backend/cmd/bot/premade_dm.go`, driven by gateway DM
  messages (`onMessageCreate`) plus one component select for the one-time
  timezone pick. State is persisted per Discord user in `premade_signup_sessions`
  (`040_dm_signup.sql`) so a half-finished signup survives a bot restart; the
  `step` column names the awaited answer: **team** (reply a number when >1
  runnable) → **tz** (timezone select, only when `users.timezone` is unset —
  reuses the intake's `signupTimezones`/`tzOffsetLabel`, then remembered; users
  can change it later with `/coreteam timezone`) →
  **title** (free text) → **when** (free-text date/time parsed by
  `github.com/olebedev/when` in the user's zone; `parseWhen`/`normalizeMilitaryTime`
  also handles `2100`-style military times) → **confirm** ("yes" or send a new
  time) → **body** (free-text post-body override, or "skip" for the template
  default). On confirm, `finishPremadeDM` re-checks owner/editor **or**
  published-to-guild, creates the run, and posts the announcement publicly in the
  originating channel via `ChannelMessageSendComplex`. Requires the privileged
  **MESSAGE CONTENT** intent (see `cmd/bot/main.go`).
- **Post** (`discordfmt.BuildPremadePost`): title + a single `<t:unix:F>`/`:R`
  schedule timestamp + the run's body (`premade_runs.post_override` when set,
  else the team's `premade_post`) + a per-slot roster showing
  each slot's name/role/class and either the claimant's mention or "open". Each
  role header shows a `(claimed/total)` signup count so it's easy to see how many
  slots are still open. The claimant name stored at signup (`discord_username`,
  rendered by `claimantDisplay`) is captured via `interactionDisplayName(i)`, so
  it prefers the presser's **server nickname** (`i.Member.Nick`), then global
  name, then username. The same applies to post fills (`ClaimFill`) and waitlist
  joins.
  Controls (`premadeComponents`): usually a single **consolidated signup
  dropdown** (`premade_signup` → `handlePremadeSignup`, options built by
  `premadeSignupOptions`) whose values are prefixed so one menu does everything —
  `slot:<n>` claim a specific open slot (advanced mode), `role:<key>` sign up by
  role (simple mode: claims the first open matching slot, or **auto-waitlists**
  when the role is full and the waitlist is on, notifying the presser),
  `wait:<key>` join a full role's waitlist, and `tent:<key>` mark **tentative
  ("maybe")**. Advanced mode also keeps a **details** select listing all slots
  (`premade_details`). **Exceptions** by simple-signup style (see Teams):
  `simple_signup_style='buttons'` instead renders one **color-coded button per
  role** (`premadeRoleButtonRows`; custom ID `premade_srole_<key>` →
  `handlePremadeSignupRoleButton`, which calls the same `signupByRole` as the
  dropdown's `role:` option) grouped 5-per-row, with tentative moved to a
  separate **Maybe** button (`premade_tentative` → `handlePremadeTentative`); a
  full role with no waitlist shows a disabled "— full" button, and a disabled
  "Signups are closed" button (`premade_signup_closed`) shows when nothing is
  actionable. `simple_signup_style='ephemeral'` renders a single green **Sign
  up** button (`premadeSignupButtonRow` → `premade_signup_open` →
  `handlePremadeSignupOpen`) that opens the **same consolidated dropdown
  privately (ephemerally)** for the presser; that private dropdown's custom ID is
  `premade_esignup_<runID>` (→ `handlePremadeEphemeralSignup`, which shares
  `dispatchPremadeSignupChoice` with the on-post dropdown). Because the private
  dropdown isn't on the post, its signup helpers detect the detached interaction
  (`premadeSignupIsDetached`) and edit the post **out of band**
  (`commitDetachedPremadeSignup` → `refreshPremadePostMessage`). A plain signup
  then **auto-dismisses** the ephemeral picker (`dismissEphemeral`: deferred
  message update + `InteractionResponseDelete`), since the refreshed post already
  reflects the change; only a notice (e.g. a waitlist message) keeps the message,
  shown via `updateEphemeral`. The final button row (`premadeActionRow(showMaybe)`) has the
  simple-`buttons` **Maybe** button (when `showMaybe`), **Un-Sign**
  (`premade_leave`, clears slot/waitlist/tentative) and **Edit run**
  (`premade_edit`). A user is only ever in one of signup / waitlist / tentative at
  a time; each path clears the others (a freed slot is backfilled from its role's
  waitlist via `promoteFreedSlot`). Deleting a run and signing up another player
  both live behind the "Edit run" DM menu (see below). Older posts may still carry
  the legacy `premade_claim` / `premade_wait` selects and a standalone **Delete
  run** button (`premade_delete`); their handlers (`handlePremadeClaim`,
  `handlePremadeWaitlist`, `handlePremadeDelete`) remain so those posts keep
  working. Tentative players are stored in `premade_tentative`
  (`054_premade_tentative.sql`; `JoinTentative`/`LeaveTentative`/`ListTentative`),
  rendered in a "Tentative (maybe)" post section, and pinged ~15 min before the
  run alongside signups (`tagRunSignups`).
- **Edit** (`premade_edit` → `handlePremadeEdit`, `cmd/bot/premade_edit.go`):
  visible to everyone but gated by `canPressRestricted` — the run's **original
  poster** (matched by Discord ID; no linked web account needed), a member
  holding a **role designated for the guild** (`discord_edit_roles`, managed via
  `/coreteam permissions`), or a **server admin** (Manage Server / Administrator).
  The editor needn't be linked: `handlePremadeEdit` resolves their app user via
  `appUserIDFor` (0 when unlinked), and the session's `app_user_id` is nullable
  (`052_discord_edit_roles.sql`). It opens a DM and reuses the
  `premade_signup_sessions` row in
  **edit mode** (`mode='edit'`, `run_id` set; `041_premade_run_edit.sql`) to walk
  a field menu (`premade_edit_field`): **Title** / **Date & time** / **Description**
  / **Sign up a player** / **Remove a signup** / **Delete run** / **Done**. Each title/when/body change
  calls `PremadeStore.UpdateRun` and re-renders the posted announcement in place
  via `refreshPremadePostMessage` (`ChannelMessageEditComplex`), then re-shows
  the menu so several fields can be edited in one sitting. **Delete run** calls
  `cleanupRun` (tears down the post and thread, marks the run cleaned up) then
  ends the session. **Sign up a player** starts a three-step sub-conversation:
  (1) `edit_signup_name` — the editor types a Discord name; the bot searches
  the guild in two passes: first `GuildMembersSearch` called with the
  lowercased query (Discord prefix-only API, fast; lowercasing ensures
  case-insensitive behavior regardless of Discord's implementation) then, if
  fewer than 9 matches were found, `GuildMembers` (up to 1000 members fetched
  locally and filtered with case-insensitive `strings.Contains`)
  — the two-pass approach ensures non-prefix partial queries (e.g. `"ohn"` →
  `"Johnny"`) still find the right person.   The session always stays at `edit_signup_name` so the editor can type a new
  name at any time to run a fresh search — even after results are shown. A
  select is presented with up to 9 matched members (or an empty list) plus an
  "add as-is" option for names with no Discord account. The typed text is
  parked in `signup_user_name` on the session (`047_premade_signup_target.sql`);
  both `edit_signup_name` and `edit_signup_pick` steps route text to the search
  handler so there is no dead end;
  (2) `edit_signup_pick` (`handlePremadeEditSignupPick`) — the editor picks a
  member or "raw"; the resolved name is saved in the session and the DM message
  updates to a `premade_edit_signup_slot` slot/role picker; (3)
  `edit_signup_slot` (`handlePremadeEditSignupSlot`) — the editor picks a slot
  (specific mode) or role (simple mode, first open matching slot); the bot calls
  `ClaimSlot` using the target's Discord user ID or a synthetic `"n:<name>"` ID
  for free-typed names (keeping it distinct from real Discord IDs), compacts
  simple signups if needed, refreshes the post, and loops back to the field menu.
  **Remove a signup** (`promptRemoveSignup` → `premade_edit_remove` →
  `handlePremadeEditRemoveSignup`) lists the run's current claimants (by name +
  slot/role) followed by its tentative ("maybe") entries. Option values are
  prefixed (`premadeEditRemoveSlotPrefix` / `premadeEditRemoveTentPrefix`) so the
  handler knows which list a pick came from; an unprefixed value is treated as a
  claimant so pickers sent before maybes were removable still work, and the list
  is capped at Discord's 25 options. Picking a claimant (`removeSlotClaim`)
  releases that slot via `LeaveSlot` (keyed by the signup's `discord_user_id`,
  including the synthetic `"n:<name>"`), clears any waitlist entry, promotes a
  waitlister into the freed slot when enabled (`promoteFreedSlot`), and compacts
  simple signups — mirroring a player's own **Un-Sign**. Picking a maybe
  (`removeTentativeEntry`) just drops the row via `LeaveTentative`, since
  tentative entries hold no slot. Either way the post is refreshed, the action is
  logged, and the flow loops back to the field menu. With nothing to remove it
  says so and re-shows the menu.
- **Delete** (`premade_delete` → `handlePremadeDelete`, `cmd/bot/premade_edit.go`):
  kept for backward compatibility with posts made before the "Delete run" option
  moved into the Edit DM menu. Gated by `canPressRestricted` (poster / designated
  guild role / server admin; unauthorized pressers get an ephemeral rejection).
  Calls `cleanupRun` (deletes the post and thread, marks the run cleaned up via
  `MarkCleanedUp`) so it's no longer active.
- **Cancel** (`isCancel` in `cmd/bot/premade_dm.go`): typing a cancel word
  (cancel / stop / quit / abort / exit / nevermind) in the DM aborts whatever
  conversation is active. `onMessageCreate` checks it before the step switch, so
  it works at any step of both the create and edit flows — it deletes the
  session and confirms (nothing is posted or changed).
- **Simple signup** (`teams.simple_signup`, see Teams above): when on, the post
  hides class/gear (`premadeRosterLines`) and drops the **details** select;
  signing up lists **roles** with open counts and takes the first open matching
  slot (`signupByRole` → `firstOpenSlotForRole`, retrying on `ErrSlotTaken`), or
  auto-waitlists when the role is full and the waitlist is on. The signup UI
  depends on `simple_signup_style` (see Teams): the consolidated dropdown
  (`role:<key>` options from `premadeSignupOptions`), one color-coded role button
  each (`'buttons'`: `premadeRoleButtonRows` → `premade_srole_<key>`), or a single
  green **Sign up** button that opens that dropdown privately (`'ephemeral'`:
  `premadeSignupButtonRow` → `premade_signup_open` → `premade_esignup_<runID>`).
  After a leave, role switch, or un-sign the remaining claimants are packed into
  each role's lowest slots so empty slots sit at the bottom
  (`compactSimpleSignups` runs after any waitlist promotion, before the post is
  re-rendered).
- **Waitlist** (`teams.waitlist_enabled`, see Teams above): when on, the
  consolidated signup dropdown offers a `wait:<key>` option for each **full**
  role (and a `role:<key>` signup for a full role auto-waitlists), so joining
  queues the user (`signupWaitlist` → `JoinWaitlist`; clears any prior
  slot/tentative). The post shows a per-role "__Waitlist__" block
  (`premadeWaitlistLines`). When a slot frees up — on **leave**
  (`handlePremadeLeave`) or when a user **switches** slot (`handlePremadeSignup`)
  — the freed slot's role queue is auto-promoted via
  `promoteFreedSlot`→`PromoteToSlot` and the promotee is DM'd (`dmPromoted`). The
  15-min thread tags **claimed** and **tentative** players.
- **Tentative** (`premade_tentative`, `054_premade_tentative.sql`): the
  consolidated dropdown's `tent:<key>` option marks the presser as a "maybe" for a
  role (`signupTentative` → `JoinTentative`, clearing any slot/waitlist). They're
  listed in a "Tentative (maybe)" post section and pinged ~15 min before the run
  alongside signups. **Un-Sign** and any real signup/waitlist action clear the
  tentative entry (`LeaveTentative`).
- **Claims** (`PremadeStore.ClaimSlot`): per-slot, **one slot per user** —
  claiming releases the user's prior claim in the same transaction; the
  `(run_id, slot)` unique index locks a slot (a clash returns `ErrSlotTaken` →
  ephemeral "already taken"). **Leave** drops the claim. **Details** DMs that
  slot's `discordfmt.PlayerDetail` (ephemeral fallback if DMs are closed). Claim
  and leave re-render the post in place (`InteractionResponseUpdateMessage`).
- **Scheduler** (`runScheduler`, started as a goroutine from `cmd/bot/main.go`,
  tied to the shutdown context) — the bot's **only** time-based worker. It polls
  every `schedulerInterval` (60s, plus an immediate pass on startup):
  - **At post time** (`finishPremadeDM` → `createRunThread`): a discussion thread
    is created off the post (`MessageThreadStartComplex`) with an intro message
    inviting players to chat; the id is stored via `SetRunThread` (leaving
    `thread_started_at` NULL). Right after the intro, `postPositioningImages`
    uploads the active roster's fight-positioning images (with captions) into the
    thread via `ChannelMessageSendComplex` + `discordgo.File` (best-effort). See
    "Positioning images" below.
  - **15 min before** (`DueThreadRuns`): posts a message in that thread pinging
    every signup; `MarkThreadStarted` (records the ping ran). If the thread is
    somehow missing (older run, or post-time creation failed) it's created here as
    a fallback. First, though, `tagRunSignups` checks the post still exists
    (`postRemoved` → `session.ChannelMessage`, 404 = gone): if the original post
    was **deleted**, it skips the thread/ping entirely and marks the run cleaned
    up (`markRunCleanedUp`) so neither this ping nor the later cleanup revisits it.
  - **2 h after** (`DueCleanupRuns`): deletes the thread + post. The run is
    marked done (`markRunCleanedUp`) **only when the thread was actually
    removed** — if `cleanupRun` reports a non-404 failure (typically a 403
    missing Manage Threads), `cleaned_up_at` stays NULL so the run remains due.
    Instead of retrying every tick forever, `recordCleanupFailure` bumps
    `cleanup_attempts` and sets `cleanup_next_at` to **exponential backoff**
    (`cleanupBaseBackoff` 5 min, doubled per failure, capped at
    `cleanupMaxBackoff` 6 h). After `cleanupMaxAttempts` (10) failures it calls
    `MarkCleanupFailed` (sets `cleanup_failed_at`) and stops revisiting the run.
    Until then cleanup still **self-heals** once an admin grants Manage Threads;
    after the cap the thread is left orphaned but no longer retried.
  Both are tracked by timestamp columns on `premade_runs`, so each fires **exactly
  once** and **catches up** if the bot was offline at the trigger time (cleanups
  are processed before threads, so a long-offline finished run is removed rather
  than getting a late thread).
  - **Recurring posts** (`/coreteam post`): the same loop also handles a pre-run
    ping for ordinary (non-premade) overviews. On post, `startPostThread` opens a
    discussion thread off the message (no explicit auto-archive — Discord's
    channel default applies) and records the post + its `run_at` via `RecordPost`
    /`SetPostThread`. **48 h before** `run_at` (`DueReminders`), the loop reminds
    assigned roster members who haven't RSVP'd (`remindPostNonResponders`, then
    `MarkPostReminded`); **15 min before** `run_at` (`DuePostPings`), it pings
    everyone who RSVP'd `yes` or signed up to fill, in the thread, then
    `MarkPostPinged`. Both fire once and are catch-up safe (the reminder also
    fires right away when a post is created inside the 48 h window; both are
    skipped once the run has started). Posts with no concrete schedule have a NULL
    `run_at` and get neither. Unlike premade runs, recurring posts/threads are
    **not** auto-deleted. Thread deletion (both the 2 h
  auto-cleanup and the manual **Delete run** flow) uses `threadCleanupID`: a
  thread is started *off the post*, so its channel id equals the post's message
  id — when `thread_id` wasn't recorded, cleanup falls back to the message id
  (every run gets its thread created up front, so a missing id means it failed to
  persist, e.g. a restart mid-start). Deleting an id that turns out not to be a
  thread is a tolerated 404. **Deleting the post does NOT delete its thread** —
  `cleanupRun` must delete the thread explicitly, which requires **Manage
  Threads**; it returns an error on any non-404 failure (typically a 403 missing
  that permission) and does **not** itself mark the run done. The scheduler uses
  that error to keep retrying (above); the user-initiated **Delete run** paths
  instead always `markRunCleanedUp` (the user asked to delete) and warn that the
  thread is now orphaned. The bot needs **Create Public Threads / Manage Threads
  / Manage Messages** permissions for these (see `docs/DEPLOYMENT.md`).

## Member pool / recruitment (current)

The **member pool** (`team_roster_members`) is a per-team list of prospective
players, **separate** from the 12 fixed roster slots (`players`) and from
app-account sharing (`team_members`). It captures availability/role/class
interest gathered via Discord, plus manual web entries. (A team can opt into
**auto-sharing** the team as viewer with everyone in this pool — see
`auto_share_pool_viewers` under Teams above.)

- **Schema** (`030_team_members_pool.sql`): adds `teams.signup_post TEXT` (the
  free-form `/coreteam recruit` body) and the `team_roster_members` table —
  `discord_user_id` (NULL for manual entries), `discord_username`,
  `display_name`, `timezone` (IANA; the zone the hours are expressed in), `days
  TEXT[]` (`mon..sun`), `availability JSONB` (`{ "mon": { "start": 18, "end":
  22 } }`, where `start` is 0–23 and `end` is 1–24 in `timezone`; **24 means
  midnight / end of day** so a window can run to the day's end), `roles TEXT[]`,
  `classes_by_role JSONB`
  (`{ "tank": ["dragonknight"] }`), `status` (`draft` while the DM intake is in
  progress → `complete`), `step` (current intake step), and `source`
  (`discord`/`manual`). A partial unique index on `(team_id, discord_user_id)`
  means re-running signup **updates** the same row; manual entries are
  unconstrained. Standard `set_updated_at` trigger.
- **Backend**: `models.RosterMember` + `MemberStore`
  (`backend/internal/models/member.go`) own persistence and the intake
  step/status constants (`MemberStatus*`, `MemberStep*`). Web endpoints
  (`backend/internal/handlers/members.go`, all JWT-protected, capped at
  `maxRosterMembers = 200`): `GET /api/teams/{id}/roster-members` (any team
  role), `POST /api/teams/{id}/roster-members` (editors; manual add),
  `PUT /api/teams/{id}/roster-members/{memberID}` (editors; edit any member's
  availability/roles/classes — `MemberStore.Update`, leaving intake
  status/step/source untouched), and
  `DELETE /api/teams/{id}/roster-members/{memberID}` (editors). Days/roles/
  classes are normalized/validated against the same allow-lists as the roster;
  availability start hours clamp to 0–23 and end hours to 1–24.
- **Discord DM intake** (`backend/cmd/bot/intake.go`): the **I'm Interested**
  button (`onSignupComponent`/`handleSignupJoin`) creates or reuses the user's
  draft row and walks a **5-step**, component-only questionnaire (select menus —
  no privileged message intents): **1** days → **2** timezone (options show the
  current UTC offset via `tzOffsetLabel`) → **3** start/end hours per chosen day
  (start 00:00–23:00; end 01:00–**24:00**, where 24:00 = midnight) plus
  quick-apply buttons (`signup_span` — an **All day** preset and one button per
  distinct window already entered on an earlier day, via `quickSpanRows`) → **4**
  roles → **5** classes per chosen role, then a
  summary and `status = complete`. When the team has **auto-share** enabled
  (`AutoSharePoolEnabled`), the summary closes with an **optional** link to the web
  app (`APP_BASE_URL/login.html`, via `signupWebAppInvite`) inviting the user to
  create their account with "Continue with Discord" (which links automatically and
  surfaces the team); omitted when auto-share is off or `APP_BASE_URL` is unset.
  Each step persists progress; the component
  custom IDs (prefixed `signupPrefix`) carry the member row id plus the current
  day/role so each stateless interaction can resume.
- **Frontend — Members page**: a **Members** button on the team detail toolbar
  opens `#members-view` (`showView("members")` / `openMembers` /
  `renderRosterMembers` in `app.js`). It shows aggregate **role coverage**
  chips, an **availability heatmap** (days × 24h, each member's hours shifted
  from their timezone into the **viewer's** local zone and summed — same DST
  caveat as the trial schedule), and per-member **cards** (availability +
  roles/classes, with a Discord/Manual/“In progress” badge; editors can **edit**
  or remove each one). Editors can **add a member manually** or **edit** any
  member (including Discord-sourced ones — e.g. to set/adjust availability time
  limits) via the same in-page form (timezone, day windows with start 00:00–23:00
  and end 01:00–24:00, role/class checkboxes). The pool is also loaded on `openTeam` so the
  roster's **Discord handle** field is an open **combobox** (`createComboBox` in
  `components.js`) — its suggestions come from the pool but free-form text is
  still allowed. New CSS lives under the "Combobox" / "Member pool" blocks in
  `styles.css` (heatmap, role chips, member cards, combobox panel).

## Detail page layout (collapsible sections)

- The team detail page is a stack of **collapsible** cards (`.collapsible` /
  `.section-collapsible` with a `.collapse-toggle` chevron in the head and a
  `.collapsible-body`). A topbar **Collapse all / Expand all** toggles the
  sections; the Roster card has its own **Collapse / Expand players** (each
  `.player-slot` is independently collapsible). `setCollapsed` /
  `expandAncestors` in `app.js` drive this; jumping to a target (side nav)
  auto-expands its collapsed ancestors.
- The **Group Stats** card consolidates the **Group Buffs**, **Crit Damage**, and
  **Penetration** sub-panels (formerly three separate cards) into one collapsible
  section. The left **floating jump nav** links to Top, Group Stats, Groupings,
  and each player.

## Buffs model (current)

- **What it is**: a team wants to cover a fixed list of ESO buffs. The app shows
  how many are covered **for the selected encounter** plus a per-buff breakdown.
- **No backend/DB**: buffs are pure **frontend reference data + a computed view**.
  The only persisted change buffs required is the per-encounter `potions` loadout
  (above). Coverage is recomputed client-side from data already in memory.
- **Data** (`frontend/js/data.js`): `BUFFS` is an array of
  `{ value, label, desc, sources, selfBuff? }` where `sources` maps a category to
  providing keys: `gear`, `skills`, `potions` (per-encounter loadout) and
  `masteries`, `classes`, `skillLines` (roster build). The seeded source keys are
  **sensible placeholders** — adjust them to the exact ESO sources without
  changing the shape. Keys reference the existing master data (gear sets, skills,
  potions, class masteries/classes/skill lines). The optional `selfBuff: true`
  flag marks a personal Major/Minor buff a player can self-maintain; the Discord
  bot lists self-buffs the team doesn't cover group-wide in the build-details DM.
- **Coverage rule** (`computeBuffCoverage(players, loadoutBySlot)` in `data.js`):
  a buff is **met** if at least one player provides at least one of its sources.
  Build sources honor subclassing — a `subclassed` player contributes their
  `skill_line_*`; a non-subclassed player contributes their `class` + `mastery_*`.
  Loadout sources (gear/skills/potions) always count. A player whose loadout
  slots a grimoire skill also covers any buff listed in its `scribed_buffs` (the
  `scribed` category). Returns `{ total, met,
  items: [{ buff, met, providers:[{slot, category, key}] }] }`.
- **UI** (`app.js` / `index.html`): a **Group Buffs** card on the team detail
  page shows `met / total` plus a pip bar; a **Details** button opens
  `#buffs-modal` listing each buff (met/unmet + which players/sources provide it,
  with a tooltip on each buff name listing its known sources).
  `refreshBuffCoverage()` reads the live DOM (`collectPlayers()` +
  `collectLoadouts()`) and repaints without a full re-render, so it stays correct
  after autosaves; it is called on detail render, encounter switch, roster/build
  changes, and loadout chip add/remove.

## Crit damage model (current)

- **What it is**: a per-encounter critical-damage calculator shown below the
  Buffs card. Critical damage caps at **125% total** (`CRIT_CAP`); the **50%**
  base (`CRIT_BASE`) is modelled as a group source. A few sources raise an
  individual player's cap above 125 — `CRIT_CAP_BONUS_SOURCES` (e.g. Above and
  Beyond's +30%, 125 → 155), applied per player via `playerCritCap(ctx)`.
- **Three buckets**: `group` (whole team — any one player providing it counts),
  `target` (a debuff on the boss — any one player applies it), and `self` (only
  that player). Per player, effective crit = `group + target + self`; they meet
  their own cap when that reaches it (125, or higher with a cap bonus). **Solo
  required** = `125 - group - target` (the standard cap; cap-bonus players need
  more from their own sources to re-cap).
- **No backend math**: like buffs, this is frontend reference data + a computed
  view. The only persisted inputs are the per-encounter crit columns on
  `encounter_loadouts` (cp_blue/crit_dmg/mundus/armor) and `players.race`.
- **Data** (`frontend/js/data.js`): `CRIT_GROUP_SOURCES`, `CRIT_TARGET_SOURCES`
  (each `{value,label,pct,detect}` where `detect` maps a category to keys), and
  `CRIT_SELF_SOURCES` (each `{label,pct,type,...}`; `type` ∈
  `mundus|cp|gear|race|classPassive`). Medium-armor Dexterity is
  `CRIT_MEDIUM_PER_PIECE` (2%) × medium pieces; crit-damage sources
  (`CRIT_DMG_SOURCES`, the crit weapon-line passives) take the MAX of selected
  entries (one active bar). Several source keys (Minor Force, Minor
  Brittle) are **placeholders** — one-line edits.
- **Rule** (`computeCritCoverage(players, loadoutBySlot)`): class-passive
  detection honors subclassing (non-subclassed → `class`; subclassed → the linked
  `skill_line_*`). Returns `{ cap, base, group, target, soloRequired,
  groupSources, targetSources, players:[{slot, self, total, cap, met, deficit,
  sources}] }` — `cap` is the team-wide base, each player's `cap` is their
  effective max (≥ base).
- **UI** (`app.js`/`index.html`): a **Crit Damage** card shows group/target/solo
  stats with a `Details` button (`#crit-modal` lists detected group/target
  sources + each player's breakdown). Each roster slot has crit inputs (Blue CP +
  Crit Dmg sources chip columns, Mundus select, H/M/L armor steppers) and a `.crit-label`
  showing that player's total with a met/unmet indicator. `refreshCritCoverage()`
  repaints live (same trigger points as `refreshBuffCoverage()`, plus mundus/
  armor/race changes).

## Penetration model (current)

- **What it is**: a per-encounter penetration calculator shown below the Crit
  card, built on the same pattern. A player wants their Offensive Penetration to
  reach the target's Resistance (`PEN_TARGET = 18200`, the standard trial value).
- **Two buckets**: `group` (team-wide debuffs/buffs — Breaches, Alkosh, Crimson
  Oath, Tremorscale, Crusher, the Sorcerer Exploitation passive, etc.; any one
  player providing it counts for all)
  and `self` (only that player — CP Piercing, light armor, The Lover mundus,
  Velothi, Arcanist Splintered Secrets, Wood Elf, arena 1pc, plus `pen_extra`).
  Per player, total = `group + self`; they meet it when total ≥ 18200. **Self
  required** = `18200 - group`.
- **No backend math**: frontend reference data + a computed view. Reuses existing
  per-encounter inputs (cp_blue, armor_light, mundus, gear) and `players.race`;
  the only new persisted input is `pen_extra` on `encounter_loadouts`.
- **Data** (`frontend/js/data.js`): `PEN_GROUP_SOURCES` (each
  `{value,label,pen,detect}`), `PEN_SELF_SOURCES` (each `{label,pen,type,...}`;
  `type` ∈ `cp|gear|mundus|race|classPassive`; an optional `scaled`
  `{per,ctxKey,unit}` multiplies a per-unit pen by a per-loadout count instead of
  a flat `pen` — `splintered_secrets` uses `splinteredSecretsSkills`
  (`splintered_secrets_skills`, 0–5, default 2; 1240 each), `force_of_nature` uses
  `forceOfNatureStatus` (`force_of_nature_status`, 0–5, default 5 = 3300)),
  `PEN_EXTRA_SOURCES` (the
  `pen_extra` chip options, each `{value,label,pen,bucket}` where `bucket` ∈
  `self|group`; an optional `maxStack` (e.g. `set_piece_bonuses` = 5) lets a self
  source be added multiple times, stored as the key repeated once per stack and
  summed in the calculator). Light armor is `PEN_LIGHT_PER_PIECE` (939) × light pieces; arena
  1pc is detected from any equipped gear in the `Arena Weapons` group. A
  `PEN_GROUP_SOURCES` entry may also use the `classPassive` detect category
  (`exploitation` does), matching a non-subclassed player's class or a
  subclassed player's slotted line. Several
  group keys (Major/Minor Breach, Runic Sunder, Dismember) are **placeholders** —
  one-line edits.
- **Rule** (`computePenCoverage(players, loadoutBySlot)`): class-passive detection
  honors subclassing like crit; group detection reuses `critSourceProviders`.
  Returns `{ target, group, selfRequired, groupSources, players:[{slot, self,
  total, met, deficit, sources}] }`.
- **UI** (`app.js`/`index.html`): a **Penetration** card shows target/group/self
  stats with a `Details` button (`#pen-modal`). Each roster slot has a `pen_extra`
  chip column and a penetration label with a met/unmet indicator.
  `refreshPenCoverage()` repaints live (same trigger points as
  `refreshCritCoverage()`). Conditional per-slot inputs are shown only
  when relevant: `catalyst_elements` (Elemental Catalyst equipped),
  `weapon_damage` (Anthelmir's Construct equipped),
  `splintered_secrets_skills` (player has Herald of the Tome — `slotHasHeraldOfTome`),
  `force_of_nature_status` (the Force of Nature blue CP chip is slotted),
  `scribed_buffs` (a grimoire skill is slotted), and `banner_bearer_focus`
  (the Banner Bearer grimoire is slotted).

## Live collaboration (current)

Multiple editors can work on the same team at once; everyone's view stays fresh
and concurrent edits don't silently clobber each other. Three cooperating pieces:

- **Live refresh (SSE + Postgres LISTEN/NOTIFY)**. Migration 044 adds a
  `notify_team_change()` trigger on every collaborative table (teams, rosters,
  players, encounters, encounter_loadouts, groupings + groups/members,
  team_members, team_roster_members). Migration `048_rosters.sql` rewrote the
  function so players/encounters/groupings resolve their team id via `rosters`
  (and added the `rosters` trigger, kind `team`). Each write `pg_notify`s the
  `team_changed` channel with `{team_id, kind}` where `kind` is the coarse area
  that changed (`team`/`encounter`/`grouping`/`members`/`pool`). The payload is row-agnostic
  so Postgres collapses the many per-row notifications of a bulk save into one.
  Because the **trigger** does the publishing, writes from *any* process count —
  including the **Discord bot**, a separate process. `internal/realtime.Hub`
  (started in `cmd/server`) LISTENs on a dedicated connection and fans each
  notification out to the per-team **Server-Sent Events** subscribers. The
  endpoint is `GET /api/teams/{id}/events`; since `EventSource` can't send an
  `Authorization` header it authenticates via the `access_token` query param
  (validated in `handlers/events.go`, not the bearer middleware). nginx has a
  dedicated `location` for it with buffering off + a long read timeout; the
  server sends a `: ping` keepalive every 25s and clears its write deadline for
  that connection. The client (`app.js`) holds one `EventSource` while a team is
  open, and on a change event **refetches + re-renders** — but only when the user
  isn't mid-edit (`isBusyEditing`), so a collaborator's change never interrupts
  in-progress typing. It ignores the brief echo of its own just-saved write
  (`localSaveQuietUntil`) and reconnects with a refreshed token if the stream
  drops (e.g. token expiry).
- **Presence**. The Hub tracks who is connected per team (username from the SSE
  token) and broadcasts a `kind:"presence"` event (the viewer list) whenever the
  set changes. The client shows a small `#presence-indicator` badge ("N others
  here"). In-process only — fine for the single-backend deployment.
- **Optimistic concurrency**. `teams`, `players`, and `encounter_loadouts` each
  have an `updated_at` token. Version-checked saves (`TeamStore.Save`,
  `TeamStore.SavePlayer`, `EncounterStore.SaveLoadoutSlot`) update only if the
  caller's `expected_updated_at` still matches, else return
  `models.ErrVersionConflict` → **409**. The client sends the token it last saw
  and, on 409, discards its now-superseded local edits and reloads the latest.
- **Finer-grained autosave (fewer conflicts)**. The client tracks dirty areas
  separately (`dirtyMeta`, `dirtyPlayerSlots`, `dirtyLoadoutSlots`) and saves
  only what changed via per-slot endpoints — `PUT /api/teams/{id}/players/{slot}`
  and `PUT /api/teams/{id}/encounters/{eid}/loadouts/{slot}` — plus a meta-only
  team `PUT` (empty `players`). The old whole-team / whole-encounter PUTs still
  exist (back-compat) but the UI no longer uses them. So two editors changing
  *different* slots never collide. A request also carries an `X-Client-Id` header
  (a per-tab id, useful for correlation).

## Request flow

Browser → nginx (`frontend`, port 80→`FRONTEND_PORT`) → `/api/*` proxied to
`backend:8080` → `db:5432`. Because `/api` is same-origin via the proxy, CORS is
generally not triggered (the backend still sets CORS headers as defense). The
live-collaboration SSE stream (`/api/teams/{id}/events`) is a long-lived
streaming response on the same path, proxied with buffering off.

## Where to make changes

- **New API endpoint**: add a handler in `backend/internal/handlers/` (handlers
  are split by area: `handlers.go` for the `Server`/routing/auth + shared
  helpers, `teams.go`, `encounters.go`, `groupings.go`, `password_reset.go`, and
  admin in `admin.go`) and register it in `Routes()`. Protected routes wrap with
  `s.tokens.Middleware(...)`. `Server` is constructed from `handlers.Config`
  (a struct), so adding a dependency means adding a field there and in `New`.
- **New table / query**: add migration in `database/migrations/` (idempotent),
  add a store + methods in `backend/internal/models/`.
- **New page / UI**: add an `.html` file in `frontend/`, a script in
  `frontend/js/`, and reuse tokens/classes from `frontend/css/styles.css`
  (see `docs/STYLE_GUIDE.md`). Keep concerns separated: network calls/endpoint
  helpers go in `js/api.js`; shared reference data + display helpers go in
  `js/data.js`; reusable widgets go in `js/components.js`.
- **Config**: env vars are read in `backend/internal/config/config.go` and wired
  through `docker-compose.yml` + `.env`.
- **Discord bot**: command/interaction handlers live in `backend/cmd/bot`
  (`main.go` wiring, `commands.go` handlers). Post formatting lives in
  `backend/internal/discordfmt`; the labels it uses are code-generated into
  `backend/internal/esoref/data_gen.go` from the frontend JS — re-run
  `node tools/gen-esoref/gen.js` after changing `gear-skills.js`/`data.js`.

## Conventions

- Migrations are **idempotent** (`IF NOT EXISTS`, `ON CONFLICT`) so both the
  Postgres init dir and the `seed` command can apply them safely.
- The `seed` binary applies all `*.sql` in `MIGRATIONS_DIR` (sorted) then
  upserts the test user (always as an **admin** — `is_admin = true`, promoting an
  existing test user on re-run). It is safe to run repeatedly. The test-user
  credentials (`SEED_USERNAME`, `SEED_EMAIL`, `SEED_PASSWORD`) are **required
  from the environment** — there are no hardcoded defaults — and the plaintext
  password is never logged.
- Secrets/credentials come from the environment only; never hardcode. `.env` is
  git-ignored.
- **Stores are injected as interfaces.** `cmd/bot/stores.go` and
  `internal/handlers/stores.go` declare the slice of `internal/models` each
  consumer actually calls; `bot` and `handlers.Server`/`Config` hold those
  interfaces, and `main()` passes the concrete `*models.*Store`. Add a method to
  an interface only when a handler needs it, and keep the `var _ iface =
  (*models.XStore)(nil)` assertions at the bottom of each file — they turn a
  signature drift in `internal/models` into a clear compile error.

## Testing (current)

- **Run**: `cd backend && go test ./...` (unit only) or `go test -race ./...`
  (what CI runs). **CI**: `.github/workflows/ci.yml` runs `gofmt -l`,
  `go build`, `go vet`, and `go test -race` on every push/PR, with a PostgreSQL
  service container.
- **Coverage** (~36% module-wide, uneven: `internal/config`, `internal/esoref`,
  `internal/discordfmt`, and `internal/auth` are all above 90%, the handler and
  model layers sit near half, and `cmd/bot` is ~11% while holding nearly half
  the statements, so it dominates the total). CI measures it with
  `-coverpkg=./... -count=1 -covermode=atomic` and publishes the number to a
  `badges` branch that the README badge reads; the per-package breakdown goes
  to the job summary. See the Coverage section in `docs/DEVELOPMENT.md` for why
  each flag matters. No coverage gate — it is a trend line, not a test.
- **Stdlib only** — no assertion or mocking library. Fakes implement the
  consumer-side store interfaces above (see `fakeDiscordStore` in
  `cmd/bot/permissions_test.go`, which embeds the interface so an unexpected
  call panics instead of silently passing).
- **bcrypt cost in tests**: `internal/auth` and `internal/handlers` each have a
  `TestMain` calling `auth.SetBcryptCostForTests(bcrypt.MinCost)`, which cuts
  the `-race` suite from ~100s to ~8s. The setter panics outside a test binary,
  so it cannot weaken production. `TestDefaultBcryptCost` restores the real
  factor and asserts `HashPassword` bakes it into the hash, so the production
  strength is still covered; `TestTimingDummyHashMatchesTheProductionCost`
  (handlers) pins the login timing-uniformity constant to the same value.
- **Unit tests**: `internal/auth` (password policy/bcrypt, JWT issue/parse
  including expiry, foreign secret, and algorithm-confusion rejection, bearer
  middleware), `internal/discordfmt` (`nextRunUnixAt` — the weekly schedule
  arithmetic, with the clock injected so `NextRunUnix` stays testable),
  `cmd/bot` (help/command sync, the post permission gate, signup pickers).
- **Integration tests**: `internal/handlers/*_integration_test.go` drive the
  real routes over HTTP (`httptest`) against a live PostgreSQL — auth flows
  (register/login/refresh rotation/logout/password reset) and the team
  permission matrix (owner/editor/viewer, 404-not-403 for inaccessible teams).
  They are **opt-in** via `TEST_DATABASE_URL` and skip when it is unset. The
  harness (`internal/handlers/testdb_test.go`) drops and rebuilds the schema
  from `database/migrations` via `db.Migrate` (the same function `cmd/seed`
  uses; override the directory with `TEST_MIGRATIONS_DIR`) and truncates every
  table between tests, so **point it only at a throwaway database**.
- **Self-maintaining invariants** — prefer these over example-based tests where
  the repo has two things that must stay in sync. `TestHelpCoversEverySubcommand`
  (cmd/bot) cross-checks `coreTeamCommand.Options` against `helpCommands` in both
  directions, so adding a command without a help entry fails the build.

## Common commands

```bash
docker compose up --build          # run the whole stack (without the bot)
docker compose --profile bot up    # also run the Discord bot (needs DISCORD_BOT_TOKEN)
docker compose run --rm seed       # (re)apply migrations + ensure test user
cd backend && go build ./...       # compile backend (server + seed + bot)
cd backend && go vet ./...         # static checks
cd backend && go test ./...        # unit tests (DB integration tests skip)
cd backend && go test -race ./...  # what CI runs
node tools/gen-esoref/gen.js       # regenerate Go label data from frontend JS
```

Run the handler integration tests by pointing `TEST_DATABASE_URL` at a
throwaway PostgreSQL (see `docs/DEVELOPMENT.md` → Tests).

## Status / TODO ideas

- [x] Token refresh / logout server-side invalidation (short-lived access JWT +
      DB-backed rotating refresh tokens; `/api/refresh`, `/api/logout`).
- [x] Forgot/reset password via email (single-use hashed reset tokens;
      `/api/forgot-password`, `/api/reset-password`; SMTP or dev log mailer).
- [x] Teams: ownership, sharing, and a 12-player roster (name/discord/role/class).
- [x] Encounters: per-team named fights with per-player gear/skill loadouts
      (+ per-team encounters-enabled toggle).
- [x] Groupings: per-team named sets of numbered groups (e.g. ice cages).
- [x] Admin users + user management (list/add/remove/promote) + registration toggle.
- [x] Discord bot: `/coreteam` post overview + DM per-player details, account
      linking, channel→team binding, per-team post/DM footers (`backend/cmd/bot`).
- [x] Rate limiting on auth endpoints (at the nginx edge; see `docs/DEPLOYMENT.md`).
- [x] CI (`gofmt`/build/vet/`go test -race` on every push and PR).
- [x] Tests: `internal/auth` + `internal/discordfmt` unit tests, and HTTP
      integration tests for the auth flows and team permission matrix against a
      live PostgreSQL (see "Testing" above).
- [ ] Expand the gear-set/skill/boss seed data to full ESO coverage.
- [ ] Extend the integration tests to the roster/encounter/grouping/image
      endpoints; add store-level tests in `internal/models`.
- [ ] Drift check that `internal/esoref/data_gen.go` matches the frontend data
      it is generated from.
