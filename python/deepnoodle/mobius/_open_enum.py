"""The base of every generated string enum.

Mobius adds values to some enums over time, and the spec tells clients what
to do with a value they do not know. A model must still parse so that the
caller can apply that rule, so an unknown string becomes a member of its own
instead of a validation error. Known values are the usual members.
"""

from __future__ import annotations

from enum import StrEnum


class OpenStrEnum(StrEnum):
    @classmethod
    def _missing_(cls, value: object) -> OpenStrEnum | None:
        if not isinstance(value, str):
            return None
        member = str.__new__(cls, value)
        member._name_ = value
        member._value_ = value
        return member
