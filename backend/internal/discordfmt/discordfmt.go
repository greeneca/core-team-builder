// Package discordfmt renders a team's roster into Discord post text: a condensed
// channel "overview" (roster grouped by role with abbreviated gear) and a
// per-player "detail" block (full build + per-encounter loadout) sent as a DM.
//
// These formatters use the code-generated labels in internal/esoref (sourced
// from the frontend's single-source data). The web app no longer renders these
// posts itself — the Discord bot is the only consumer.
package discordfmt

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/core-team-builder/backend/internal/esoref"
	"github.com/core-team-builder/backend/internal/models"
)

// BuildPost renders a team's channel post into embed-ready parts the bot wraps
// in a single boxed embed:
//   - title:       the team name.
//   - description: a dynamic next-run timestamp (shown in each viewer's own
//     timezone), the roster grouped by role as Markdown lines, any groupings,
//     and the post footer.
//
// marks carries each responding player's RSVP status keyed by slot
// (models.RSVPYes / models.RSVPNo); a ✅ or ❌ icon is rendered beside that
// player's name in the roster. Players without an entry show a 🟡 (hasn't
// responded yet).
//
// fillBySlot maps an open roster slot (one with no Discord handle) to the
// display name of the user who signed up to fill it via the post's signup
// dropdown. A filled slot shows that name with a `fill` tag and an automatic ✅
// (regardless of any RSVP). fillList holds the display names on the general
// "fill list" (backups not tied to a specific slot), rendered in their own
// section.
//
// names maps a roster slot to the player's resolved Discord display name (from
// matching their stored handle); when present it replaces the raw handle in the
// roster line. Slots without an entry fall back to the slot name.
//
// runAtUnix is the run date locked at first post time (Unix seconds), or 0 when
// unknown. When set, it's shown verbatim while still upcoming and omitted once
// past; when 0, the schedule line falls back to a live next-run computation (or
// the plain day/time text). See the schedule block below for details.
//
// The self-required penetration/crit and missing self-buffs now live in the
// per-player build-details DM (see PlayerDetail), not on this post.
func BuildPost(team *models.Team, primary *models.Encounter, groupings []models.Grouping, marks map[int]string, fillBySlot map[int]string, fillList []string, names map[int]string, runAtUnix int64) (title, description string) {
	title = team.Name

	var L []string
	// Schedule as a single Discord timestamp: each viewer sees it in their own
	// timezone, plus a relative "in X" hint.
	//
	// runAtUnix is the run date locked at first post time (0 when unknown — e.g.
	// the team had no concrete schedule then, or the post isn't tracked). When
	// locked we show that fixed instant rather than recomputing from the live
	// schedule, so the advertised date never drifts as the schedule changes; and
	// once that run has passed we drop the line entirely instead of rolling
	// forward to the next occurrence. Only when there's no locked date do we fall
	// back to the live next-run computation, then to the plain day/time text.
	if runAtUnix > 0 {
		if time.Now().Unix() < runAtUnix {
			L = append(L, fmt.Sprintf("\U0001F5D3\uFE0F  Next run: <t:%d:F> (<t:%d:R>)", runAtUnix, runAtUnix))
		}
	} else if unix, ok := nextRunUnix(team.ScheduleDays, team.ScheduleTime, team.ScheduleTimezone); ok {
		L = append(L, fmt.Sprintf("\U0001F5D3\uFE0F  Next run: <t:%d:F> (<t:%d:R>)", unix, unix))
	} else if s := scheduleFallback(team); s != "" {
		L = append(L, "\U0001F5D3\uFE0F  "+s)
	}

	// Roster grouped by role. Rendered as Markdown (not a code block) so each
	// player's RSVP status shows as a ✅/❌/🟡 icon beside their name.
	if rl := rosterLines(team, primary, marks, fillBySlot, names); len(rl) > 0 {
		if len(L) > 0 {
			L = append(L, "")
		}
		L = append(L, rl...)
	}

	if fl := fillListLines(fillList); len(fl) > 0 {
		L = append(L, "")
		L = append(L, fl...)
	}

	if gl := formatGroupings(team, groupings, fillBySlot, names, false); len(gl) > 0 {
		L = append(L, "")
		L = append(L, gl...)
	}
	if footer := strings.TrimSpace(team.PostFooter); footer != "" {
		L = append(L, "")
		L = append(L, footer)
	}
	description = strings.TrimSpace(strings.Join(L, "\n"))
	return title, description
}

