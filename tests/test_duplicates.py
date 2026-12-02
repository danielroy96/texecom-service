from texecom_mqtt.service import DUPLICATE_WINDOW_S, is_duplicate


def test_nothing_done_yet():
    assert not is_duplicate(None, "disarm", 0)


def test_repeat_within_window_is_dropped():
    assert is_duplicate(("disarm", 100.0), "disarm", 100.1)  # the double tap seen 2026-12-02
    assert is_duplicate(("arm_away", 100.0), "arm_away", 100 + DUPLICATE_WINDOW_S - 1)


def test_repeat_after_window_runs():
    assert not is_duplicate(("disarm", 100.0), "disarm", 100 + DUPLICATE_WINDOW_S + 1)


def test_disarm_arm_disarm_all_run():
    # Only the most recent success counts: after an arm, a disarm is never a duplicate.
    assert not is_duplicate(("arm_away", 100.0), "disarm", 101)
    assert not is_duplicate(("disarm", 100.0), "arm_away", 101)
