package memmap

import (
	"fmt"
	"strconv"
)

// Area programming, global options and communications on the Elite 64. All inferred: decoded
// from this panel's memory against the manual (INS176 sections 5.2, 5.3 and 5.7), with the
// evidence in docs/memory-map.md.

// areaOptions: 2-byte area masks from 0x0DD8, one per option, in the manual's order. The
// defaults fit: Remote arm and disarm, Panel speaker and Bell output for every area, the panel,
// bell and aux tampers for area A.
func areaOptions() Resource {
	type opt struct {
		n                     int
		key, label, sec, help string
	}
	opts := []opt{
		{30, "part_arm_enabled", "Part arm enabled", "Part arming", "These areas can be part armed."},
		{0, "auto_part_arm", "Auto part arm", "Part arming", "Arms fully if an entry/exit zone opens during the exit time, and part arm 1 if not."},
		{1, "part_arm_instant", "Part arm instant", "Part arming", "Part arming is instant instead of using the exit delay."},
		{2, "part_arm_silent", "Part arm silent", "Part arming", "No exit tones when part arming."},
		{24, "log_part_omits", "Log part omits", "Part arming", "When part armed, the zones left out are written to the log."},
		{22, "auto_arm", "Auto arm areas", "Arming", "After disarming, the area arms itself once nothing has moved for the auto arm delay (System timers)."},
		{23, "area_a_foyer", "Area A foyer", "Arming", "Area A arms itself once all these areas are armed, and disarms when any of them disarms."},
		{25, "multi_knock", "Multi knock area", "Arming", "Double-knock zones need the System options' multiple knock count instead of two."},
		{32, "fob_after_entry", "FOB after entry", "Arming", "A keyfob can only disarm once the entry delay has started."},
		{39, "no_arming_before", "No arming before B, C, D", "Arming", "Area A can't arm until these areas are armed (a vault before the strong room, before reception, for instance)."},
		{3, "remote_arm", "Remote arm", "Remote control", "Can be armed from Wintex or an app."},
		{4, "remote_disarm", "Remote disarm", "Remote control", "Can be disarmed from Wintex or an app."},
		{26, "udl_keypad", "UDL keypad", "Remote control", "Can be controlled from Wintex's on-line keypad."},
		{5, "panel_tamper", "Panel tamper", "Tampers", "Opening the panel's lid causes a tamper alarm in these areas."},
		{6, "bell_tamper", "Bell tamper", "Tampers", "A break in the bell tamper loop causes a tamper alarm in these areas."},
		{7, "aux_tamper", "Auxiliary tamper", "Tampers", "A break in the auxiliary tamper loop causes a tamper alarm in these areas."},
		{8, "panel_speaker", "Panel speaker", "Sounders", "The panel's speaker sounds for these areas' alarms, entry and exit."},
		{9, "bell_output", "Bell & strobe output", "Sounders", "The panel's Bell and Strobe outputs work for these areas' alarms."},
		{31, "bell_squawk", "Bell squawk", "Sounders", "The bell sounds once when these areas fully arm, twice on disarming, and five times on disarming after an alarm."},
		{27, "auto_chime", "Auto chime (C2A)", "Sounders", "Chime only works while custom output 2 stage A is on, rather than when someone turns chime on."},
		{34, "two_wire_smoke", "2-wire smoke", "Sounders", "A 2-wire smoke detector raises a fire alarm in these areas."},
		{10, "alarms_engineer_reset", "Alarms engineer reset", "Resets", "After an intruder alarm, only an engineer code (or the anti-code, if allowed) can reset these areas."},
		{11, "confirmed_reset", "Confirmed reset", "Resets", "After a confirmed alarm, only an engineer code (or the anti-code, if allowed) can reset these areas."},
		{12, "tamper_engineer_reset", "Tamper engineer reset", "Resets", "After a tamper alarm while unarmed, only an engineer code (or the anti-code) can reset these areas."},
		{13, "anti_code_reset", "Anti-code reset", "Resets", "The anti-code can reset these areas as well as an engineer code. Needs Alarms engineer reset too."},
		{35, "faults_engineer_reset", "Faults engineer reset", "Resets", "After any fault, only an engineer code (or the anti-code) can reset these areas."},
		{36, "no_ats_engineer_reset", "No ATS engineer reset", "Resets", "After a No ATS available fault, only an engineer code (or the anti-code) can reset these areas."},
		{37, "ac_fail_engineer_reset", "AC fail engineer reset", "Resets", "After a mains failure, only an engineer code (or the anti-code) can reset these areas."},
		{16, "ac_mains_fail", "AC mains fail", "Faults", "A mains failure shows on the keypads and gives a service tone every minute in these areas until someone acknowledges it."},
		{17, "arm_with_ac_fail", "Arm with AC fail", "Faults", "These areas can still be armed during a mains failure."},
		{14, "ats_path_faults", "ATS path faults", "Faults", "A fault on the alarm transmission system shows on the keypads and gives a service tone every 30 seconds in these areas."},
		{15, "arm_with_no_ats", "Arm with no ATS", "Faults", "These areas can still be armed during an alarm transmission system fault."},
		{38, "mask_when_armed", "Mask when armed", "Faults", "A detector being masked while armed registers a masking fault."},
		{18, "full_arm_comms", "Full arm coms", "Reporting", "Intruder alarms while fully armed are reported to the alarm receiving centre."},
		{19, "part_arm_comms", "Part arm coms", "Reporting", "Intruder alarms while part armed are reported to the alarm receiving centre."},
		{20, "unarmed_fire_comms", "Unarm fire coms", "Reporting", "Fire alarms while unarmed are reported. They're always reported while armed."},
		{21, "unarmed_tamper_comms", "Unarm tamper coms", "Reporting", "24-hour and tamper alarms and faults while unarmed are reported. They're always reported while armed."},
		{28, "confirm_in_entry", "Confirm in entry", "Reporting", "Confirmed alarms during the entry delay are reported. DD 243 needs this off."},
		{29, "confirm_after_entry", "Confirm after entry", "Reporting", "Confirmation is turned back on once the entry delay ends. DD 243 allows it only when people disarm with a fob, tag or similar."},
		{33, "armed_means_comms", "Armed = coms", "Reporting", "Reporting and alarm outputs for every area only work once all of these areas are armed."},
	}
	// Each was changed at the keypad (area D toggled) and read back on 2026-12-05 (docs/memory-map.md),
	// except these, left alone because they could cut remote access, raise a tamper, arm an area by
	// themselves, or drive a smoke detector's power. They were read at the keypad (all 40 matched) on
	// a page whose layout the others prove, so they're verified; since 2026-12-13 they can be changed,
	// once the change confirms its risk.
	risk := map[string]string{
		"remote_arm":     "Taking an area out stops the app, Home Assistant and Wintex arming it.",
		"remote_disarm":  "Taking an area out stops the app, Home Assistant and Wintex disarming it.",
		"udl_keypad":     "Taking an area out can stop the app's keypad working in that area.",
		"panel_tamper":   "Adding an area makes opening the panel's lid a tamper alarm there; taking one out stops the lid being watched.",
		"bell_tamper":    "Adding an area makes a bell tamper an alarm there, at once if the loop is open; taking one out stops the bell being watched.",
		"aux_tamper":     "Adding an area makes an auxiliary tamper an alarm there, at once if the loop is open; taking one out stops it being watched.",
		"auto_arm":       "The area will arm itself after disarming, once nothing has moved for the auto arm delay.",
		"auto_part_arm":  "Changes whether arming becomes a full arm or part arm 1, depending on whether an entry/exit zone opens.",
		"two_wire_smoke": "Changes how 2-wire smoke detectors raise alarms: a change can set off a fire alarm.",
	}
	fields := make([]Field, 0, len(opts))
	for _, o := range opts {
		fields = append(fields, Field{Key: o.key, Label: o.label, Kind: Bitmask, Base: 0x0DD8 + 2*o.n, Size: 2,
			Options: areas(4), Status: Verified, Risk: risk[o.key], Section: o.sec, Help: o.help,
			Ref: fmt.Sprintf("Area options %02d", o.n)})
	}
	return Resource{Key: "area_options", Label: "Area options", Count: 1, First: 1, Fields: fields}
}

