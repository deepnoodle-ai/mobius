"""Generated enums accept values they do not know, so a newer server parses."""

from __future__ import annotations

import pytest
from pydantic import ValidationError

from deepnoodle.mobius._api.models import (
    ChannelLiveReplyStep,
    ChannelLiveReplyStepState,
)


def test_unknown_step_state_parses() -> None:
    step = ChannelLiveReplyStep.model_validate({"id": "s1", "label": "Reading", "state": "paused"})
    assert step.state == "paused"
    assert isinstance(step.state, ChannelLiveReplyStepState)
    assert step.model_dump(mode="json")["state"] == "paused"


def test_known_step_state_is_the_member() -> None:
    step = ChannelLiveReplyStep.model_validate({"id": "s1", "label": "Reading", "state": "done"})
    assert step.state is ChannelLiveReplyStepState.done


def test_non_string_state_is_still_rejected() -> None:
    with pytest.raises(ValidationError):
        ChannelLiveReplyStep.model_validate({"id": "s1", "label": "Reading", "state": 3})