// BuildPremadePost renders a pre-made trial run announcement into embed-ready
// parts. title is the run's title (falling back to the team name); description
// holds the scheduled time as a per-viewer Discord timestamp, the team's
// free-form premade post body, and the per-slot roster showing each slot's
// role/class and either the claimant's name or "open".
//
// claimants maps a slot number to the claiming signup; an empty/absent entry
// renders the slot as open. Claimants are shown by their stored display name
// (plain text), not a <@id> mention, because Discord's mobile client does not
// reliably resolve mentions inside embeds (it shows them as raw numeric IDs).
//
// postOverride, when non-empty, replaces the team's default premade post body
// (team.PremadePost) for this run.
//
// groupings is the roster's mechanic split, rendered only on advanced
// (specific) signup runs — simple (role-only) runs hide per-slot detail, so they
// omit groupings. Each grouping member shows the claimant who holds that slot,
// falling back to the roster slot name when it's still open.
func BuildPremadePost(team *models.Team, title, postOverride string, scheduledUnix int64, primary *models.Encounter, groupings []models.Grouping, claimants map[int]models.PremadeSignup, waitlist []models.PremadeWaitlistEntry, tentative []models.PremadeTentativeEntry) (string, string) {
	if strings.TrimSpace(title) == "" {
		title = team.Name
	}

	var L []string
	if scheduledUnix > 0 {
		L = append(L, fmt.Sprintf("\U0001F5D3\uFE0F  <t:%d:F> (<t:%d:R>)", scheduledUnix, scheduledUnix))
	}
	body := strings.TrimSpace(postOverride)
	if body == "" {
		body = strings.TrimSpace(team.PremadePost)
	}
	if body != "" {
		if len(L) > 0 {
			L = append(L, "")
		}
		L = append(L, body)
	}
	if rl := premadeRosterLines(team, primary, claimants); len(rl) > 0 {
		if len(L) > 0 {
			L = append(L, "")
		}
		L = append(L, rl...)
	}
	// Groupings appear only on advanced (specific) signup runs; simple
	// (role-only) runs hide per-slot detail. Members track each slot's claimant.
	if !team.SimpleSignup {
		if gl := formatGroupings(team, groupings, premadeClaimNames(claimants), nil, true); len(gl) > 0 {
			L = append(L, "")
			L = append(L, gl...)
		}
	}
	if wl := premadeWaitlistLines(team, waitlist); len(wl) > 0 {
		L = append(L, "")
		L = append(L, wl...)
	}
	if tl := premadeTentativeLines(tentative); len(tl) > 0 {
		L = append(L, "")
		L = append(L, tl...)
	}
	// Simple-signup runs hide each slot's class/gear and the build-details menu,
	// so the footer doesn't mention build details for them.
	footer := "_Use the menu below to sign up. Signing up for a new slot releases your previous one. If a role is full you'll join its waitlist. Pick **Tentative** for a role to mark yourself as a maybe._"
	L = append(L, "", footer)
	return title, strings.TrimSpace(strings.Join(L, "\n"))
}

// premadeTentativeLines renders the "tentative" (maybe) block as a flat list of
// display names. Returns nil when nobody is tentative.
func premadeTentativeLines(tentative []models.PremadeTentativeEntry) []string {
	if len(tentative) == 0 {
		return nil
	}
	names := make([]string, 0, len(tentative))
	for _, t := range tentative {
		names = append(names, claimantDisplay(t.DiscordUsername, t.DiscordUserID))
	}
	return []string{"__Tentative (maybe)__", strings.Join(names, ", ")}
}

// premadeWaitlistLines renders the per-role waitlist block (FIFO, by display
// name per role), ordered by the team's own role set. Returns nil when nobody is
// waiting.
func premadeWaitlistLines(team *models.Team, waitlist []models.PremadeWaitlistEntry) []string {
	if len(waitlist) == 0 {
		return nil
	}
	byRole := map[string][]string{}
	roles := make([]string, 0, len(waitlist))
	for _, w := range waitlist {
		byRole[w.Role] = append(byRole[w.Role], claimantDisplay(w.DiscordUsername, w.DiscordUserID))
		roles = append(roles, w.Role)
	}
	L := []string{"__Waitlist__"}
	seen := map[string]bool{}
	emit := func(role string) {
		if seen[role] {
			return
		}
		seen[role] = true
		if names := byRole[role]; len(names) > 0 {
			L = append(L, team.RoleEmoji(role)+" "+team.RoleLabel(role)+": "+strings.Join(names, ", "))
		}
	}
	// The team's own roles first, then any other roles present (queue order).
	for _, r := range team.OrderedRoleKeys(roles...) {
		emit(r)
	}
	for _, w := range waitlist {
		emit(w.Role)
	}
	return L
}

// roleGroup is one labeled section when rendering a roster grouped by role; value
// is the role key ("" for the catch-all "Other" group).
type roleGroup struct{ label, value string }

// roleGroups returns the ordered sections to render a roster grouped by role: the
// team's own roles in their defined order (plus any extra roles present on the
// roster), followed by an "Other" group when any of the given roles is unset.
func roleGroups(team *models.Team, rolesPresent []string) []roleGroup {
	groups := make([]roleGroup, 0, len(rolesPresent)+1)
	for _, k := range team.OrderedRoleKeys(rolesPresent...) {
		groups = append(groups, roleGroup{label: team.RoleLabel(k), value: k})
	}
	for _, r := range rolesPresent {
		if r == "" {
			groups = append(groups, roleGroup{label: "Other", value: ""})
			break
		}
	}
	return groups
}

// claimantDisplay renders a signup for embed text. Discord does not reliably
// resolve <@id> mentions inside embeds on its mobile client (they show as a raw
// numeric ID), so use the stored display name as plain text; fall back to the
// raw ID only when no name was recorded.
func claimantDisplay(username, discordUserID string) string {
	if name := strings.TrimSpace(username); name != "" {
		return name
	}
	return discordUserID
}

// premadeClaimNames maps each claimed slot to its claimant's display name, used
// to render grouping members by who actually holds the slot (open slots are
// absent and fall back to the roster slot name).
func premadeClaimNames(claimants map[int]models.PremadeSignup) map[int]string {
	if len(claimants) == 0 {
		return nil
	}
	out := make(map[int]string, len(claimants))
	for slot, sg := range claimants {
		out[slot] = claimantDisplay(sg.DiscordUsername, sg.DiscordUserID)
	}
	return out
}

