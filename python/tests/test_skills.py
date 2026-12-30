"""Route-level tests for the skill and skill-assignment surface."""

from __future__ import annotations

import json

import httpx
from deepnoodle.mobius import (
    Client,
    ClientOptions,
    SkillRequest,
    UpdateSkillRequest,
)

SKILL_DOC = (
    "---\n"
    "allowed_actions:\n"
    "  - github.create_review_comment\n"
    "---\n"
    "Check the diff and leave concise findings.\n"
)


def _client_with(handler) -> Client:
    return Client(
        ClientOptions(
            api_key="mbx_test",
            base_url="https://api.example.invalid",
            retry=0,
        ),
        transport=httpx.MockTransport(handler),
    )


def _skill(skill_id: str = "skill_1", source: str = "custom") -> dict:
    return {
        "id": skill_id,
        "name": "Pull request review",
        "source": source,
        "instructions": "Check the diff and leave concise findings.",
        "allowed_actions": ["github.create_review_comment"],
        "owner": {"kind": "team"},
        "visibility": "organization",
        "container": None,
        "posture": "team",
        "created_at": "2026-07-17T00:00:00Z",
        "updated_at": "2026-07-17T00:00:00Z",
    }


def test_skill_lifecycle_routes() -> None:
    seen: list[tuple[str, str]] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append((request.method, request.url.path))
        if request.method == "GET" and request.url.path == "/v1/skills":
            assert "include_system" not in request.url.params
            if "cursor" not in request.url.params:
                return httpx.Response(
                    200, json={"items": [_skill()], "has_more": True, "next_cursor": "c2"}
                )
            assert request.url.params["cursor"] == "c2"
            return httpx.Response(200, json={"items": [_skill("skill_2")], "has_more": False, "next_cursor": None})
        if request.method == "POST":
            assert json.loads(request.content)["name"] == "Pull request review"
            return httpx.Response(201, json=_skill())
        if request.method == "PATCH":
            body = json.loads(request.content)
            assert body == {"instructions": "Be brief."}
            return httpx.Response(200, json=_skill())
        if request.method == "DELETE":
            return httpx.Response(204)
        return httpx.Response(200, json=_skill())

    client = _client_with(handler)
    page = client.list_skills()
    assert [s.id for s in page.items] == ["skill_1", "skill_2"]
    req = SkillRequest(
        name="Pull request review",
        instructions="Check the diff and leave concise findings.",
    )
    client.create_skill(req)
    client.get_skill("skill_1")
    client.update_skill("skill_1", UpdateSkillRequest(instructions="Be brief."))
    client.delete_skill("skill_1")
    client.close()

    assert [p for _, p in seen[3:]] == ["/v1/skills/skill_1"] * 3
    assert [m for m, _ in seen[3:]] == ["GET", "PATCH", "DELETE"]


def test_import_sends_document_verbatim() -> None:
    bodies: list[dict] = []

    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/skills/import"
        bodies.append(json.loads(request.content))
        return httpx.Response(201, json=_skill())

    client = _client_with(handler)
    skill = client.import_skill(
        SKILL_DOC,
        name="Pull request review",
        files={"references/style.md": "Be brief."},
    )
    client.close()

    assert bodies == [
        {
            "content": SKILL_DOC,
            "name": "Pull request review",
            "files": {"references/style.md": "Be brief."},
        }
    ]
    assert skill.source == "custom"


def test_import_omits_name_when_not_given() -> None:
    bodies: list[dict] = []

    def handler(request: httpx.Request) -> httpx.Response:
        bodies.append(json.loads(request.content))
        return httpx.Response(201, json=_skill())

    client = _client_with(handler)
    client.import_skill("Just instructions.")
    client.close()

    assert bodies == [{"content": "Just instructions."}]


def test_replace_agent_skill_assignments_preserves_order() -> None:
    bodies: list[dict] = []

    def handler(request: httpx.Request) -> httpx.Response:
        assert (
            request.url.path
            == "/v1/agents/agent_1/skills"
        )
        if request.method == "GET":
            more = "cursor" not in request.url.params
            return httpx.Response(
                200,
                json={
                    "items": [
                        {
                            "agent_id": "agent_1",
                            "skill_id": "skill_2" if more else "skill_1",
                            "enabled": True,
                            "position": 0 if more else 1,
                            "created_at": "2026-07-17T00:00:00Z",
                        }
                    ],
                    "has_more": more,
                    "next_cursor": "c2" if more else None,
                },
            )
        bodies.append(json.loads(request.content))
        return httpx.Response(
            200,
            json={
                "items": [
                    {
                        "agent_id": "agent_1",
                        "skill_id": "skill_2",
                        "enabled": True,
                        "position": 0,
                        "created_at": "2026-07-17T00:00:00Z",
                    },
                    {
                        "agent_id": "agent_1",
                        "skill_id": "skill_1",
                        "enabled": True,
                        "position": 1,
                        "created_at": "2026-07-17T00:00:00Z",
                    },
                ],
                "has_more": False,
                "next_cursor": None,
            },
        )

    client = _client_with(handler)
    assigned = client.list_agent_skill_assignments("agent_1")
    assert [a.skill_id for a in assigned.items] == ["skill_2", "skill_1"]
    page = client.replace_agent_skill_assignments("agent_1", ["skill_2", "skill_1"])
    client.close()

    assert bodies == [{"skill_ids": ["skill_2", "skill_1"]}]
    assert [a.skill_id for a in page.items] == ["skill_2", "skill_1"]


def test_replace_agent_skill_assignments_sends_empty_set() -> None:
    bodies: list[dict] = []

    def handler(request: httpx.Request) -> httpx.Response:
        bodies.append(json.loads(request.content))
        return httpx.Response(200, json={"items": [], "has_more": False, "next_cursor": None})

    client = _client_with(handler)
    client.replace_agent_skill_assignments("agent_1", [])
    client.close()

    assert bodies == [{"skill_ids": []}]