func systemTimers() Resource {
	type timer struct {
		n                           int
		key, label, unit, sec, help string
	}
	timers := []timer{
		{0, "exit_settle", "Exit settle time", "s", "Arming", "With Entry/Exit or Exit terminator arming, how long detectors on the way out get to settle before the area arms."},
		{8, "defer_arming", "Defer arming by", "min", "Arming", "When someone enters a code as an area starts to time-arm, how long to put it off."},
		{9, "auto_arm", "Auto arm delay", "min", "Arming", "For Auto arm areas: how long with no movement before the area arms itself."},
		{1, "global_bell_delay", "Global bell delay", "min", "Bells and alarms", "The wait between an intruder alarm and the bell. Used when System config option 05 is Global bell time."},
		{2, "global_bell_duration", "Global bell duration", "min", "Bells and alarms", "How long the bell sounds. Used when System config option 05 is Global bell time."},
		{6, "abort", "Abort delay", "s", "Bells and alarms", "Disarming within this time after an intruder alarm reports an abort."},
		{26, "confirmation", "Confirmation delay", "min", "Bells and alarms", "After an intruder alarm, a second zone within this time is a confirmed alarm."},
		{34, "confirmed_pa", "Confirmed PA timer", "h", "Bells and alarms", "After a panic alarm, a second PA zone within this time is a confirmed PA."},
		{30, "fire_bell", "Fire bell delay", "min", "Bells and alarms", "After a fire alarm in one area, the sounders in every area start once this time passes."},
		{31, "forced_entry", "Forced entry delay", "s", "Bells and alarms", "After a guard zone activates, entry/exit zones with the Entry/Exit 2 attribute act as guard zones for this long."},
		{3, "double_knock", "Double knock delay", "s", "Zones", "Double-knock zones alarm when they activate twice within this time, or stay active for all of it."},
		{4, "beam_pair", "Beam pair time", "s", "Zones", "Beam-pair zones alarm when another in the same area activates within this time."},
		{5, "activity", "Activity delay", "h", "Zones", "Zones with the Activity attribute must activate within this time, or a fault shows when arming."},
		{24, "zone_response", "Zone response", "× 8 ms", "Zones", "How long a Quick response zone has to be active to count."},
		{27, "warning", "Warning delay", "min", "Zones", "A custom zone with Warning required that's still active after this time gives a warning tone or alarm."},
		{18, "soak_test", "Soak test time", "days", "Zones", "How long zones with the On test attribute stay on test."},
		{7, "courtesy", "Courtesy time", "s", "Outputs", "How long the Courtesy output stays on after the keypad is used or entry starts."},
		{11, "pulse_1", "Pulse period 1", "s", "Outputs", "How long outputs with the Pulse period 1 attribute stay on."},
		{12, "pulse_2", "Pulse period 2", "s", "Outputs", "How long outputs with the Pulse period 2 attribute stay on."},
		{13, "pulse_3", "Pulse period 3", "min", "Outputs", "How long outputs with the Pulse period 3 attribute stay on."},
		{21, "min_random", "Min. random time", "s", "Outputs", "The shortest time an output with the Random attribute stays on."},
		{22, "max_random", "Max. random time", "s", "Outputs", "The longest time an output with the Random attribute stays on."},
		{23, "door_strike", "Door strike time", "s", "Outputs", "How long Door strike outputs open for when a door-strike code is entered."},
		{15, "ac_off", "AC off delay", "min", "Power and service", "The wait between a mains failure and the keypads warning about it."},
		{16, "battery_test_period", "Battery test period", "h", "Power and service", "How often the panel tests the standby battery."},
		{17, "battery_test_time", "Battery test time", "s", "Power and service", "How long each battery test lasts."},
		{19, "service_interval", "Service interval", "weeks", "Power and service", "How often the panel asks for a service. 0 turns it off."},
		{14, "ats_fault", "ATS fault delay", "min", "Communications", "Delay before the keypad sounds a warning for a line or alarm transmission system (ATS) fault."},
		{20, "test_call", "Test call every", "h", "Communications", "Hours between test calls to the alarm receiving centre (ARC). Set 24 for daily calls or 0 to disable the interval. System config 24 selects the schedule."},
		{33, "poll_ip", "Poll IP every", "min", "Communications", "Interval in minutes between ComIP polls of the alarm receiving centre (ARC)."},
		{10, "menu_timeout", "Menu time out", "s", "Keypads", "How long a keypad stays in a menu with nothing pressed."},
		{25, "keypad_pa_delay", "Keypad PA delay", "s", "Keypads", "For keypads with PA is delayed: a code within this time cancels a 1 and 3 panic alarm."},
		{28, "keypad_lockout", "Keypad lock time", "s", "Keypads", "How long a keypad locks after too many wrong codes, when code tampers lock the keypad."},
		{29, "engineer_logoff", "Engineer log off delay", "min", "Keypads", "The engineer is logged off automatically after this long, unless there are tamper faults."},
		{32, "supervision", "Supervision time", "min", "Wireless", "How often Ricochet devices must report in before they're missing."},
		{35, "seismic_1", "Seismic timer 1", "s", "Zones", "For custom zones with seismic attributes (vault and safe detectors)."},
		{36, "seismic_2", "Seismic timer 2", "s", "Zones", "For custom zones with seismic attributes."},
		{37, "seismic_3", "Seismic timer 3", "s", "Zones", "For custom zones with seismic attributes."},
	}
	// The four left alone were read at the keypad (their values matched): verified, and changeable
	// since 2026-12-13 once the change confirms its risk.
	risk := map[string]string{
		"ats_fault":        "A delay of 0 suppresses the communications fault warning.",
		"service_interval": "Sets when the panel next asks for a service; a service due fault can stop arming.",
		"test_call":        "Changes how often the panel dials the alarm receiving centre.",
		"poll_ip":          "Changes how often a ComIP polls the alarm receiving centre.",
	}
	fields := make([]Field, 0, len(timers))
	for _, t := range timers {
		addr := 0x1020 + 2*t.n
		if t.n >= 32 {
			addr = 0x1B50 + 2*(t.n-32)
		}
		// Every timer was changed at the keypad and read back on 2026-12-05 (docs/memory-map.md), except
		// the four left alone for safety (communications and the service interval).
		fields = append(fields, Field{Key: t.key, Label: t.label, Kind: Int, Base: addr, Size: 2, Min: 0, Max: 999,
			Unit: t.unit, Status: Verified, Risk: risk[t.key], Section: t.sec, Help: t.help,
			Ref: fmt.Sprintf("System timers %02d", t.n)})
	}
	return Resource{Key: "system_timers", Label: "System timers", Count: 1, First: 1, Fields: fields}
}