// premadeRosterLines renders the roster grouped by role for a pre-made run: each
// slot shows its number, the slot's roster name, class, and either the
// claimant's name or "open". Each role header carries a (claimed/total) signup
// count so it's easy to see how many slots are still open.
func premadeRosterLines(team *models.Team, primary *models.Encounter, claimants map[int]models.PremadeSignup) []string {
	bySlot := map[int]models.Loadout{}
	if primary != nil {
		for _, lo := range primary.Loadouts {
			bySlot[lo.Slot] = lo
		}
	}
	players := sortedPlayers(team)
	if len(players) == 0 {
		return nil
	}
	type row struct {
		role, line string
		filled     bool
	}
	rows := make([]row, 0, len(players))
	for _, p := range players {
		_, claimed := claimants[p.Slot]
		claim := "_open_"
		if sg, ok := claimants[p.Slot]; ok {
			if name := claimantDisplay(sg.DiscordUsername, sg.DiscordUserID); name != "" {
				claim = name
			}
		}
		// Unnamed slots simply omit the name segment (no "Slot N" fallback).
		name := strings.TrimSpace(p.Name)
		var parts []string
		if team.SimpleSignup {
			// Simple signup: roles only — hide class and gear.
			parts = []string{fmt.Sprintf("%d.", p.Slot)}
			if name != "" {
				parts = append(parts, name)
			}
			parts = append(parts, claim)
		} else {
			parts = []string{fmt.Sprintf("%d.", p.Slot)}
			if name != "" {
				parts = append(parts, name)
			}
			parts = append(parts, classOrDash(p.Class))
			if p.Werewolf {
				parts = append(parts, "WW")
			}
			parts = append(parts,
				gearAbbrevList(bySlot[p.Slot].Gear),
				claim,
			)
		}
		rows = append(rows, row{role: p.Role, line: strings.Join(parts, " · "), filled: claimed})
	}

	rolesPresent := make([]string, 0, len(rows))
	for _, r := range rows {
		rolesPresent = append(rolesPresent, r.role)
	}
	groups := roleGroups(team, rolesPresent)

	var L []string
	first := true
	for _, g := range groups {
		var grp []row
		filled := 0
		for _, r := range rows {
			if g.value == "" {
				if r.role == "" {
					grp = append(grp, r)
				}
			} else if r.role == g.value {
				grp = append(grp, r)
			}
		}
		if len(grp) == 0 {
			continue
		}
		for _, r := range grp {
			if r.filled {
				filled++
			}
		}
		if !first {
			L = append(L, "")
		}
		first = false
		header := "__" + g.label + "__"
		if g.value != "" {
			header = team.RoleEmoji(g.value) + " " + header
		}
		header += roleCountSuffix(filled, len(grp))
		L = append(L, header)
		for _, r := range grp {
			L = append(L, r.line)
		}
	}
	return L
}

// roleCountSuffix renders the per-role signup count appended to a role header,
// e.g. " (2/4)" — filled slots out of the role's total.
func roleCountSuffix(filled, total int) string {
	return fmt.Sprintf(" (%d/%d)", filled, total)
}

// rosterLines renders the roster grouped by role (the team's own roles in their
// defined order, then any "Other" for unset roles) as Markdown lines. Each
// player is one line prefixed by an RSVP icon (✅ coming / ❌ not coming / 🟡 no
// response yet) followed by name, class, and abbreviated gear from the primary
// encounter. Returns nil when there are no players.
//
// Slots are listed in slot order but their numbers aren't shown: players
// identify themselves by name, and the role headers already carry the counts.
// A slot with neither a player nor a handle still falls back to its "Slot N"
// name (see who), so it isn't a nameless line.
//
// A slot is fillable in two cases: it has no Discord handle (an "open" slot), or
// its assigned player marked themselves "not coming" (RSVP ❌, an "absent"
// slot). When such a slot has a fill signup in fillBySlot, that player's name
// segment shows the filler's display name with a `fill` tag and the icon is
// forced to ✅ (signing up to fill counts as coming). For an absent slot the tag
// also notes who the filler is covering for, e.g. "fill for Bob".
//
// names overrides the displayed name for a slot with the player's resolved
// Discord display name (so the roster shows the Discord username instead of the
// raw stored handle).
func rosterLines(team *models.Team, primary *models.Encounter, marks map[int]string, fillBySlot map[int]string, names map[int]string) []string {
	bySlot := map[int]models.Loadout{}
	if primary != nil {
		for _, lo := range primary.Loadouts {
			bySlot[lo.Slot] = lo
		}
	}

	players := sortedPlayers(team)
	if len(players) == 0 {
		return nil
	}
	type row struct {
		role, line string
		filled     bool
	}
	rows := make([]row, 0, len(players))
	for _, p := range players {
		name := who(p)
		// Prefer the resolved Discord display name over the raw stored handle.
		if n := strings.TrimSpace(names[p.Slot]); n != "" {
			name = n
		}
		assigned := strings.TrimSpace(p.DiscordHandle) != ""
		icon := rsvpIcon(marks[p.Slot])
		filler := strings.TrimSpace(fillBySlot[p.Slot])
		if filler != "" {
			if assigned {
				// Covering for an assigned player who marked themselves out.
				name = filler + " `fill for " + name + "`"
			} else {
				name = filler + " `fill`"
			}
			icon = "\u2705" // ✅ — signing up to fill is an implicit "coming".
		}
		parts := []string{
			name,
			classOrDash(p.Class),
		}
		if p.Werewolf {
			parts = append(parts, "WW")
		}
		parts = append(parts, gearAbbrevList(bySlot[p.Slot].Gear))
		// A slot counts toward the role's signup tally when someone is covering
		// it: an assigned player who hasn't declined, or any slot a filler took.
		// An open slot, or an assigned player who marked "not coming" with no
		// filler yet, still needs a signup.
		covered := filler != "" || (assigned && marks[p.Slot] != models.RSVPNo)
		rows = append(rows, row{
			role:   p.Role,
			line:   icon + " " + strings.Join(parts, " · "),
			filled: covered,
		})
	}

	rolesPresent := make([]string, 0, len(rows))
	for _, r := range rows {
		rolesPresent = append(rolesPresent, r.role)
	}
	groups := roleGroups(team, rolesPresent)

	var L []string
	first := true
	for _, g := range groups {
		var grp []row
		filled := 0
		for _, r := range rows {
			if g.value == "" {
				if r.role == "" {
					grp = append(grp, r)
				}
			} else if r.role == g.value {
				grp = append(grp, r)
			}
		}
		if len(grp) == 0 {
			continue
		}
		for _, r := range grp {
			if r.filled {
				filled++
			}
		}
		if !first {
			L = append(L, "")
		}
		first = false
		header := "__" + g.label + "__"
		if g.value != "" {
			header = team.RoleEmoji(g.value) + " " + header
		}
		header += roleCountSuffix(filled, len(grp))
		L = append(L, header)
		for _, r := range grp {
			L = append(L, r.line)
		}
	}
	return L
}

