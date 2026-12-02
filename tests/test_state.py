from texecom_mqtt.state import (
    ARMED_AWAY, ARMING, DISARMED, EXIT_MAX_S, PENDING, TRIGGERED, UNKNOWN, Area,
)


def test_status_sets_initial_state():
    a = Area(1)
    assert a.state == UNKNOWN
    assert a.on_status(False, 0) and a.state == DISARMED
    b = Area(2)
    assert b.on_status(True, 0) and b.state == ARMED_AWAY


def test_keypad_arm_then_disarm():
    a = Area(1, DISARMED)
    a.on_event("exit", 1)
    assert a.state == ARMING
    a.on_status(False, 10)  # ASTATUS can't see the exit delay
    assert a.state == ARMING
    a.on_event("armed", 30)
    assert a.state == ARMED_AWAY
    a.on_event("entry", 100)
    assert a.state == PENDING
    a.on_event("disarmed", 110)
    assert a.state == DISARMED


def test_missed_events_are_reconciled_by_status():
    a = Area(1, ARMED_AWAY)
    assert a.on_status(False, 0) and a.state == DISARMED
    b = Area(1, ARMING, since=0)
    assert not b.on_status(False, EXIT_MAX_S - 1)
    assert b.on_status(False, EXIT_MAX_S + 1) and b.state == DISARMED


def test_alarm_ends_with_a_code_then_not_armed():
    a = Area(1, DISARMED)
    a.on_event("alarm", 0)
    assert a.state == TRIGGERED
    a.on_status(False, 5)
    assert a.state == TRIGGERED  # no code yet: keep showing the alarm
    a.on_code(10)
    assert a.on_status(False, 15) and a.state == DISARMED


def test_held_back_arm_events_after_our_disarm_are_ignored():
    a = Area(1, ARMED_AWAY)
    a.on_own_command("disarm", 0)
    assert a.state == DISARMED
    assert not a.on_event("exit", 30)
    assert not a.on_event("armed", 31)
    assert a.state == DISARMED
    a.on_event("disarmed", 32)  # a real disarm clears the suppression
    a.on_event("exit", 40)
    assert a.state == ARMING


def test_own_arm():
    a = Area(1, DISARMED)
    assert a.on_own_command("arm_away", 0) and a.state == ARMING