// systemConfig: 59 two-way options as bits from 0x1070. A clear bit is the manual's first
// choice: option 01 reads Bell is an SAB (panel output 1 is a Bell SAB), 03 Auto BST, 05 Area
// bell time (area A's bell duration differs from the global one), 09 NVM unlocked.
func systemConfig() Resource {
	type cfg struct {
		n                  int
		key, label, sec    string
		first, second, hlp string
	}
	opts := []cfg{
		{0, "arm_fail_bell", "Arm fail", "Bells and sounders", "No bell on arm fail", "Bell on arm fail", "If an area fails to arm: an internal alarm and the strobe, or also the bell for 10 seconds."},
		{1, "bell_type", "Bell type", "Bells and sounders", "SAB (applies 0 V when active)", "SCB (removes 0 V when active)", "How the panel's Bell output drives the external sounder."},
		{5, "bell_timers", "Bell timers", "Bells and sounders", "Area bell time", "Global bell time", "Global: the global bell delay and duration in System timers. Area: each area's own, in Areas."},
		{26, "bell_trigger", "Bell starts on", "Bells and sounders", "First alarm", "Confirmed (second) alarm", "The external sounder can wait for a second alarm before sounding."},
		{27, "sounder_trigger", "Internal sounders start on", "Bells and sounders", "First alarm", "Confirmed (second) alarm", "Controls whether internal sounders wait for confirmation."},
		{55, "part_arm_squawk", "Bell squawk on part arm", "Bells and sounders", "Yes", "No", ""},
		{2, "clock", "Clock format", "Clock", "12-hour", "24-hour", "How the time is displayed on keypads."},
		{3, "summer_time", "Summer time", "Clock", "Automatic BST/GMT", "Manual", "Automatic BST/GMT moves the clock forward an hour on the last Sunday in March and back an hour on the last Sunday in October."},
		{31, "clock_source", "Clock source", "Clock", "Mains (50 Hz)", "Crystal", "The panel keeps time using the mains frequency or its internal crystal."},
		{4, "armed_areas", "When part armed", "Keypads", "Hide armed areas", "Show armed areas", "Whether armed areas and alarm information show before a code is entered."},
		{11, "chime_display", "Chime 2 and 3", "Keypads", "Tone only", "Tone and zone number", ""},
		{18, "area_names", "Area names", "Keypads", "A to H and I to P", "1 to 8 and I to P", ""},
		{20, "text_entry", "Text editing", "Keypads", "Manual", "Predictive", ""},
		{33, "armed_text", "Armed areas show as", "Keypads", "Letters", "Area text", "On the keypad's bottom line, such as Armed: AB.D or Armed: Garage."},
		{34, "en50131", "EN 50131 display", "Keypads", "Disabled", "Enabled", "Enabled: keypads show only the time, date and banner, and alerts only after a code. The bell doesn't sound for an alarm during entry."},
		{36, "keypad_scope", "Keypads show", "Keypads", "All areas", "Their own areas", ""},
		{56, "open_zones", "Open zones on keypads", "Keypads", "Hidden", "Shown", ""},
		{6, "omit_24h", "Omitting 24-hour zones", "Omitting and arming", "From any keypad", "Only from keypads in the zone's areas", ""},
		{7, "omits", "Omitted zones", "Omitting and arming", "Stay omitted", "Reinstated on disarm", "Whether omitted zones come back automatically when their area is next disarmed."},
		{12, "omit_tampers", "Omitting tampers", "Omitting and arming", "Not allowed", "Allowed", "EN 50131 grades 2 and 3 need Not allowed."},
		{14, "activity_fault", "Activity faults", "Omitting and arming", "Activity faults hidden when arming", "Activity faults shown when arming", "When a zone with the Activity attribute hasn't activated within the activity delay."},
		{15, "exit_errors", "Open zones when arming", "Omitting and arming", "Open zones hidden when arming", "Open zones shown when arming", ""},
		{43, "soak_warning", "Soak test warning when arming", "Omitting and arming", "Not shown", "Shown", ""},
		{44, "fob_battery", "Low keyfob battery when arming", "Omitting and arming", "Only log it", "Warn and ask to confirm", ""},
		{58, "remote_arming", "Remote arming", "Omitting and arming", "Timed (exit delay)", "Instant", "From Wintex or the apps. IA1501 and PD 6662 need Timed."},
		{9, "nvm", "Factory reset (NVM)", "Security", "Unlocked", "Locked", "Locked: the factory restart button can't reload defaults, so a lost engineer code means a new board."},
		{10, "engineer_access", "Engineer access", "Security", "Engineer code alone", "Needs a user to authorise it", "Controls whether a user must grant access before the engineer enters programming."},
		{16, "code_tampers", "Code tampers", "Security", "Disabled", "Enabled (24 wrong key presses)", "Controls whether invalid keypad entries can generate a code tamper. See System config 17 for the response."},
		{17, "code_tamper_response", "Code tamper response", "Security", "Tamper alarm", "Keypad lockout", "Keypad lockout uses the keypad lock time in System timers."},
		{19, "engineer_areas", "Engineer area select", "Security", "Automatic: all zones and tampers off", "Manual: only the chosen areas", "What's disabled while the engineer is in the programming menu."},
		{37, "grade", "Panel grade", "Security", "Grade 2", "Grade 3", "Grade 3 makes codes 5 or 6 digits and the anti-code 6 digits."},
		{52, "code_lockout", "Wrong codes", "Security", "No lockout", "Lock the keypad for 90 s after 10", "Controls the panel keypad lockout after repeated invalid codes. The app has separate limits."},
		{53, "pd6662_2010", "PD 6662:2010", "Security", "Disabled (PD 6662:2004)", "Enabled", ""},
		{21, "short_circuit", "Zone short circuit", "Zones", "Active", "Tamper", ""},
		{35, "confirm_zones", "Confirmation after entry", "Zones", "Two more zones", "One more zone", "How many more zones must activate after the entry delay for a confirmed alarm."},
		{39, "armed_mask", "Masking while armed", "Zones", "Fault", "Alarm", ""},
		{42, "expander_loss", "Lost expander", "Zones", "Tamper alarm, and its zones", "Tamper or fault only", ""},
		{45, "entry_stray", "Entry stray", "Zones", "Disabled", "Enabled", "For BS 8243 or EN 50131-1; option 46 chooses which."},
		{46, "bs_entry_stray", "BS entry stray", "Zones", "Disabled", "Enabled", "A second alarm during the notification period ends it at once, sending a confirmed alarm."},
		{47, "tamper_confirm", "Tamper after an alarm from the same device", "Zones", "Confirms", "Doesn't confirm", ""},
		{50, "confirmed_holdup", "Confirmed hold-up (PA)", "Zones", "Disabled", "Enabled", "A second PA, a tamper or a multi-action PA within the confirmed PA timer gives a confirmed PA."},
		{8, "comms_delay", "Comms delay when fully armed", "Reporting", "Report at once", "Wait for the comms delay", "Sets whether the area communications delay applies to an intruder alarm when fully armed."},
		{24, "test_call", "Test calls", "Reporting", "At the test call interval", "When control timer 4 starts", "Use the interval in System timers 20 or send a test call each time control timer 4 starts."},
		{28, "confirmed_report", "Confirmed alarms are reported", "Reporting", "At once", "After the abort delay", "Controls when the panel sends a confirmed alarm to the alarm receiving centre (ARC)."},
		{29, "abort_reset", "An aborted alarm can be reset by", "Reporting", "Engineer or anti-code", "Any user", "Who can reset an intruder alarm after an abort."},
		{51, "log_limit", "Log events from one source", "Reporting", "No limit", "At most 3", "Limit repeated entries from an individual source in the panel event log."},
		{38, "fob_pa", "Keyfob panic (buttons 1 and 2)", "Wireless", "Disabled", "Enabled", "Controls whether the two keyfob buttons can trigger a personal attack (PA) alarm."},
		{40, "fob_pa_sound", "Keyfob panic alarm", "Wireless", "Audible", "Silent", "Determines whether a keyfob PA activates the sounders."},
		{48, "fob_arming", "Keyfob arming", "Wireless", "One step", "Two steps", "Two-step arming requires confirmation. Choose the confirmation method in System config 49."},
		{49, "fob_second_step", "Second step for keyfob arming", "Wireless", "Confirm on a keypad", "A guard access zone", "The second step is confirmation at a keypad or activation of a Guard access zone."},
		{25, "battery_test", "Battery test", "Power", "Timed", "On disarm, or when timed", "Timed uses the battery test period. With On disarm, the panel tests at disarming or when the period expires, whichever comes first."},
		{41, "psu_battery", "PSU200XP battery faults", "Power", "Monitored", "Not monitored", ""},
		{54, "aux_input", "Panel aux input", "Power", "Tamper", "Fault", "How the panel logs and reports an activation of its auxiliary input."},
		{57, "battery_replacement", "Battery replacement mode", "Power", "Off", "In the master user's menu", "Makes Start Battery Replacement available to user 01 with the Master user type."},
		{13, "printing", "Printing", "Other", "Only when asked", "As events happen", ""},
		{32, "print_width", "Printer", "Other", "80 columns", "40 columns", ""},
		{22, "rr_input", "R/R input", "Other", "Reset only", "Silence, then reset", "For areas with Anti-code reset, applying 0 V to the remote reset input either resets the alarm or silences it until 0 V is applied a second time."},
		{23, "user_code_output", "User code outputs", "Other", "Pulse for the door strike time", "Toggle on and off", "How an assigned user output responds when the user enters their code."},
		{30, "av_output", "AV module outputs", "Other", "On automatically", "On manually", "Whether choosing a microphone remotely turns its output on."},
	}
	// Checked at the keypad on 2026-12-05 (docs/memory-map.md): 29 flipped there, with the keypad's
	// text for both states, so first = the bit clear. The other 30 were only read (their labels follow
	// the state the keypad showed, in bytes the flipped ones prove) and left alone for safety. Wintex's
	// own captions for the set bits agree (Bell is an SCB, Manual BST/GMT, NVM is LOCKED!, User +
	// Engineer...; checked 2026-12-13). Since then they can be changed, once the change confirms the
	// risk below.
	risk := map[int]string{
		1:  "The wrong bell type can sound the external bell, or stop it sounding in an alarm.",
		3:  "Manual mode requires a clock adjustment at each change between BST and GMT. Check any scheduled arming and disarming.",
		8:  "Changes when alarms are reported to the alarm receiving centre.",
		9:  "Locked: a lost engineer code can't be got round with the factory restart. Unlocking it again needs the engineer menu.",
		10: "Needs a user: the engineer can only get into programming once a user has entered their code.",
		16: "Enabled: 24 wrong key presses at a keypad raise a code tamper.",
		17: "Changes what a code tamper does: a tamper alarm, or locking the keypad.",
		19: "Changes which zones and tampers are switched off while the engineer is in the programming menu.",
		21: "Changes whether a shorted zone is an alarm or a tamper.",
		22: "Changes what the R/R (remote reset) input does.",
		23: "Changes how user code outputs (door strikes) behave.",
		24: "Changes when test calls are sent to the alarm receiving centre.",
		25: "Changes when the battery is tested: a test on every disarm loads the battery.",
		28: "Changes when confirmed alarms are reported to the alarm receiving centre.",
		30: "Changes whether choosing a microphone remotely turns its output on.",
		31: "The wrong clock source makes the panel's clock drift.",
		34: "Changes what the keypads show before a code, and whether the bell sounds for an alarm during entry.",
		37: "Grade 3 needs codes of 5 or 6 digits: 4-digit codes may stop working. It also turns on other grade 3 options.",
		38: "Changes whether pressing a keyfob's buttons 1 and 2 together raises a panic alarm.",
		40: "Changes whether a keyfob panic alarm sounds.",
		41: "Not monitored: faults on a PSU200XP's battery go unreported.",
		42: "Changes whether a lost expander's zones raise alarms.",
		44: "Changes whether a low keyfob battery stops arming until it's confirmed.",
		48: "Two steps: keyfobs arm only after a second confirmation.",
		49: "Changes how a two-step keyfob arming is confirmed.",
		52: "Changes whether wrong codes lock the keypad.",
		53: "Turns PD 6662:2010 rules on or off, which change how alarms are confirmed and reset.",
		54: "Changes whether the panel's aux input raises a tamper or a fault.",
		57: "Changes whether the master user can put the panel in battery replacement mode.",
		58: "Instant: arming from the app or Home Assistant sets at once, with no exit delay.",
	}
	fields := make([]Field, 0, len(opts))
	for _, o := range opts {
		// INS176 §5.3: options 40 and 49 only affect a keyfob when
		// its PA function or two-step arming is enabled, respectively.
		var used *OneOf
		switch o.n {
		case 40:
			used = &OneOf{Field: "fob_pa", In: []any{1}}
		case 49:
			used = &OneOf{Field: "fob_arming", In: []any{1}}
		}
		fields = append(fields, Field{Key: o.key, Label: o.label, Kind: Enum, Base: 0x1070 + o.n/8, Size: 1,
			Mask: 1 << (o.n % 8), Options: []Option{{0, o.first}, {1, o.second}}, Status: Verified, Risk: risk[o.n],
			Section: o.sec, Help: o.hlp, UsedWhen: used, Ref: fmt.Sprintf("System config %02d", o.n)})
	}
	return Resource{Key: "system_config", Label: "System config", Count: 1, First: 1, Fields: fields}
}