// fillListLines renders the general "fill list" section: backups who signed up
// via the post's dropdown without taking a specific slot. Each is shown with a
// ✅ (they're available to fill). Returns nil when nobody is on the list.
func fillListLines(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	L := []string{"__Fill list__"}
	for _, n := range names {
		name := strings.TrimSpace(n)
		if name == "" {
			continue
		}
		L = append(L, "\u2705 "+name)
	}
	if len(L) == 1 {
		return nil
	}
	return L
}

// rsvpIcon maps an RSVP status to the emoji shown beside a player's name.
// Unknown/no response renders as a highly visible yellow circle so it's obvious
// at a glance who still needs to respond.
func rsvpIcon(status string) string {
	switch status {
	case models.RSVPYes:
		return "\u2705" // ✅
	case models.RSVPNo:
		return "\u274C" // ❌
	default:
		return "\U0001F7E1" // 🟡 — hasn't responded yet.
	}
}

// PlayerDetail builds the detailed DM for a single player, split into embed-ready
// parts (title + description) so the bot can wrap it in a boxed embed. The
// description reads top-to-bottom: Player, Class & Race, Build, the groups the
// player belongs to (from groupings), one section per encounter, then a
// Requirements section (self-required pen/crit and any self buffs). Every data
// type sits on its own line under an underlined header (Discord `__header__`).
// When there is only one encounter its name header is omitted, since it is
// redundant.
func PlayerDetail(team *models.Team, p models.Player, encounters []models.Encounter, groupings []models.Grouping) (title, description string) {
	name := p.Name
	if name == "" {
		name = fmt.Sprintf("Slot %d", p.Slot)
	}
	title = fmt.Sprintf("%s — Your Build Details", team.Name)

	var L []string

	// Player.
	who := fmt.Sprintf("%d. %s — %s", p.Slot, name, team.RoleLabel(p.Role))
	if tag := discordTag(p.DiscordHandle); tag != "" {
		who += " · " + tag
	}
	L = append(L, "__Player__", who)

	// Class & Race.
	L = append(L, "", "__Class & Race__", fmt.Sprintf("%s · %s", esoref.ClassLabel(p.Class), esoref.RaceLabel(p.Race)))

	// Build (subclass lines or masteries).
	L = append(L, "", "__Build__", buildText(p))

	// Groups the player belongs to (one line per grouping they're assigned in).
	if gl := playerGroupLines(groupings, p.Slot); len(gl) > 0 {
		L = append(L, "", "__Groups__")
		L = append(L, gl...)
	}

	// Free-form notes for this slot, only when set.
	if notes := strings.TrimSpace(p.Notes); notes != "" {
		L = append(L, "", "__Notes__", notes)
	}

	// One section per encounter, each data type on its own underlined line. A
	// single encounter needs no name header.
	singleEncounter := len(encounters) == 1
	for _, enc := range encounters {
		L = append(L, "")
		if !singleEncounter {
			L = append(L, fmt.Sprintf("**%s**", enc.Name))
		}
		lo, ok := loadoutForSlot(enc, p.Slot)
		var fields []labelledField
		if ok {
			fields = loadoutDetailFields(lo)
		}
		if len(fields) == 0 {
			L = append(L, "_(no loadout set)_")
			continue
		}
		for _, f := range fields {
			L = append(L, "__"+f.header+"__", f.value)
		}
	}

	// Requirements (bottom): team-wide targets after group buffs (what each
	// player must bring on their own) plus any self buffs the team does not cover
	// group-wide. Computed from the primary (first) encounter, matching the post.
	var primary *models.Encounter
	if len(encounters) > 0 {
		primary = &encounters[0]
	}
	pen, crit := selfRequired(team, primary)
	L = append(L, "", "**Requirements**")
	L = append(L, "__Personal Stats (before group buffs)__",
		fmt.Sprintf("Penetration %s", commaInt(pen)),
		fmt.Sprintf("Crit damage %d%%", crit))
	if missing := missingSelfBuffs(team, primary); len(missing) > 0 {
		L = append(L, "__Self Buffs__", strings.Join(missing, ", "))
	}

	// Optional team-wide footer (e.g. raid lead, voice channel, reminders).
	if footer := strings.TrimSpace(team.DMFooter); footer != "" {
		L = append(L, "", footer)
	}
	description = strings.TrimSpace(strings.Join(L, "\n"))
	return title, description
}

