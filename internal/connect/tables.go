package connect

// Log event groups: whether an entry starts or ends a condition.
var (
	GroupsStarting  = map[int]bool{1: true, 3: true, 9: true, 11: true, 20: true} // priority alarm, alarm, maintenance alarm, tamper, fault
	GroupsRestoring = map[int]bool{2: true, 4: true, 10: true, 12: true}
)

// Tampers that aren't zones, and faults, by log event code.
var TamperLogs = map[int]string{60: "Panel Box Tamper", 61: "Bell Tamper", 62: "Auxiliary Tamper",
	63: "Expander Tamper", 64: "Keypad Tamper", 110: "PSU Tamper", 121: "GSM Tamper"}

var FaultLogs = map[int]string{47: "AC Fail", 48: "Low Battery", 50: "Mains Over Voltage",
	51: "Telephone Line Fault", 52: "Fail to Communicate", 65: "Expander Trouble",
	66: "Remote Keypad Trouble", 96: "Expander Low Voltage", 97: "Supervision Fault",
	99: "RF Device Low Battery", 101: "Radio Jamming", 104: "Zone Fault", 105: "Zone Masked",
	107: "PSU AC Fail", 109: "PSU Low Output Fail"}

// ZoneFaultLogs take the zone as their parameter.
var ZoneFaultLogs = map[int]bool{97: true, 99: true, 104: true, 105: true}

var ZoneTypes = map[int]string{
	0: "Unused", 1: "Entry/Exit 1", 2: "Entry/Exit 2", 3: "Interior", 4: "Perimeter",
	5: "24hr Audible", 6: "24hr Silent", 7: "Audible PA", 8: "Silent PA", 9: "Fire Alarm",
	10: "Medical", 11: "24hr Gas Alarm", 12: "Auxiliary Alarm", 13: "24hr Tamper Alarm",
	14: "Exit Terminator", 15: "Keyswitch - Momentary", 16: "Keyswitch - Latching",
	17: "Security Key", 18: "Omit Key", 19: "Custom Alarm", 20: "Confirmed PA Audible",
	21: "Confirmed PA Silent",
}