func systemOptions() Resource {
	opt := func(n int, key, label, sec, help string) Field {
		return Field{Key: key, Label: label, Kind: Int, Base: 0x1078 + n, Size: 1, Min: 0, Max: 255,
			Status: Inferred, Section: sec, Help: help, Ref: fmt.Sprintf("System options %02d", n)}
	}
	advisory := opt(0, "advisory_volume", "Advisory volume", "Panel speaker", "Entry, exit and warning tones from the panel's loudspeakers: 1 quietest, 8 loudest. Alarms are always full volume.")
	advisory.Offset, advisory.Min, advisory.Max, advisory.Status = 1, 1, 8, Verified
	chime := opt(1, "chime_volume", "Chime volume", "Panel speaker", "Chime tones from every loudspeaker: 1 quietest, 8 loudest.")
	chime.Offset, chime.Min, chime.Max, chime.Status = 1, 1, 8, Verified
	clock := opt(5, "clock_adjust", "Clock adjustment", "Clock", "At midnight the panel adds or subtracts this many seconds. Set 0 for no correction.")
	clock.Offset, clock.Min, clock.Max, clock.Unit = -50, -50, 50, "s a day"
	// Read at the keypad ("Adjust Clock By 50"), not changed.
	clock.Status, clock.Risk = Verified, "A daily correction affects scheduled events. Check whether another system already synchronises the panel clock."
	// Checked at the keypad on 2026-12-05 (docs/memory-map.md): all but the clock adjustment and the
	// modem level, left alone. Speaker tones live at 0x0C47 (Global Options 8), not 0x1A71.
	verified := func(f Field) Field { f.Status = Verified; return f }
	return Resource{Key: "system_options", Label: "System options", Count: 1, First: 1, Fields: []Field{
		advisory,
		chime,
		{Key: "speaker_tones", Label: "Speaker tones", Kind: Bitmask, Base: 0x0C47, Size: 1, Options: tones(), Status: Verified,
			Section: "Panel speaker", Ref: "Speaker tones", Help: "The tones the panel's own speaker plays."},
		verified(opt(2, "rearms", "Number of re-arms", "Alarms", "How many times a zone re-arms after alarms before it's locked out.")),
		verified(opt(3, "anti_code_resets", "Anti-code resets", "Alarms", "How many anti-code resets are allowed before only an engineer can reset. The count clears monthly or when the engineer code is used.")),
		verified(opt(4, "multiple_knocks", "Multiple knocks", "Alarms", "How many times a double-knock zone in a Multi knock area must activate before it alarms.")),
		verified(opt(6, "quick_count", "Quick count", "Alarms", "How many 10 ms pulses within 30 seconds set off a Quick response zone.")),
		clock,
		{Key: "modem_level", Label: "Modem level", Kind: Enum, Base: 0x107F, Size: 1, Status: Verified, // read at the keypad (00), not changed
			Risk:    "A wrong modem level can stop a Com2400 reaching the alarm receiving centre.",
			Options: []Option{{2, "+4 dB"}, {1, "+2 dB"}, {0, "0 dB"}, {7, "-2 dB"}, {6, "-4 dB"}, {5, "-6 dB"}, {4, "-8 dB"}, {3, "-10 dB"}},
			Section: "Communications", Ref: "System options 07", Help: "Adjusts the Com2400 modem signal level in decibels (dB)."},
		// Global Options 4, Monitor Hardware (firmware 0xC49DC, read in Ghidra 2026-12-11): one byte,
		// 0x1A71, with the screen's seven flags " P A O B A L B" as bits 0-6 (0 toggles them all).
		// 7F here: everything monitored, the factory default. Checked at the keypad 2026-12-14: No names
		// flag 1 "ATS Path Faults"; turning it off wrote 7E, and back 7F.
		{Key: "monitor_hardware", Label: "Monitor hardware", Kind: Bitmask, Base: 0x1A71, Size: 1, Status: Verified,
			Section: "Monitor hardware", Ref: "Monitor hardware",
			Options: []Option{{1, "ATS path faults"}, {2, "Power failure"}, {3, "Power outputs and charger"}, {4, "Bell tamper"},
				{5, "Aux tamper and fault"}, {6, "Panel lid tamper"}, {7, "Battery faults"}},
			Help: "Select the faults the panel monitors. Clearing an option stops the panel reporting that fault.",
			OptionHelp: map[int]string{
				1: "Faults on alarm transmission system (ATS) paths.",
				2: "Loss of the AC mains supply.",
				3: "Faults on the power outputs or battery charger.",
				4: "The external sounder’s tamper loop.",
				5: "The auxiliary input, configured in System config 54.",
				6: "The control panel cover tamper.",
				7: "Faults on the panel’s standby battery.",
			}},
	}}
}