// --- helpers (ported from app.js) ---

func sortedPlayers(team *models.Team) []models.Player {
	ps := append([]models.Player{}, team.Players...)
	sort.Slice(ps, func(i, j int) bool { return ps[i].Slot < ps[j].Slot })
	return ps
}

func who(p models.Player) string {
	if tag := discordTag(p.DiscordHandle); tag != "" {
		return tag
	}
	if p.Name != "" {
		return p.Name
	}
	return fmt.Sprintf("Slot %d", p.Slot)
}

func classOrDash(class string) string {
	if class == "" {
		return "—"
	}
	return esoref.ClassLabel(class)
}

func gearAbbrevList(gear []string) string {
	if len(gear) == 0 {
		return "—"
	}
	out := make([]string, 0, len(gear))
	for _, g := range gear {
		out = append(out, esoref.GearAbbrev(g))
	}
	return strings.Join(out, "/")
}

func discordTag(handle string) string {
	h := strings.TrimSpace(handle)
	if h == "" {
		return ""
	}
	if strings.HasPrefix(h, "@") {
		return h
	}
	return "@" + h
}

func buildText(p models.Player) string {
	if p.Subclassed {
		var lines []string
		for _, v := range []string{p.SkillLine1, p.SkillLine2, p.SkillLine3} {
			if v != "" {
				lines = append(lines, esoref.SkillLineLabel(v))
			}
		}
		if len(lines) == 0 {
			return "Subclass: —"
		}
		return "Subclass: " + strings.Join(lines, " / ")
	}
	var m []string
	for _, v := range []string{p.Mastery1, p.Mastery2} {
		if v != "" {
			m = append(m, esoref.MasteryLabel(v))
		}
	}
	if len(m) == 0 {
		return "Masteries: —"
	}
	return "Masteries: " + strings.Join(m, ", ")
}

func loadoutForSlot(enc models.Encounter, slot int) (models.Loadout, bool) {
	for _, lo := range enc.Loadouts {
		if lo.Slot == slot {
			return lo, true
		}
	}
	return models.Loadout{}, false
}

// labelledField is one loadout data type rendered as an underlined header
// (Header) plus its value (Value) in the player-detail DM.
type labelledField struct {
	header string
	value  string
}

// loadoutDetailFields mirrors the JS helper: one labelled field per data type
// set on a loadout (Gear, Skills, Crit Damage, Mundus, Potions, CP, Armor,
// Penetration, Scribed Buffs). Empty data types are omitted.
func loadoutDetailFields(lo models.Loadout) []labelledField {
	var fields []labelledField
	if s := mapLabels(lo.Gear, esoref.GearLabel); s != "" {
		fields = append(fields, labelledField{"Gear", s})
	}
	if s := mapLabels(lo.Skills, esoref.SkillLabel); s != "" {
		fields = append(fields, labelledField{"Skills", s})
	}
	if s := mapLabels(lo.CritDmg, esoref.CritDmgLabel); s != "" {
		fields = append(fields, labelledField{"Crit Damage", s})
	}
	if lo.Mundus != "" {
		fields = append(fields, labelledField{"Mundus", esoref.MundusLabel(lo.Mundus)})
	}
	if s := mapLabels(lo.Potions, esoref.PotionLabel); s != "" {
		fields = append(fields, labelledField{"Potions", s})
	}
	if s := mapLabels(lo.CPBlue, esoref.CPBlueLabel); s != "" {
		fields = append(fields, labelledField{"CP", s})
	}
	var armor []string
	if lo.ArmorHeavy > 0 {
		armor = append(armor, fmt.Sprintf("%dH", lo.ArmorHeavy))
	}
	if lo.ArmorMedium > 0 {
		armor = append(armor, fmt.Sprintf("%dM", lo.ArmorMedium))
	}
	if lo.ArmorLight > 0 {
		armor = append(armor, fmt.Sprintf("%dL", lo.ArmorLight))
	}
	if len(armor) > 0 {
		fields = append(fields, labelledField{"Armor", strings.Join(armor, "/")})
	}
	// pen_extra may repeat keys for stackable sources; collapse into "Label ×N".
	if pen := penExtraParts(lo.PenExtra); pen != "" {
		fields = append(fields, labelledField{"Penetration", pen})
	}
	if s := mapLabels(lo.ScribedBuffs, esoref.ScribedBuffLabel); s != "" {
		fields = append(fields, labelledField{"Scribed Buffs", s})
	}
	// Banner Bearer's Focus Script only makes sense when the grimoire is slotted;
	// mirror the web UI gate so a stale selection isn't shown after it's removed.
	if lo.BannerBearerFocus != "" && hasBannerBearer(lo) {
		fields = append(fields, labelledField{"Banner Focus", esoref.BannerBearerFocusLabel(lo.BannerBearerFocus)})
	}
	return fields
}

