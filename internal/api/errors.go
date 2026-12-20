package api

// The "code" in an error's JSON body: what went wrong, for the app to say in its own words. The
// app (texecom-dashboard, app/utils/errors.ts) keeps a message for each, so a change here needs
// one there.
const (
	CodeUDLBusy        = "udl_busy"       // the panel isn't taking UDL just now; "retry_after" says when to try
	CodeUDLRefused     = "udl_refused"    // the panel refused the UDL login
	CodeBusy           = "busy"           // another action (a write, a test, a key sequence) is under way
	CodeWrongCode      = "wrong_code"     // the panel code isn't accepted for this; "tries_left" before a lockout
	CodeLockedOut      = "locked_out"     // too many wrong codes; "retry_after" in seconds
	CodeRefused        = "refused"        // the panel refused the command
	CodeNotUnset       = "not_unset"      // an area isn't unset
	CodeNotSet         = "not_set"        // the area is already unset
	CodeZonesOpen      = "zones_open"     // open zones would spoil the arm; "zones" lists them
	CodeResetNeeded    = "reset_required" // an engineer or anti-code reset is due before the area can be set
	CodeNotReset       = "not_resettable"
	CodeEngineerReset  = "engineer_reset" // only an engineer code or the anti-code at a keypad may reset it
	CodeNoArea         = "no_area"
	CodeNotOmittable   = "not_omittable"
	CodeAlreadyOmitted = "already_omitted"
	CodeNotOmitted     = "not_omitted"
	CodeNotConfirmed   = "not_confirmed" // the panel took the command but didn't show the change
	CodeNotMapped      = "not_mapped"    // where the panel keeps it isn't known yet
	CodeTimeArming     = "time_arming"   // the control timer arms or disarms areas; "arms" and "disarms" list them
	CodeChangedSince   = "changed_since" // the panel changed since that write, so it isn't undone
	CodeSecret         = "secret"        // a code change can't be undone
	CodeNotSent        = "not_sent"      // that write didn't reach the panel, so there's nothing to undo
	CodeInUse          = "in_use"        // the new code clashes with another user's
	CodeProtectedUser  = "protected_user"
	CodeRunning        = "running"      // a test is already running
	CodeNotRunning     = "not_running"  // no test is running
	CodeNotStarted     = "not_started"  // the test didn't start; "run" says why
	CodeConfirmRisk    = "confirm_risk" // a risky setting would change; "risks" names them. Send again with confirm_risk
	CodeSnapshotDue    = "snapshot_due" // the panel changed since the latest snapshot and a new one is due: compare again shortly

	// A change's Home Assistant sign-in (gateway.home_assistant, X-Home-Assistant-Token).
	CodeSignInRequired    = "signin_required"    // no sign-in, or Home Assistant doesn't accept it (expired, signed out): sign in again
	CodeNotAdmin          = "not_admin"          // the user isn't a Home Assistant admin
	CodeNotAllowed        = "not_allowed"        // the user isn't one of gateway.home_assistant.users
	CodeSignInPaused      = "signin_paused"      // too many rejected sign-ins lately; "retry_after" in seconds
	CodeSignInUnavailable = "signin_unavailable" // Home Assistant couldn't be asked
)