// comms is the UDL/Digi Options menu, mapped from its editors in the firmware (2026-12-11,
// docs/memory-map.md "Communications"). Checked at the keypad on 2026-12-14: each
// text field had "1" typed and blanked again, each number changed and set back, and the bytes read
// back each time. The com ports and encrypted ports were checked on 2026-12-15 (below).
func comms() Resource {
	text := func(key, label string, base, size int, section, help string) Field {
		return Field{Key: key, Label: label, Kind: Text, Base: base, Size: size, Status: Verified, Section: section, Help: help}
	}
	// In the keypad's order: Digi Options and the MSN, UDL Options, Setup Modules (Radio-Pad, AV
	// module, GPRS data, SMS centres, modem), then Com Port Setup.
	fields := []Field{
		// Blind dialling (flag 4) on wrote 21 -> 29, off 21.
		{Key: "digi_options", Label: "Digi options", Kind: Bitmask, Base: 0x1580, Size: 1, Status: Verified,
			Section: "Digi", Ref: "Digi options",
			Risk: "With Digi enabled and an ARC set up, the panel starts dialling out on its next report.",
			Options: []Option{{1, "Digi enabled"}, {2, "Pulse dialling"}, {3, "Pulse after 3 attempts"}, {4, "Blind dialling"},
				{5, "Use MSN/pre-dial number"}, {6, "Dial all numbers"}},
			// The keypad shows the flags as " E P 3 B U A".
			Help: "How the communicator dials. Each option shows its keypad character.",
			OptionHelp: map[int]string{
				1: "E · Allow the communicator to report events to the programmed ARCs.",
				2: "P · Use pulse dialling from the first attempt.",
				3: "3 · Start with tone dialling. Switch to pulse after three failed attempts.",
				4: "B · Dial without waiting for a dial tone.",
				5: "U · Use the MSN/pre-dial number below. ComISDN answers only the programmed MSN.",
				6: "A · Continue to the other programmed ARCs even after one acknowledges the report.",
			}},
		text("msn_number", "MSN/pre-dial number", 0x1680, 24, "Digi",
			"The ISDN multiple subscriber number (MSN) or a dialling prefix such as 9 for an outside line. Enable Use MSN/pre-dial number in Digi options."),
		// UDL Options (firmware 0xC78A4): call-back numbers, then the password (16 bytes: its editor
		// copies 16, Connect's login takes 4-16 characters, and Wintex writes the account's UDL
		// password there), then these. UDL options weren't changed (the app's own UDL login depends on them); the
		// keypad's " * M D * * *" matched 06 (2026-12-14). The keypad shows the flags as " A M D L A K".
		{Key: "udl_password", Label: "UDL password", Kind: Secret, Base: 0x1668, Size: 16, Status: Verified,
			Section: "UDL", Ref: "UDL options", Secret: passwordText(16), PanelLogin: true,
			Risk: "The alarm service and Wintex log in to the panel with this password. If it changes, the service loses the panel until its own UDL password is changed to match.",
			Help: "What the alarm service and Wintex log in to the panel with. Change it at a keypad, and in the alarm service's settings at the same time."},
		{Key: "udl_options", Label: "UDL options", Kind: Bitmask, Base: 0x1678, Size: 1, Status: Verified,
			Section: "UDL", Ref: "UDL options",
			Risk: "Can stop the panel answering UDL, which this app and Wintex use to reach it.",
			Options: []Option{{1, "DL attended"}, {2, "Manual call-back"}, {3, "Call defeat on"}, {4, "Armed DL limited"},
				{5, "Any area armed"}, {6, "Online RKP = off"}},
			Help: "How Wintex connects for upload and download (UDL). The keypad uses A for two different options.",
			OptionHelp: map[int]string{
				1: "A · Require user authorisation before allowing remote download access.",
				2: "M · A user must start the call-back at the panel.",
				3: "D · If the caller hangs up and rings again within 30 seconds, answer straight away.",
				4: "L · Block download access while the system is armed.",
				5: "A · Block download access if any area is armed.",
				6: "K · Disable the online remote keypad (RKP) in Wintex.",
			}},
		// Rings 5 -> 56 -> 5, dial attempts 3 -> 4 -> 3, read back each time.
		{Key: "udl_rings", Label: "Rings before answering", Kind: Int, Base: 0x1679, Size: 1, Min: 0, Max: 255, Status: Verified,
			Section: "UDL", Ref: "UDL options", Help: "How many rings before the panel answers a UDL call."},
		{Key: "udl_dial_attempts", Label: "UDL dial attempts", Kind: Int, Base: 0x167A, Size: 1, Min: 0, Max: 255, Status: Verified,
			Section: "UDL", Ref: "UDL options", Help: "How many times the modem tries a UDL call-back. Zero prevents call-backs. This is separate from ARC dialling attempts."},
	}
	for i := range 3 {
		n := strconv.Itoa(i + 1)
		fields = append(fields, text("udl_callback_"+n, "Call-back number "+n, 0x1620+24*i, 24, "UDL",
			"A number the panel calls back for UDL."))
	}
	fields = append(fields,
		Field{Key: "radiopad_attempts", Label: "Radio-Pad attempts", Kind: Int, Base: 0x1A60, Size: 1, Min: 0, Max: 9, Status: Verified,
			Section: "Radio-Pad", Help: "How many times a Radio-Pad tries each number."})
	for i := range 3 {
		n := strconv.Itoa(i + 1)
		fields = append(fields,
			text("radiopad_"+n+"_primary", "Radio-Pad ARC "+n+" primary number", 0x19D0+32*i, 16, "Radio-Pad", "The Radio-Pad's number for ARC "+n+"."),
			text("radiopad_"+n+"_secondary", "Radio-Pad ARC "+n+" secondary number", 0x19E0+32*i, 16, "Radio-Pad", "Tried when the primary number fails."),
			text("radiopad_"+n+"_prefix", "Radio-Pad ARC "+n+" prefix", 0x1A61+2*i, 2, "Radio-Pad", "Sent before the Radio-Pad's numbers for ARC "+n+"."))
	}
	for i := range 3 {
		n := strconv.Itoa(i + 1)
		fields = append(fields, text("av_number_"+n, "AV number "+n, 0x1AD0+24*i, 24, "AV module",
			"A number the audio verification module calls after an alarm."))
	}
	fields = append(fields,
		Field{Key: "av_dial_attempts", Label: "AV dial attempts", Kind: Int, Base: 0x1B18, Size: 1, Min: 0, Max: 9, Status: Verified,
			Section: "AV module", Help: "How many times the AV module tries each number."},
		// The keypad shows "030 Minute(s)"; 300 saved 2C 01 (two bytes, low first).
		Field{Key: "av_redial_delay", Label: "AV re-dial delay", Kind: Int, Base: 0x1B19, Size: 2, Min: 0, Max: 999, Unit: "min", Status: Verified,
			Section: "AV module", Help: "The wait between the AV module's attempts, in minutes."},
		text("gprs_apn", "Access point name", 0x52C0, 32, "GPRS", "The mobile network's APN, for a communicator that reports over GPRS."),
		text("gprs_user", "GPRS user name", 0x52E0, 32, "GPRS", "The APN's user name."),
		// Setup GPRS Data (firmware 0xC97FC) edits it after the user name. Never changed at the keypad.
		Field{Key: "gprs_password", Label: "GPRS password", Kind: Secret, Base: 0x5300, Size: 32, Status: Inferred,
			Section: "GPRS", Secret: passwordText(32), Help: "The APN's password."})
	for i := range 2 {
		n := strconv.Itoa(i + 1)
		fields = append(fields, text("sms_centre_"+n, "SMS centre "+n, 0x1A30+16*i, 16, "Modules",
			"The text message service centre's number, for a communicator that sends texts (Setup Modules, SMS Centre "+map[int]string{0: "Pri.", 1: "Sec."}[i]+")."))
	}
	fields = append(fields,
		text("modem_setup", "Modem setup string", 0x1A50, 16, "Modules", "Sent to a modem unit when it starts."),
		// The keypad lists five speeds; 4800 saved 01, 2400 00.
		Field{Key: "modem_speed", Label: "Modem speed", Kind: Enum, Base: 0x1591, Size: 1, Status: Verified,
			Section: "Modules", Options: []Option{{0, "2400"}, {1, "4800"}, {2, "9600"}, {3, "19200"}, {4, "38400"}},
			Help: "The speed, in baud, the panel talks to a modem unit at."},
		// Com Port Setup (firmware 0xC64E0), in its order: item n < 3 at 0x167B + n (the onboard
		// digicom, com ports 1 and 2), com port 3 at 0x5A4E, the expansion port at 0x167E. Checked
		// at the keypad 2026-12-15, each set back to Nothing fitted: Crestron on com ports 2 and 3
		// wrote 0x167D and 0x5A4E 08, Speech module on the expansion port 0x167E 06, IRIS IP on the
		// onboard digicom 0x167B 05 (its place in that shorter list). Com port 1 carries the bridge,
		// so it wasn't changed: its address follows from items 0 and 2. A module that isn't fitted
		// raises faults: the onboard digicom's IRIS raised a telephone line fault, No ATS Path and a
		// Com 2 fault.
		Field{Key: "onboard_digicom", Label: "Onboard digicom", Kind: Enum, Base: 0x167B, Size: 1, Status: Verified,
			Section: "Com ports", Ref: "Com port setup", Risk: moduleRisk,
			Options: append(comModules()[:5:5], Option{5, "IRIS IP module"}), Help: "What the panel's own communicator is."},
		Field{Key: "com_port_1", Label: "Com port 1 module", Kind: Enum, Base: 0x167C, Size: 1, Status: Verified,
			Section: "Com ports", Ref: "Com port setup", Options: comModules(),
			Risk: "Com port 1 is how this app reaches the panel: anything but Nothing fitted (which speaks UDL and Connect) cuts the app off.",
			Help: "What's fitted to com port 1."},
		Field{Key: "com_port_2", Label: "Com port 2 module", Kind: Enum, Base: 0x167D, Size: 1, Status: Verified,
			Section: "Com ports", Ref: "Com port setup", Options: comModules(), Risk: moduleRisk, Help: "What's fitted to com port 2."},
		Field{Key: "com_port_3", Label: "Com port 3 module", Kind: Enum, Base: 0x5A4E, Size: 1, Status: Verified,
			Section: "Com ports", Ref: "Com port setup", Options: comModules(), Risk: moduleRisk,
			Help: "What's fitted to com port 3."},
		Field{Key: "expansion_port", Label: "Expansion port module", Kind: Enum, Base: 0x167E, Size: 1, Status: Verified,
			Section: "Com ports", Ref: "Com port setup", Risk: moduleRisk,
			Options: []Option{{0, "Nothing fitted"}, {1, "AV module"}, {2, "iD module"}, {3, "X10 module"}, {4, "Premier OP8"}, {5, "Memory module"}, {6, "Speech module"}},
			Help:    "What's fitted to the expansion port."},
		// Setup Modules' Encrypted Ports, kept with the com ports it's about. Checked at the keypad
		// 2026-12-15: the cursor names "Com Port 1-3"; COM3 on wrote 04, then 00. COM1 (the
		// bridge's port) wasn't touched.
		Field{Key: "encrypted_ports", Label: "Encrypted ports", Kind: Bitmask, Base: 0x5D14, Size: 1, Status: Verified,
			Section: "Com ports", Ref: "Setup modules 5",
			Risk:    "Encrypting a port whose module (or bridge) doesn't expect it cuts that link: com port 1 is how this app reaches the panel.",
			Options: []Option{{1, "Com port 1"}, {2, "Com port 2"}, {3, "Com port 3"}},
			Help:    "Select the COM ports that use encrypted communication with their modules. The encryption key stays on the panel."})
	return Resource{Key: "comms", Label: "Communications", Count: 1, First: 1, Fields: fields}
}