// hasBannerBearer reports whether the loadout has the Banner Bearer grimoire
// skill slotted.
func hasBannerBearer(lo models.Loadout) bool {
	for _, k := range lo.Skills {
		if k == "banner_bearer" {
			return true
		}
	}
	return false
}

func penExtraParts(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, k := range keys {
		counts[k]++
	}
	seen := map[string]bool{}
	var out []string
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		label := esoref.PenExtraLabel(k)
		if n := counts[k]; n > 1 {
			out = append(out, fmt.Sprintf("%s ×%d", label, n))
		} else {
			out = append(out, label)
		}
	}
	return strings.Join(out, ", ")
}

func mapLabels(keys []string, label func(string) string) string {
	if len(keys) == 0 {
		return ""
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, label(k))
	}
	return strings.Join(out, ", ")
}

// exportSlotName returns a slot's roster name (or "Slot N") from a team snapshot.
func exportSlotName(team *models.Team, slot int) string {
	for _, p := range team.Players {
		if p.Slot == slot {
			if n := strings.TrimSpace(p.Name); n != "" {
				return n
			}
		}
	}
	return fmt.Sprintf("Slot %d", slot)
}

// groupingSlotName resolves the name shown for a slot inside the Groupings
// section so it tracks who actually holds the slot, matching the roster above:
// a slot someone signed up to fill shows the filler's name; an assigned slot
// shows the player's resolved Discord display name; otherwise it falls back to
// the static roster slot name (or "Slot N").
func groupingSlotName(team *models.Team, slot int, fillBySlot, names map[int]string) string {
	if fill := strings.TrimSpace(fillBySlot[slot]); fill != "" {
		return fill
	}
	if n := strings.TrimSpace(names[slot]); n != "" {
		return n
	}
	return exportSlotName(team, slot)
}

// formatGroupings renders a section listing each grouping's numbered groups and
// assigned players. Member names track the claimed/filled slot (via fillBySlot
// and names) so they stay in sync with the roster above. Groupings with no
// assigned members are skipped, and the whole section is omitted (returns nil)
// when there are no groupings — or none with any members.
//
// showSlotNumbers prefixes each member with its slot number. The pre-made run
// post sets it, matching the numbered roster it renders above; the trial
// overview doesn't number its roster, so it leaves members as bare names.
func formatGroupings(team *models.Team, groupings []models.Grouping, fillBySlot, names map[int]string, showSlotNumbers bool) []string {
	if len(groupings) == 0 {
		return nil
	}
	L := []string{"**Groupings**"}
	emitted := false
	for _, g := range groupings {
		groupLines := make([]string, 0, len(g.Groups))
		hasMember := false
		for _, grp := range g.Groups {
			label := strings.TrimSpace(grp.Name)
			if label == "" {
				label = fmt.Sprintf("Group %d", grp.GroupNumber)
			}
			slots := append([]int{}, grp.Slots...)
			sort.Ints(slots)
			members := make([]string, 0, len(slots))
			for _, s := range slots {
				member := groupingSlotName(team, s, fillBySlot, names)
				if showSlotNumbers {
					member = fmt.Sprintf("%d. %s", s, member)
				}
				members = append(members, member)
			}
			line := "—"
			if len(members) > 0 {
				line = strings.Join(members, ", ")
				hasMember = true
			}
			groupLines = append(groupLines, fmt.Sprintf("• %s: %s", label, line))
		}
		// An empty grouping (no slots assigned to any of its groups) adds no
		// useful information, so skip it entirely.
		if !hasMember {
			continue
		}
		name := strings.TrimSpace(g.Name)
		if name == "" {
			name = "Grouping"
		}
		L = append(L, "")
		L = append(L, fmt.Sprintf("__%s__", name))
		L = append(L, groupLines...)
		emitted = true
	}
	if !emitted {
		return nil
	}
	return L
}

// playerGroupLines lists the groups a player's slot belongs to, one line per
// grouping the slot is assigned in: "• <grouping name>: <group name>". A
// grouping the player isn't part of is skipped. Returns nil when the player is
// in no group, so the caller can omit the section entirely.
func playerGroupLines(groupings []models.Grouping, slot int) []string {
	var L []string
	for _, g := range groupings {
		for _, grp := range g.Groups {
			inGroup := false
			for _, s := range grp.Slots {
				if s == slot {
					inGroup = true
					break
				}
			}
			if !inGroup {
				continue
			}
			gName := strings.TrimSpace(g.Name)
			if gName == "" {
				gName = "Grouping"
			}
			label := strings.TrimSpace(grp.Name)
			if label == "" {
				label = fmt.Sprintf("Group %d", grp.GroupNumber)
			}
			L = append(L, fmt.Sprintf("• %s: %s", gName, label))
			// A slot belongs to at most one group per grouping, so stop scanning
			// this grouping's groups once matched.
			break
		}
	}
	return L
}

