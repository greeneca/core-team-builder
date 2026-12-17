-- Migration 064: keep a team's run at the same local hour across DST
--
-- Idempotent. schedule_days/schedule_time used to be stored in UTC, so when a
-- zone's daylight saving time started or ended the run slid by an hour in local
-- time. Teams now also carry the IANA zone (e.g. 'America/New_York') the
-- schedule is expressed in; when set, schedule_days + schedule_time are that
-- zone's wall-clock values and the next run is computed in that zone.
--
-- '' means a legacy row: days/time are still UTC. The web app rewrites such a
-- schedule into the saver's zone (same instant) the next time it is saved.

ALTER TABLE teams
    ADD COLUMN IF NOT EXISTS schedule_timezone TEXT NOT NULL DEFAULT '';
