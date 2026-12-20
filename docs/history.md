# History the panel doesn't keep

With `data_dir` set (`/data` in the image: mount a volume there), the service keeps:

- **`log.jsonl`, the event log archive.** Every event Connect pushes is appended as it happens. On start (once UDL answers), and daily, all three logs are read from the panel and merged in: over UDL, since the snapshot that follows logs in anyway (500 entries in about 3.5 s; Connect takes about 15 s, ten entries a request). In between, "Read again" reads only the entries written since the last read, by the log's pointer, and the newest entry already held, which shows when the log has gone round or been cleared (then it's read whole). Entries match on (log, panel time, code, parameter, areas), counted, so an event the panel logs twice in a second is kept twice, and a restart neither loses nor repeats anything. A UDL login can add a "Download Start" to the panel's log, so that's about one a day. An entry that records a command the service sent (a set, unset, reset, omit or reinstate, clock change or PC output, from the app or Home Assistant) is kept with `"from_app": true` and who asked (`app_user`), worked out as it's archived: see `docs/api.md`, "Log entries from the app".
- **`snapshots/`, config snapshots.** All 32 KB of config memory, with every secret (the memory map's secret fields, its protected ranges and `gateway.protected`) and the logs zeroed, taken on start, daily, and 20 s after the panel logs "Site Data Changed" or "Installer Programming End". One is only kept when it differs from the last. The reads run at low priority, so arming never waits on them. A snapshot's time is when its read began, so a write the app made during the read is laid over it again when a backup is compared. At startup the latest one (same model and firmware) fills the settings cache, as stale bytes, so the dashboard has something to show while the panel isn't yet taking UDL logins.

- **`writes.jsonl`, the write journal.** Every write to config memory, with the bytes before and after and who asked, synced to disk before the write is sent. A line after it records how it went (`"result": "sent"` or `"failed"`, with `"error"`), so a write that never reached the panel isn't shown as made.

- **`tests.jsonl`, panel test runs** from the app: which test, who asked, whose code, when it started and ended, how it ended, and what each keypad screen showed on the way (never the keys).

- **`codeguard-*.json`, wrong-code counts,** so a restart doesn't reset a lockout.

- **`zones.json`, the zones in use:** each one's type, areas and name, as Connect's Get Zone Details last gave them, for this panel model and firmware. Reading them takes a request a zone (about 21 s for an Elite 64's 64), so a restart comes up on these at once and reads them again behind, at low priority: a zone renamed or taken out meanwhile is announced to Home Assistant again, or taken off. Without `data_dir` every start reads them before the alarm shows as available.

- **`zone-activity.json`, zone activations.** Counted from Connect's live zone events: how many times each zone has gone active, and when it was last active or in tamper, since `since`. Written every 30 s when it's changed. Without `data_dir` the counts start again with the service.

Neither holds a secret, but the snapshots are the panel's whole configuration: keep them on the VM, never in Git. A clock set before a power cut back to 2000-01-01 could, in theory, make two different events look the same; the archive would then keep only one of them.
