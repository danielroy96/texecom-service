"""Area state for Home Assistant, from the panel's pushed events and ASTATUS polls.

Rules come from tests on this panel and from metaljay/ha-texecom's field notes on the Simple
Protocol (docs/alarm-bridge.md):
- ASTATUS only says armed (Y) or not (N). It can't see an exit delay, an entry delay or an alarm.
- An alarm in a disarmed area ends with a code entry ('"U'), not a '"D'.
- After our own session the panel releases held-back events in a burst, ~30 s or more later.
  An exit/armed event held back from before our disarm would wrongly re-arm the area, so those
  are ignored for a while after we disarm.
"""
from __future__ import annotations

from dataclasses import dataclass, field

# Home Assistant alarm_control_panel states
DISARMED = "disarmed"
ARMING = "arming"
ARMED_AWAY = "armed_away"
PENDING = "pending"
TRIGGERED = "triggered"
UNKNOWN = "unknown"

EVENT_STATES = {
    "exit": ARMING,
    "armed": ARMED_AWAY,
    "disarmed": DISARMED,
    "entry": PENDING,
    "alarm": TRIGGERED,
}

# Longest exit delay we'd believe before trusting ASTATUS's "not armed" (an arm that failed or
# was cancelled at the keypad without a '"D').
EXIT_MAX_S = 180.0
# How long held-back exit/armed events are ignored after our own disarm.
SUPPRESS_AFTER_DISARM_S = 180.0


@dataclass
class Area:
    number: int
    state: str = UNKNOWN
    since: float = 0.0
    code_entered: bool = False
    suppress_until: float = field(default=0.0)

    def _set(self, state: str, now: float) -> bool:
        if state == self.state:
            return False
        self.state, self.since = state, now
        if state != TRIGGERED:
            self.code_entered = False
        return True

    def on_event(self, kind: str, now: float) -> bool:
        """A pushed area event. Returns True if the state changed."""
        if kind in ("exit", "armed") and now < self.suppress_until:
            return False
        if kind == "disarmed":
            self.suppress_until = 0.0
        return self._set(EVENT_STATES[kind], now)

    def on_code(self, now: float) -> bool:
        """Someone entered a code. During an alarm that's what ends it (no '"D' follows)."""
        if self.state == TRIGGERED:
            self.code_entered = True
        return False

    def on_status(self, armed: bool, now: float) -> bool:
        """Reconcile with an ASTATUS answer (Y/N for this area)."""
        if armed:
            if self.state in (UNKNOWN, DISARMED, ARMING):
                return self._set(ARMED_AWAY, now)
            return False
        if self.state in (UNKNOWN, ARMED_AWAY):
            return self._set(DISARMED, now)
        if self.state == TRIGGERED and self.code_entered:
            return self._set(DISARMED, now)
        if self.state == ARMING and now - self.since > EXIT_MAX_S:
            return self._set(DISARMED, now)
        return False

    def on_own_command(self, action: str, now: float) -> bool:
        """The panel said OK to our own arm or disarm."""
        if action == "disarm":
            self.suppress_until = now + SUPPRESS_AFTER_DISARM_S
            return self._set(DISARMED, now)
        if action == "arm_away":
            self.suppress_until = 0.0
            return self._set(ARMING, now)
        raise ValueError(action)