// LogEvents names the log's event codes: 1-122 as published with the Connect protocol (the same in
// every decoder), then the rest from the panel firmware's own event text table (Premier Elite
// V6.06.03, Elite 64 LS1, from Texecom's flasher: entry n is code n+23, then 204-212 at its end),
// in plain words. Checked against the keypad's View Event Log on the Elite
// 64 (V6.06.02, 2026-12-07), which words them its own way: 113 "Com1 Rmt Command" (parameter: the
// COM port; with each remote arm or disarm and app write), 114 "User 005 Added" (a code set on a
// user without one; 84 "Code005 Changed" when one is changed), 115 "User 005 Deleted" (Delete
// User), 128 "No ATS Path" (group 9, then 10 when restored), 207-209 "REMOTPART1 Armed".
var LogEvents = map[int]string{
	1: "Entry/Exit 1", 2: "Entry/Exit 2", 3: "Interior", 4: "Perimeter", 5: "24hr Audible",
	6: "24hr Silent", 7: "Audible PA", 8: "Silent PA", 9: "Fire Alarm", 10: "Medical",
	11: "24hr Gas Alarm", 12: "Auxiliary Alarm", 13: "24hr Tamper Alarm", 14: "Exit Terminator",
	15: "Keyswitch - Momentary", 16: "Keyswitch - Latching", 17: "Security Key", 18: "Omit Key",
	19: "Custom Alarm", 20: "Confirmed PA Audible", 21: "Confirmed PA Silent", 22: "Keypad Medical",
	23: "Keypad Fire", 24: "Keypad Audible PA", 25: "Keypad Silent PA", 26: "Duress Code Alarm",
	27: "Alarm Active", 28: "Bell Active", 29: "Re-arm", 30: "Verified Cross Zone Alarm",
	31: "User Code", 32: "Exit Started", 33: "Exit Error (Arming Failed)", 34: "Entry Started",
	35: "Part Arm Suite", 36: "Armed with Line Fault", 37: "Open/Close (Away Armed)",
	38: "Part Armed", 39: "Auto Open/Close", 40: "Auto Arm Deferred",
	41: "Open After Alarm (Alarm Abort)", 42: "Remote Open/Close", 43: "Quick Arm",
	44: "Recent Closing", 45: "Reset After Alarm", 46: "Power O/P Fault", 47: "AC Fail",
	48: "Low Battery", 49: "System Power Up", 50: "Mains Over Voltage", 51: "Telephone Line Fault",
	52: "Fail to Communicate", 53: "Download Start", 54: "Download End",
	55: "Log Capacity Alert (80%)", 56: "Date Changed", 57: "Time Changed",
	58: "Installer Programming Start", 59: "Installer Programming End", 60: "Panel Box Tamper",
	61: "Bell Tamper", 62: "Auxiliary Tamper", 63: "Expander Tamper", 64: "Keypad Tamper",
	65: "Expander Trouble (Network error)", 66: "Remote Keypad Trouble (Network error)",
	67: "Fire Zone Tamper", 68: "Zone Tamper", 69: "Keypad Lockout", 70: "Code Tamper Alarm",
	71: "Soak Test Alarm", 72: "Manual Test Transmission", 73: "Automatic Test Transmission",
	74: "User Walk Test Start/End", 75: "NVM Defaults Loaded", 76: "First Knock",
	77: "Door Access", 78: "Part Arm 1", 79: "Part Arm 2", 80: "Part Arm 3",
	81: "Auto Arming Started", 82: "Confirmed Alarm", 83: "Prox Tag",
	84: "Access Code Changed/Deleted", 85: "Arm Failed", 86: "Log Cleared", 87: "iD Loop Shorted",
	88: "Communication Port", 89: "TAG System Exit (Batt. OK)", 90: "TAG System Exit (Batt. LOW)",
	91: "TAG System Entry (Batt. OK)", 92: "TAG System Entry (Batt. LOW)",
	93: "Microphone Activated", 94: "AV Cleared Down", 95: "Monitored Alarm",
	96: "Expander Low Voltage", 97: "Supervision Fault", 98: "PA from Remote FOB",
	99: "RF Device Low Battery", 100: "Site Data Changed", 101: "Radio Jamming",
	102: "Test Call Passed", 103: "Test Call Failed", 104: "Zone Fault", 105: "Zone Masked",
	106: "Faults Overridden", 107: "PSU AC Fail", 108: "PSU Battery Fail",
	109: "PSU Low Output Fail", 110: "PSU Tamper", 111: "Door Access", 112: "CIE Reset",
	113: "Remote Command", 114: "User Added", 115: "User Deleted", 116: "Confirmed PA",
	117: "User Acknowledged", 118: "Power Unit Failure", 119: "Battery Charger Fault",
	120: "Confirmed Intruder", 121: "GSM Tamper", 122: "Radio Config. Failure",
	// Past the published list, from the firmware's text (the original in a comment where reworded).
	123: "Auxiliary Fault", 124: "Battery Replaced" /* Batt Rep */, 125: "Port Forward", /* Port Fwd */
	126: "Mode", 127: "Recipe", 128: "No ATS Path", 129: "SmartCom",
	130: "ACK Received", 131: "ATS Fault", 132: "ATP Fault",
	133: "SmartCom Fault COM1" /* SCM Fault COM1 */, 134: "SmartCom Fault COM2",
	135: "ARC ATP Fault", 136: "ARC ATS Fault",
	137: "Remote Access Begin", // parameter: 100 Texecom Cloud Services, 101 and up an app user
	138: "Remote Access Denied",
	204: "Quick Part Arm 1", 205: "Quick Part Arm 2", 206: "Quick Part Arm 3",
	207: "Remote Part Arm 1", 208: "Remote Part Arm 2", 209: "Remote Part Arm 3",
	210: "Timed Part Arm 1", 211: "Timed Part Arm 2", 212: "Timed Part Arm 3",
}

// LogGroupWords are the words the panel puts after an event's text on the keypad ("REMOTE Armed",
// "ATS FLT Alarm"), by the log entry's group: the firmware's own table, which past 14 differs from
// the published group names (21 is Changed, not Omitted).
var LogGroupWords = map[int]string{
	1: "Alarm", 2: "Restore", 3: "Alarm", 4: "Restore", 5: "Disarmed", 6: "Armed", 7: "Omitted",
	8: "Reinstated" /* Un-Omit */, 9: "Alarm", 10: "Restore", 11: "Tamper", 12: "Restore",
	13: "Test Start", 14: "Test End", 15: "Tested", 16: "Started", 17: "Stopped", 18: "Start",
	19: "Deleted", 20: "Active", 21: "Changed", 22: "Open", 23: "Closed", 24: "Radio",
	25: "Restore", 26: "Added", 27: "On", 28: "Off", 29: "Pass", 30: "Fail",
}

// IsZoneLog reports whether a log entry's parameter is a zone number.
func IsZoneLog(code int) bool {
	return code <= 21 || code == 67 || code == 68 || ZoneFaultLogs[code]
}
