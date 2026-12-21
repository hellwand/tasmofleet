"""Checks the ingress path of the Home Assistant app from inside Home Assistant Core (#443).

Run by tools/ha-app-devcontainer-test.sh in the `homeassistant` container of the throwaway devcontainer, never on a
household instance: `docker exec -i homeassistant python3 - <mode> <ingress entry> < this file`. It needs nothing but
the Python of Core (aiohttp). Core's own SUPERVISOR_TOKEN is read from the environment of that container; it is
never printed. The users and passwords below are fake, and so is everything they create: the container is deleted at
the end of the run.

Modes (each prints `ok: ...` lines and exits non-zero with a message on stderr at the first failure):
  onboard  create the owner (the first user) through Core's onboarding
  owner    the owner opens the app through Core and the Supervisor: an ingress session, 200 on a page that only a
           Home Assistant administrator may open, a POST with the form token is accepted and a forged one refused, the redirect and the links keep the ingress path, and the live
           stream ends at the app's recheck and opens again
  member   a user who is not an administrator is refused by Core, and a session made for that user with Core's own
           Supervisor token is refused by the Supervisor (panel_admin: 403)
"""

import asyncio
import html
import json
import os
import re
import sys
import time

import aiohttp

BASE = "http://127.0.0.1:80"  # Core as the Supervisor and the browser reach it in the devcontainer
CLIENT = BASE + "/"
OWNER = ("owner", "fake-owner-pw-1")
MEMBER = ("uma", "fake-member-pw-1")
SLUG = "local_tasmofleet"
# The stream of a Home Assistant user ends at every recheck (SSERecheck, 20 s in the app) and the browser opens it
# again; a stream that is still open after STREAM_MAX has not been rechecked.
STREAM_MIN, STREAM_MAX = 10, 45


def fail(message):
    print("FAIL: " + message, file=sys.stderr)
    sys.exit(1)


def ok(message):
    print("ok: " + message, flush=True)


async def access_token(http, user):
    flow = await http.post(
        BASE + "/auth/login_flow",
        json={
            "client_id": CLIENT,
            "handler": ["homeassistant", None],
            "redirect_uri": CLIENT,
        },
    )
    flow_id = (await flow.json())["flow_id"]
    step = await http.post(
        BASE + "/auth/login_flow/" + flow_id,
        json={"client_id": CLIENT, "username": user[0], "password": user[1]},
    )
    result = await step.json()
    if result.get("type") != "create_entry":
        fail(f"login of {user[0]} did not create an entry: {result.get('type')}")
    token = await http.post(
        BASE + "/auth/token",
        data={
            "grant_type": "authorization_code",
            "code": result["result"],
            "client_id": CLIENT,
        },
    )
    return (await token.json())["access_token"]


async def websocket(http, token, *messages):
    """Sends the messages one after the other and returns the answers."""
    answers = []
    async with http.ws_connect(BASE + "/api/websocket") as ws:
        await ws.receive_json()
        await ws.send_json({"type": "auth", "access_token": token})
        auth = await ws.receive_json()
        if auth["type"] != "auth_ok":
            fail("the websocket refused the access token: " + auth["type"])
        for i, message in enumerate(messages, 1):
            await ws.send_json({"id": i, **message})
            answers.append(await ws.receive_json())
    return answers


async def onboard(http):
    state = await http.get(BASE + "/api/onboarding")
    if state.status != 200:
        fail(f"Core's onboarding answers {state.status}")
    user = await http.post(
        BASE + "/api/onboarding/users",
        json={
            "client_id": CLIENT,
            "name": "Owner",
            "username": OWNER[0],
            "password": OWNER[1],
            "language": "en",
        },
    )
    if user.status != 200:
        fail(f"creating the owner answered {user.status}")
    ok("the owner exists")


async def ingress_get(http, entry, session, path, **kw):
    return await http.get(
        BASE + entry + path,
        headers={"Cookie": "ingress_session=" + session},
        allow_redirects=False,
        **kw,
    )


async def stream_once(http, entry, session):
    """Opens the event stream through Core and the Supervisor and returns the seconds until the app ended it."""
    started = time.monotonic()
    response = await ingress_get(
        http,
        entry,
        session,
        "/events?since=0",
        timeout=aiohttp.ClientTimeout(total=STREAM_MAX + 15),
    )
    if response.status != 200 or "text/event-stream" not in response.headers.get(
        "Content-Type", ""
    ):
        fail(
            f"the event stream answered {response.status} {response.headers.get('Content-Type')}"
        )
    first = await response.content.readline()
    if not first.startswith(b"retry:"):
        fail(f"the event stream starts with {first[:40]!r}, want a retry line")
    try:
        while await response.content.readline():
            pass
    except aiohttp.ClientPayloadError as err:
        fail(f"the stream ended with an error, not at the end of a chunk: {err}")
    return time.monotonic() - started