// scheduleFallback renders a plain days/time line, used when there is no
// concrete next run to anchor a dynamic timestamp on.
func scheduleFallback(team *models.Team) string {
	days := dayLabels(team.ScheduleDays)
	if days == "" {
		return "Schedule: TBD"
	}
	if team.ScheduleTime == "" {
		return "Schedule: " + days
	}
	zone := "UTC"
	if team.ScheduleTimezone != "" {
		zone = team.ScheduleTimezone
	}
	return fmt.Sprintf("Schedule: %s · %s %s", days, team.ScheduleTime, zone)
}

func dayLabels(days []string) string {
	if len(days) == 0 {
		return ""
	}
	out := make([]string, 0, len(days))
	for _, d := range days {
		out = append(out, esoref.DayLabel(d))
	}
	return strings.Join(out, ", ")
}

var weekdayByDay = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// NextRunUnix returns the Unix time (seconds) of the next scheduled run for a
// recurring schedule (days + HH:MM wall-clock in the IANA zone tz, UTC when tz is
// empty), matching the dynamic timestamp shown on the post. ok is false when the
// schedule is unset/invalid. Exported so the bot can schedule the pre-run ping at
// the same instant the post advertises.
func NextRunUnix(days []string, hhmm, tz string) (int64, bool) {
	return nextRunUnix(days, hhmm, tz)
}

// nextRunUnix returns the Unix time (seconds) of the next occurrence of the
// recurring weekly schedule (one of days, at the HH:MM wall-clock time in zone
// tz), or ok=false when either is unset/invalid. Days and time are interpreted in
// tz, so the run keeps the same local hour across daylight saving changes. An
// empty or unknown tz means UTC. The schedule has no date, so the nearest future
// match within the coming week is used. The emitted Discord timestamp then
// renders in each viewer's own timezone.
func nextRunUnix(days []string, hhmm, tz string) (int64, bool) {
	return nextRunUnixAt(days, hhmm, tz, time.Now())
}

// scheduleLocation resolves a stored schedule zone, falling back to UTC for ”
// (legacy rows) or a name this build's tz database doesn't know.
func scheduleLocation(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// nextRunUnixAt is nextRunUnix with the current instant passed in, so the
// weekday arithmetic can be exercised against a fixed clock.
func nextRunUnixAt(days []string, hhmm, tz string, now time.Time) (int64, bool) {
	if len(days) == 0 || hhmm == "" {
		return 0, false
	}
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return 0, false
	}
	want := map[time.Weekday]bool{}
	for _, d := range days {
		if wd, ok := weekdayByDay[strings.ToLower(strings.TrimSpace(d))]; ok {
			want[wd] = true
		}
	}
	if len(want) == 0 {
		return 0, false
	}
	loc := scheduleLocation(tz)
	now = now.In(loc)
	// Build each candidate from its calendar date in loc (not by adding 24h to an
	// instant), so the wall-clock hour is preserved across a DST change.
	for offset := 0; offset < 8; offset++ {
		d := now.AddDate(0, 0, offset)
		cand := time.Date(d.Year(), d.Month(), d.Day(), t.Hour(), t.Minute(), 0, 0, loc)
		if want[cand.Weekday()] && cand.After(now) {
			return cand.Unix(), true
		}
	}
	return 0, false
}

// --- Self-required penetration / crit damage ---
//
// Ports the GROUP-source half of computePenCoverage / computeCritCoverage in
// frontend/js/data.js: detect which sources the team provides to everyone, then
// the "self required" figure is the target/cap minus that group total — what
// each player must still bring from their own gear/CP/skills.

// pcContext is one player's inputs for crit/pen group-source detection.
type pcContext struct {
	slot             int
	gear             map[string]bool
	skills           map[string]bool
	potions          map[string]bool
	masteries        map[string]bool
	skillLines       map[string]bool
	cpBlue           map[string]bool
	penExtra         map[string]bool
	scribed          map[string]bool
	mundus           string
	race             string
	class            string
	subclassed       bool
	catalystElements int
	weaponDamage     int
}

func newPCContext(p models.Player, lo models.Loadout) pcContext {
	c := pcContext{
		slot:             p.Slot,
		gear:             toSet(lo.Gear),
		skills:           toSet(lo.Skills),
		potions:          toSet(lo.Potions),
		cpBlue:           toSet(lo.CPBlue),
		penExtra:         toSet(lo.PenExtra),
		scribed:          scribedSet(lo),
		mundus:           lo.Mundus,
		race:             p.Race,
		class:            p.Class,
		subclassed:       p.Subclassed,
		masteries:        map[string]bool{},
		skillLines:       map[string]bool{},
		catalystElements: clampCatalystElements(lo.CatalystElements),
		weaponDamage:     lo.WeaponDamage,
	}
	if c.weaponDamage < 0 {
		c.weaponDamage = 0
	}
	if p.Subclassed {
		for _, v := range []string{p.SkillLine1, p.SkillLine2, p.SkillLine3} {
			if v != "" {
				c.skillLines[v] = true
			}
		}
	} else {
		for _, v := range []string{p.Mastery1, p.Mastery2} {
			if v != "" {
				c.masteries[v] = true
			}
		}
	}
	return c
}

