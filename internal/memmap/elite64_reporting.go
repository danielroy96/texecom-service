package memmap

import "github.com/danielroy96/texecom-service/internal/connect"

// Report codes: what the panel sends an alarm receiving centre for each zone type and each other
// event. Each setting is an index into one of the panel's code tables (contactIDCodes, siaCodes),
// not the code itself, as Wintex's report-code editor stores it.
//
// Placed from Wintex's own editor (its form at 0x67CD23 sets the addresses for panel type 0x13,
// the Elite 64; the editor reads events from 103 on out of the second tables at 0x5950 and
// 0x5982), and checked against Wintex's Elite 64 V6 default image: every zone type's codes and
// 106 of the first 109 events' match the defaults Wintex itself lists, the rest being codes the
// image sets where Wintex's list has none. Verified on the lab's Elite 64 (V6.06.02, 2026-12-15):
// read back, its code tables are the defaults byte for byte, every zone type and event holds the
// default code at the address placed here, and it programs all 117 of Wintex's events (the
// default image stops at 109). Writable behind a risk: a wrong code sends the ARC the wrong alarm.
//
// Contact ID reports a restore with the same code as the alarm (its qualifier says which), so a
// zone type has one Contact ID code for alarm and restore and one for bypass and unbypass. SIA
// has a code for each.

const (
	reportZoneTypes = 22  // zone types 0-21, the rows of 0x1B80
	reportEvents64  = 117 // the events V6.06 programs (Wintex's longest list; the V6 default image has 109)
	reportSpill     = 103 // events from here on live in the second tables
)

const reportRisk = "The alarm receiving centre acts on these codes: a wrong one reports a different alarm (a fire as a burglary), or none. Send a test call after changing them."

func reportField(key, label, section string, opts []Option, f Field) Field {
	f.Key, f.Label, f.Kind, f.Size, f.Status, f.Section, f.Options = key, label, Enum, 1, Verified, section, opts
	f.Risk = reportRisk
	return f
}

func zoneReports() Resource {
	names := make([]string, reportZoneTypes)
	for i := range names {
		names[i] = connect.ZoneTypes[i]
	}
	return Resource{Key: "zone_reports", Label: "Zone report codes", Count: reportZoneTypes, First: 0, Names: names, Fields: []Field{
		reportField("contact_id", "Contact ID alarm and restore", "Contact ID", contactIDCodes, Field{Base: 0x1B80, Stride: 1,
			Help: "The Contact ID event code sent when a zone of this type alarms, and again (as a restore) when it's restored."}),
		reportField("contact_id_bypass", "Contact ID bypass and unbypass", "Contact ID", contactIDCodes, Field{Base: 0x1C00, Stride: 1,
			Help: "The Contact ID event code sent when a zone of this type is omitted, and again when the omit ends."}),
		reportField("sia_alarm", "SIA alarm", "SIA", siaCodes, Field{Base: 0x1C20, Stride: 2,
			Help: "The SIA code sent when a zone of this type alarms."}),
		reportField("sia_restore", "SIA restore", "SIA", siaCodes, Field{Base: 0x1C21, Stride: 2,
			Help: "The SIA code sent when a zone of this type is restored."}),
		reportField("sia_bypass", "SIA bypass", "SIA", siaCodes, Field{Base: 0x1D20, Stride: 2,
			Help: "The SIA code sent when a zone of this type is omitted."}),
		reportField("sia_unbypass", "SIA unbypass", "SIA", siaCodes, Field{Base: 0x1D21, Stride: 2,
			Help: "The SIA code sent when a zone of this type stops being omitted."}),
	}}
}

func eventReports() Resource {
	n := reportEvents64
	cid, alarm, restore := make([]int, n), make([]int, n), make([]int, n)
	for e := range n {
		if e < reportSpill {
			cid[e] = 0x1B80 + reportZoneTypes + e
			alarm[e] = 0x1C20 + 2*(reportZoneTypes+e)
		} else {
			cid[e] = 0x5950 + e - reportSpill
			alarm[e] = 0x5982 + 2*(e-reportSpill)
		}
		restore[e] = alarm[e] + 1
	}
	return Resource{Key: "event_reports", Label: "Event report codes", Count: n, First: 0, Names: reportEvents[:n], Fields: []Field{
		reportField("contact_id", "Contact ID", "Contact ID", contactIDCodes, Field{Addrs: cid,
			Help: "The Contact ID event code sent for this event, and for its restore where it has one."}),
		reportField("sia_alarm", "SIA", "SIA", siaCodes, Field{Addrs: alarm,
			Help: "The SIA code sent when this event happens."}),
		reportField("sia_restore", "SIA restore", "SIA", siaCodes, Field{Addrs: restore,
			Help: "The SIA code sent when this event ends, where it has an end."}),
	}}
}

// reportCodeFields are the report-code settings, which the derived models don't place yet.
var reportCodeFields = []string{
	"zone_reports.contact_id", "zone_reports.contact_id_bypass", "zone_reports.sia_alarm", "zone_reports.sia_restore",
	"zone_reports.sia_bypass", "zone_reports.sia_unbypass",
	"event_reports.contact_id", "event_reports.sia_alarm", "event_reports.sia_restore",
}