async def unsafe_request(http, entry, session, page):
    """A POST as the browser sends it from a page of the app, then without the token and from another site.

    The app compares Origin with the Host header, and both have passed two proxies here."""
    # <body hx-headers='{"X-CSRF-Token": "..."}'>, escaped as an attribute
    found = re.search(r'"X-CSRF-Token": *"([^"]+)"', html.unescape(page))
    if not found:
        fail("the Users page has no request token")
    same = {
        "Cookie": "ingress_session=" + session,
        "Origin": BASE.removesuffix(":80"),
        "X-CSRF-Token": found.group(1),
    }
    # With and without Sec-Fetch-Site: a browser sends it only on HTTPS and localhost, and without it the app
    # compares Origin with Host.
    for name, extra, drop, want in (
        ("a same-origin POST", {"Sec-Fetch-Site": "same-origin"}, None, 204),
        ("a POST without Sec-Fetch-Site", {}, None, 204),
        ("a POST without the token", {}, "X-CSRF-Token", 403),
        (
            "a POST from another site",
            {"Sec-Fetch-Site": "cross-site", "Origin": "http://evil.example"},
            None,
            403,
        ),
    ):
        headers = {k: v for k, v in {**same, **extra}.items() if k != drop}
        # Size 0 deletes a saved page size, which this user does not have: nothing changes.
        answer = await http.post(
            BASE + entry + "/prefs/pager",
            data=b'{"size":0}',
            headers=headers,
            allow_redirects=False,
        )
        if answer.status != want:
            fail(
                f"{name} answered {answer.status}, want {want}: {(await answer.text())[:120]!r}"
            )
    ok("a form of the app works through Core and the Supervisor, a forged one is refused")


async def owner(http, entry):
    token = await access_token(http, OWNER)
    me, session = await websocket(
        http,
        token,
        {"type": "auth/current_user"},
        {"type": "supervisor/ingress/session", "slug": SLUG},
    )
    if not session.get("success"):
        fail(
            "Core refused the owner an ingress session: "
            + json.dumps(session.get("error"))
        )
    owner_id = me["result"]["id"]
    cookie = session["result"]["session"]
    ok("Core made an ingress session for the owner")

    # Only a Home Assistant administrator gets past the app's check, and the Users page is not an anonymous path.
    users = await ingress_get(http, entry, cookie, "/users")
    body = await users.text()
    if users.status != 200:
        fail(
            f"GET {entry}/users answered {users.status}, want 200 (the app admits only system-admin)"
        )
    if f"ha:{owner_id}" not in body or "Home Assistant" not in body:
        fail("the Users page does not list the owner as a Home Assistant user")
    if f'href="{entry}/' not in body:
        fail("the page has no link under the ingress path " + entry)
    if re.search(r'href="/(?!api/hassio_ingress/)[a-z]', body):
        fail("the page has a root-relative link outside the ingress path")
    ok(
        "the owner opens the Users page through Core and the Supervisor (200, subject ha:<id>, links under the ingress path)"
    )

    await unsafe_request(http, entry, cookie, body)

    start = await ingress_get(http, entry, cookie, "/")
    location = start.headers.get("Location", "")
    if start.status not in (302, 303) or not location.startswith(entry + "/"):
        fail(
            f"GET {entry}/ answered {start.status} with Location {location!r}, want a redirect under the ingress path"
        )
    ok("a redirect of the app keeps the ingress path")

    seconds = await stream_once(http, entry, cookie)
    if not STREAM_MIN <= seconds <= STREAM_MAX:
        fail(
            f"the event stream ended after {seconds:.0f} s, want the app's recheck at about 20 s"
        )
    again = await ingress_get(http, entry, cookie, "/healthz")
    if again.status != 200:
        fail(f"after the stream ended GET {entry}/healthz answered {again.status}")
    seconds_two = await stream_once(http, entry, cookie)
    ok(
        f"the event stream ends cleanly at the app's recheck ({seconds:.0f} s) and opens again ({seconds_two:.0f} s)"
    )


async def member(http, entry):
    token = await access_token(http, OWNER)
    (created,) = await websocket(
        http,
        token,
        {
            "type": "config/auth/create",
            "name": "Uma User",
            "group_ids": ["system-users"],
        },
    )
    uid = created["result"]["user"]["id"]
    await websocket(
        http,
        token,
        {
            "type": "config/auth_provider/homeassistant/create",
            "user_id": uid,
            "username": MEMBER[0],
            "password": MEMBER[1],
        },
    )
    member_token = await access_token(http, MEMBER)
    (refused,) = await websocket(
        http, member_token, {"type": "supervisor/ingress/session", "slug": SLUG}
    )
    if refused.get("success") or refused.get("error", {}).get("code") != "unauthorized":
        fail(
            "Core made an ingress session for a user who is not an administrator: "
            + json.dumps(refused)[:200]
        )
    ok("Core refuses the non-administrator an ingress session (unauthorized)")

    # Core stops that user first, so the Supervisor's own check would never run. A session for the same user,
    # made with Core's own Supervisor token (only Core may create one), reaches it.
    async with http.post(
        "http://supervisor/ingress/session",
        json={"user_id": uid},
        headers={"Authorization": "Bearer " + os.environ["SUPERVISOR_TOKEN"]},
    ) as made:
        if made.status != 200:
            fail(
                f"the Supervisor answered {made.status} to a session for the non-administrator"
            )
        cookie = (await made.json())["data"]["session"]
    for path in ("/", "/healthz", "/users"):
        response = await ingress_get(http, entry, cookie, path)
        if response.status != 403:
            fail(
                f"GET {entry}{path} with the non-administrator's session answered {response.status}, want the Supervisor's 403"
            )
    ok(
        "the Supervisor answers 403 to the non-administrator on every path (panel_admin)"
    )


async def main():
    mode, entry = sys.argv[1], sys.argv[2].rstrip("/")
    async with aiohttp.ClientSession() as http:
        if mode == "onboard":
            await onboard(http)
        elif mode == "owner":
            await owner(http, entry)
        elif mode == "member":
            await member(http, entry)
        else:
            fail("unknown mode " + mode)


asyncio.run(main())