// moduleRisk goes with every module choice but com port 1's (which has its own).
const moduleRisk = "Selecting a module that is not fitted can raise a persistent communications fault. On the onboard digicom it can also raise a line fault."

// comModules are what Com Port Setup offers for com ports 1-3 (firmware text from 0x5398). The lab
// panel's keypad lists the first 16 and wraps: the firmware adds Texecom SPT only when RAM 0x3830
// holds 'c'.
func comModules() []Option {
	names := []string{"Nothing fitted", "Com300", "Com2400", "ComISDN", "ComIP", "Modem unit", "Radio-Pad (Com2)", "GSM module",
		"Crestron system", "SIP", "RadioPlus", "Inovonics (Com2)", "Emizon/WebWayOne", "X-10 control", "IRIS IP module", "SmartCom", "Texecom SPT"}
	out := make([]Option, len(names))
	for i, n := range names {
		out[i] = Option{i, n}
	}
	return out
}

// arcs are the alarm receiving centres Program Digi sets up (5 on V6). The firmware keeps ARCs 1-3
// and 4-5 in different blocks, so every field lists its addresses. Read from Program Digi's editor
// (0xC7F9E, 2026-12-11); all five ARCs hold the same factory values on the test panel, which fits.
// Checked at the keypad on 2026-12-15 on ARC 1 and ARC 4, one in each block:
// every field changed and set back, with the protocol set to Fast Format (the channel pages),
// Contact ID and SIA DC-09 (report areas, reports, client ID), then Disabled again. ARCs 2, 3 and 5
// follow by the strides.
func arcs() Resource {
	at := func(lo, hi, stride int) []int {
		a := make([]int, 5)
		for n := range a {
			if n < 3 {
				a[n] = lo + stride*n
			} else {
				a[n] = hi + stride*(n-3)
			}
		}
		return a
	}
	field := func(key, label string, kind Kind, addrs []int, size int, help string) Field {
		return Field{Key: key, Label: label, Kind: kind, Addrs: addrs, Size: size, Status: Verified, Section: "ARC", Help: help}
	}
	channels := func(from int) []Option {
		out := make([]Option, 8)
		for i := range out {
			out[i] = Option{i + 1, "Channel " + strconv.Itoa(from+i)}
		}
		return out
	}
	protocol := field("protocol", "Protocol", Enum, at(0x1582, 0x5CA5, 1), 1, "The reporting format or destination for this ARC.")
	protocol.Options = []Option{{0, "Disabled"}, {1, "Fast Format"}, {2, "Contact ID"}, {3, "SIA Level II"}, {4, "EasyCom pager"},
		{5, "SMS messaging"}, {6, "Speech module"}, {7, "Texecom Connect"}, {8, "SIA DC-09"}}
	protocol.Risk = "Changing the protocol can start or stop alarm reporting to this ARC."
	protocol.OptionHelp = map[int]string{
		0: "Disabled. The panel keeps the stored settings without sending reports to this ARC.",
		1: "Select the channels for reporting, restoring and open/close signals.",
		2: "Contact ID uses a three-digit event code. A qualifier distinguishes the event from its restore.",
		3: "SIA Level II uses separate codes for events and restores.",
		4: "Send reports to an EasyCom pager.",
		5: "Send SMS messages to the programmed mobile numbers. Set the SMS centre separately in Communications.",
		6: "A speech module plays recorded messages to the programmed numbers.",
		7: "Set up SmartCom IP before enabling Texecom Connect. Follow the keypad setup procedure for the Connect service.",
		8: "Use SIA DC-09 for IP reporting. Check the client ID and reporting details with the ARC.",
	}
	number := func(key, label string, addrs []int, help string) Field {
		f := field(key, label, Text, addrs, 24, help)
		f.Risk = "An incorrect destination can prevent reports reaching this ARC."
		return f
	}
	attempts := field("dial_attempts", "Dialling attempts", Int, at(0x1585, 0x5CA7, 1), 1, "How many times the panel tries this ARC's numbers. Zero prevents dialling.")
	attempts.Max = 255
	bits := func(key, label string, addrs []int, size int, section string, opts []Option, help string) Field {
		f := field(key, label, Bitmask, addrs, size, help)
		f.Section, f.Options = section, opts
		return f
	}
	reports := bits("reports", "Reports", at(0x159B, 0x5CB5, 1), 1, "ARC", []Option{{1, "Priority alarms"}, {2, "Normal alarms"},
		{3, "Open and close"}, {4, "Omit and reinstate"}, {5, "Maintenance"}, {6, "Tamper alarms"}, {7, "Test calls"}, {8, "Restores"}},
		// The keypad shows the flags as " P A O B M T C R".
		"Event groups sent to this ARC. The keypad letters are P, A, O, B, M, T, C and R in this order.")
	fields := []Field{
		protocol,
		number("primary_number", "Primary number", at(0x1520, 0x5C65, 24), "The number (or address) the panel reports to."),
		number("secondary_number", "Secondary number", at(0x17A0, 0x5CB7, 24), "Tried when the primary number fails."),
		field("account", "Account number", Text, at(0x1568, 0x5C95, 8), 6, "The panel's account at this ARC. Areas can have their own (Use area accounts)."),
		field("client_id", "Client ID", Text, at(0x0D58, 0x0D6A, 6), 6, "Identifies the client to the ARC for SIA DC-09 reporting."),
		attempts,
		reports,
		bits("config_1", "Config 1", at(0x1598, 0x5CB3, 1), 1, "ARC", []Option{{1, "Use area accounts"}, {2, "Use SIA I / UCP"},
			{3, "Enable Radio-Pad"}, {4, "Enable GSM"}, {5, "Activate AV"}, {6, "Use GSM first"}, {7, "Connect via IP"}, {8, "Send SIA text"}},
			// The keypad shows the flags as " A S R G V F I T".
			"Account, format and communicator options. Keypad order is A, S, R, G, V, F, I, T."),
		bits("config_2", "Config 2", at(0x5AE1, 0x5CE7, 1), 1, "ARC", []Option{{1, "Use com port 1"}, {2, "Use com port 2"},
			{3, "Use com port 3"}, {4, "Add push message"}, {5, "Log acknowledgements"}}, // the keypad's " 1 2 3 P A"
			"COM ports, push messages and acknowledgement logging. Keypad order is 1, 2, 3, P, A."),
		bits("report_areas", "Report areas", at(0x1592, 0x5CAF, 2), 2, "ARC", areas(4), "The areas whose events go to this ARC."),
		bits("reporting_1_8", "Reporting channels 1-8", at(0x1588, 0x5CA9, 1), 1, "Channels", channels(1),
			"For Fast Format: the channels this ARC is sent."),
		bits("restoring_1_8", "Restoring channels 1-8", at(0x158B, 0x5CAB, 1), 1, "Channels", channels(1),
			"The channels whose restores are sent."),
		bits("open_close", "Open/close on", at(0x158E, 0x5CAD, 1), 1, "Channels", channels(1),
			"Fast Format channels that carry open and close signals."),
		bits("reporting_9_16", "Reporting channels 9-16", at(0x5A28, 0x5CE9, 1), 1, "Channels", channels(9), "Fast Format channels sent to this alarm receiving centre (ARC)."),
		bits("restoring_9_16", "Restoring channels 9-16", at(0x5A2B, 0x5CEB, 1), 1, "Channels", channels(9), "Fast Format channels that report a restore when the condition clears."),
	}
	// INS176-15 pp. 94–95 and Program Digi on the Elite 64 (see
	// docs/memory-map.md). These are display hints. Stored values remain
	// readable and editable when the current protocol doesn't use them.
	for i := range fields {
		f := &fields[i]
		var active []any
		switch f.Key {
		case "protocol":
			continue
		case "client_id":
			active = []any{8}
		case "reporting_1_8", "reporting_9_16", "restoring_1_8", "restoring_9_16", "open_close":
			active = []any{1}
		case "reports", "report_areas":
			active = []any{2, 3, 4, 5, 6, 7, 8}
		case "config_1", "config_2":
			active = []any{1, 2, 3, 5, 6, 7, 8}
		case "account":
			active = []any{1, 2, 3, 4, 5, 6, 8}
		default:
			active = []any{1, 2, 3, 4, 5, 6, 7, 8}
		}
		f.UsedWhen = &OneOf{Field: "protocol", In: active}
	}
	return Resource{Key: "arcs", Label: "Alarm receiving centres", Count: 5, First: 1, Fields: fields}
}
