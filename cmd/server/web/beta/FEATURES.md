# Dark Crimson beta feature inventory

| Existing feature | Beta behavior |
| --- | --- |
| Owner login, logout, session expiry, private endpoints | Reuses the existing server checks and cookie. The server renders only the beta sign-in template until authorized. |
| Steam profile, Tracker.gg link | Migrated to the account menu and profile badge. |
| Twitch, Steam, Discord shortcuts and Twitch live indicator | Migrated to the account menu. |
| Competitive playlist ranks, badges, divisions and current MMR | Migrated to the rank cards. MMR uses the original conversion; unranked or missing MMR stays unavailable. |
| Additional playlists and season rewards | Adapted to the expandable statistics section. Displays matches, streak and placements when present. |
| Historical peaks, peak sync status and fresh-session MMR change | Adapted to the personal-best card, per-playlist records and rank cards. A cached stats response does not update the last fresh values. |
| Refresh, stale snapshots, API errors and retries | Reuses the same stats service and cache. Each request has a bounded timeout. After a refresh failure the last successful response remains visible. |
| MMR chart, range controls, comparison, scrubbing, replay, zoom and recent statistics | Adapted to authenticated D1 observations. Chart labels describe observed intervals. A collection interval can cover multiple matches. |
| History records, inferred outcomes and match-counter semantics | The records table preserves the API's interval categories and shows reported MMR deltas, with sorting, pagination and range filters. It does not treat MMR direction as a verified outcome or estimate win rate. |
| Demo-only rank guides, recovery/session and time-of-day analysis, minimap and gesture controls, range analysis, and rank-effect previews | Remain available in the original site and tools. Their example data and inferred thresholds are excluded from the real-data beta. Beta uses dates, zoom, playback and an accessible observation scrubber. |
| Original theme settings, theme unlock, switch effects, loader variants | Remain on the original site, linked from the account menu. The beta has its own Dark Crimson visuals, independent reduced-motion setting, and Sharingan startup animation. |
| Performance Lab | Beta measures startup, sampled frame pacing, long tasks when supported, resource/API timing, error counts, lifecycle and server aggregates. Loader replay and sanitized export are included. Original fault injection, isolation and rank simulation tools remain available at /debug. |
| Startup recovery | Statistics failures exit the loader and offer refresh. A separate startup watchdog releases the page if the app fails to initialize. |