func toSet(keys []string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// scribedSet returns the loadout's scribed-buff selection, but only when a
// grimoire skill is slotted (mirrors the JS gate so a stale selection kept after
// removing the grimoire doesn't contribute, e.g. to penetration).
func scribedSet(lo models.Loadout) map[string]bool {
	hasGrimoire := false
	for _, k := range lo.Skills {
		if esoref.IsGrimoireSkill(k) {
			hasGrimoire = true
			break
		}
	}
	if !hasGrimoire {
		return map[string]bool{}
	}
	return toSet(lo.ScribedBuffs)
}

// clampCatalystElements mirrors the JS clamp: anything < 1 falls back to 3
// (the full Elemental Catalyst bonus), capped at 3.
func clampCatalystElements(v int) int {
	if v < 1 || v > 3 {
		return 3
	}
	return v
}

func anySet(have map[string]bool, keys []string) bool {
	for _, k := range keys {
		if have[k] {
			return true
		}
	}
	return false
}

// detectHit reports whether a player satisfies a detection map any way it can be
// applied (any category, any candidate key).
func detectHit(c pcContext, d esoref.DetectMap) bool {
	if anySet(c.gear, d.Gear) || anySet(c.skills, d.Skills) || anySet(c.potions, d.Potions) ||
		anySet(c.masteries, d.Masteries) || anySet(c.skillLines, d.SkillLines) || anySet(c.cpBlue, d.CP) ||
		anySet(c.scribed, d.Scribed) {
		return true
	}
	for _, k := range d.Classes {
		if c.class != "" && c.class == k {
			return true
		}
	}
	for _, k := range d.Race {
		if c.race != "" && c.race == k {
			return true
		}
	}
	for _, k := range d.Mundus {
		if c.mundus != "" && c.mundus == k {
			return true
		}
	}
	for _, cp := range d.ClassPassive {
		if c.subclassed {
			if c.skillLines[cp.Line] {
				return true
			}
		} else if c.class == cp.Class {
			return true
		}
	}
	return false
}

// selfRequired returns the penetration and crit damage (%) each player must
// supply from their own sources, after subtracting what the team provides
// group-wide. Loadout inputs come from the primary encounter.
func selfRequired(team *models.Team, primary *models.Encounter) (penReq, critReq int) {
	bySlot := map[int]models.Loadout{}
	if primary != nil {
		for _, lo := range primary.Loadouts {
			bySlot[lo.Slot] = lo
		}
	}
	contexts := make([]pcContext, 0, len(team.Players))
	for _, p := range team.Players {
		contexts = append(contexts, newPCContext(p, bySlot[p.Slot]))
	}

	// Crit group total = base (everyone) + detected group sources.
	critGroup := esoref.CritBase
	for _, s := range esoref.CritGroupSources {
		var providers []pcContext
		for _, c := range contexts {
			if detectHit(c, s.Detect) {
				providers = append(providers, c)
			}
		}
		if len(providers) == 0 {
			continue
		}
		pct := s.Pct
		if s.PerElement {
			// Elemental Catalyst scales with the highest element count among wearers.
			elements := 0
			for _, c := range providers {
				if c.catalystElements > elements {
					elements = c.catalystElements
				}
			}
			pct = elements * esoref.ElementalCatalystPerElement
		}
		critGroup += pct
	}
	critReq = esoref.CritCap - critGroup
	if critReq < 0 {
		critReq = 0
	}

	// Pen group total = detected group sources + group-bucket pen_extra (Crusher).
	penGroup := 0
	for _, s := range esoref.PenGroupSources {
		var providers []pcContext
		for _, c := range contexts {
			if detectHit(c, s.Detect) {
				providers = append(providers, c)
			}
		}
		if len(providers) == 0 {
			continue
		}
		pen := s.Pen
		if s.PerWeaponDamage {
			// Anthelmir's Construct scales off the highest weapon damage among wearers.
			wd := 0
			for _, c := range providers {
				if c.weaponDamage > wd {
					wd = c.weaponDamage
				}
			}
			pen = int(math.Round(float64(wd) * esoref.AnthelmirPenPerWD))
		}
		if pen > 0 {
			penGroup += pen
		}
	}
	for _, s := range esoref.PenExtraSources {
		if s.Bucket != "group" {
			continue
		}
		for _, c := range contexts {
			if c.penExtra[s.Value] {
				penGroup += s.Pen
				break
			}
		}
	}
	penReq = esoref.PenTarget - penGroup
	if penReq < 0 {
		penReq = 0
	}
	return penReq, critReq
}

// missingSelfBuffs returns the labels of self-providable buffs (selfBuff=true)
// that no team member supplies group-wide, so each player must bring them on
// their own. Group coverage is checked against the primary encounter's loadouts.
func missingSelfBuffs(team *models.Team, primary *models.Encounter) []string {
	bySlot := map[int]models.Loadout{}
	if primary != nil {
		for _, lo := range primary.Loadouts {
			bySlot[lo.Slot] = lo
		}
	}
	contexts := make([]pcContext, 0, len(team.Players))
	for _, p := range team.Players {
		contexts = append(contexts, newPCContext(p, bySlot[p.Slot]))
	}
	var missing []string
	for _, b := range esoref.Buffs {
		if !b.SelfBuff {
			continue
		}
		covered := false
		for _, c := range contexts {
			if detectHit(c, b.Detect) {
				covered = true
				break
			}
		}
		if !covered {
			missing = append(missing, b.Label)
		}
	}
	return missing
}

// commaInt formats an integer with thousands separators (e.g. 18200 -> 18,200).
func commaInt(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
