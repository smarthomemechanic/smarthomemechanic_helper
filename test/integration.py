"""Runs the helper against a real, throwaway Home Assistant.

Usage: python integration.py HELPER HASS CONFIG_DIR   (aiohttp is needed)
It starts and restarts HASS itself, on port 8123. Never point it at a real home.
"""
import asyncio, os, re, signal, stat, sys, tempfile
import aiohttp

HELPER, HASS, CONFIG = sys.argv[1:4]
HA, PROXY = "http://127.0.0.1:8123", "http://127.0.0.1:18123"
FORWARDED = {"X-Forwarded-For": "203.0.113.9", "Cf-Connecting-Ip": "203.0.113.9"}
failed = 0

def check(name, ok, detail=""):
    global failed
    failed += not ok
    print("ok  " if ok else "FAIL", name, "" if ok else detail, flush=True)

async def start_hass(http):
    env = dict(os.environ, PATH=os.path.dirname(HASS) + ":" + os.environ["PATH"])
    log = open(os.path.join(CONFIG, "test.log"), "a")
    process = await asyncio.create_subprocess_exec(HASS, "-c", CONFIG, env=env, stdout=log, stderr=log)
    for _ in range(240):
        try:
            async with http.get(HA + "/auth/providers") as r:
                if r.status in (200, 400) and "message" in (body := await r.json()) or "providers" in body:
                    return process
        except aiohttp.ClientError:
            pass
        await asyncio.sleep(0.25)
    raise SystemExit("Home Assistant did not start")

async def stop(process):
    process.send_signal(signal.SIGTERM)
    await process.wait()

async def log_in(http, base, user, password, client=HA + "/", redirect=HA + "/", headers=None):
    async with http.post(base + "/auth/login_flow", headers=headers, json={
            "client_id": client, "redirect_uri": redirect, "handler": ["homeassistant", None]}) as r:
        if r.status != 200:
            return None
        flow = (await r.json())["flow_id"]
    async with http.post(f"{base}/auth/login_flow/{flow}", headers=headers, json={
            "client_id": client, "username": user, "password": password}) as r:
        return (await r.json()).get("result")

async def tokens(http, base, code, client=HA + "/", headers=None):
    async with http.post(base + "/auth/token", headers=headers, data={
            "grant_type": "authorization_code", "code": code, "client_id": client}) as r:
        return await r.json()

async def socket(http, base, access, headers=None):
    ws = await http.ws_connect(base + "/api/websocket", headers=headers)
    await ws.receive_json()
    await ws.send_json({"type": "auth", "access_token": access})
    assert (await ws.receive_json())["type"] == "auth_ok"
    return ws

async def call(ws, number, **command):
    await ws.send_json({"id": number, **command})
    return await ws.receive_json()

class Helper:
    async def start(self, *args, token=None):
        env = dict(os.environ, SHM_TUNNEL_TOKEN=token or "")
        if not token:
            args += ("-no-tunnel",)
        self.p = await asyncio.create_subprocess_exec(HELPER, *args, env=env,
            stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.STDOUT)
        self.out = ""
        return self
    async def until(self, pattern, timeout=30):
        async def read():
            while not re.search(pattern, self.out):
                chunk = await self.p.stdout.read(4096)
                if not chunk:
                    raise AssertionError(f"ended without {pattern!r}:\n{self.out}")
                self.out += chunk.decode()
        await asyncio.wait_for(read(), timeout)
        return re.search(pattern, self.out)
    def say(self, line):
        self.p.stdin.write((line + "\n").encode())
    async def sign_in(self, http, user, password):
        link = (await self.until(r"(http://\S+/auth/authorize\?\S+)\n"))[1]
        from urllib.parse import parse_qs, urlparse
        q = {k: v[0] for k, v in parse_qs(urlparse(link).query).items()}
        code = await log_in(http, HA, user, password, q["client_id"], q["redirect_uri"])
        async with http.get(q["redirect_uri"], params={"code": code, "state": "wrong"}) as r:
            assert r.status == 404, "a wrong state was accepted"
        async with http.get(q["redirect_uri"], params={"code": code, "state": q["state"]}) as r:
            assert r.status == 200
    async def open(self, http):
        await self.sign_in(http, "owner", "owner-password")
        await self.until("Type yes: $")
        self.say("yes")
        m = await self.until(r"account: (\S+)  password: (\S+)")
        return m[1], m[2]
    async def finish(self, timeout=60):
        rest, _ = await asyncio.wait_for(self.p.communicate(), timeout)
        self.out += rest.decode()
        return self.p.returncode

async def main():
    async with aiohttp.ClientSession(cookie_jar=aiohttp.DummyCookieJar()) as http:
        hass = await start_hass(http)
        async with http.post(HA + "/api/onboarding/users", json={"client_id": HA + "/", "name": "Owner",
                "username": "owner", "password": "owner-password", "language": "en"}) as r:
            fresh = r.status == 200
        owner = await tokens(http, HA, await log_in(http, HA, "owner", "owner-password"))
        ws = await socket(http, HA, owner["access_token"])
        number = iter(range(1, 10000))
        async def support(connection=None):
            users = (await call(connection or ws, next(number), type="config/auth/list"))["result"]
            return [u for u in users if u["name"] == "Smart Home Mechanic support"]
        async def helper_tokens():
            listed = (await call(ws, next(number), type="auth/refresh_tokens"))["result"]
            return [t for t in listed if t["client_id"] != HA + "/"]
        if fresh:
            guest = (await call(ws, next(number), type="config/auth/create", name="Guest", group_ids=["system-users"]))["result"]["user"]["id"]
            await call(ws, next(number), type="config/auth_provider/homeassistant/create", user_id=guest, username="guest", password="guest-password")

        print("\n# A whole session, ended with Enter")
        async with http.get(HA + "/", headers=FORWARDED) as r:
            check("Home Assistant refuses Cloudflare's headers directly", r.status == 400, r.status)
        h = await Helper().start("-ha", HA)
        user, password = await h.open(http)
        async with http.get(PROXY + "/", headers=FORWARDED) as r:
            check("the same request works through the helper", r.status == 200 and "<title>Home Assistant</title>" in await r.text(), r.status)
        accounts = await support()
        check("the account is an administrator, local only", len(accounts) == 1 and accounts[0]["local_only"] and accounts[0]["group_ids"] == ["system-admin"], accounts)
        code = await log_in(http, PROXY, user, password, headers=FORWARDED)
        mine = await tokens(http, PROXY, code, headers=FORWARDED)
        remote = await socket(http, PROXY, mine["access_token"], FORWARDED)
        check("support can work over the WebSocket", len(await support(remote)) == 1)
        h.say("")
        code = await h.finish()
        check("it ends without an error", code == 0 and "helper is signed out" in h.out, h.out)
        check("the account is deleted", await support() == [])
        check("the helper's own sign-in is revoked", await helper_tokens() == [], await helper_tokens())
        message = await asyncio.wait_for(remote.receive(), 5)
        check("support's open page is cut off", message.type in (aiohttp.WSMsgType.CLOSE, aiohttp.WSMsgType.CLOSED), message)
        async with http.get(HA + "/api/config", headers={"Authorization": "Bearer " + mine["access_token"]}) as r:
            check("support's token no longer works", r.status == 401, r.status)
        try:
            async with http.get(PROXY): pass
            check("the local door is shut", False)
        except aiohttp.ClientError:
            check("the local door is shut", True)

        print("\n# Other ways to end or not to start")
        h = await Helper().start("-ha", HA, "-limit", "3s")
        await h.open(http)
        check("the time limit ends it", await h.finish() == 0 and "time is up" in h.out and await support() == [], h.out)

        h = await Helper().start("-ha", HA)
        await h.open(http)
        renamed = (await support())[0]["id"]
        await call(ws, next(number), type="config/auth/update", user_id=renamed, name="Somebody else")
        h.say("")
        ended = await h.finish()
        users = (await call(ws, next(number), type="config/auth/list"))["result"]
        check("a renamed account is deleted too", ended == 0 and renamed not in [u["id"] for u in users], h.out)

        h = await Helper().start("-ha", HA)
        await h.open(http)
        h.p.send_signal(signal.SIGINT)
        check("Ctrl+C cleans up", await h.finish() == 0 and await support() == [], h.out)

        h = await Helper().start("-ha", HA)
        await h.sign_in(http, "owner", "owner-password")
        await h.until("Type yes: $")
        h.say("no")
        check("without a yes nothing is opened", await h.finish() == 0 and "Nothing was opened" in h.out and await support() == [] and await helper_tokens() == [], h.out)

        h = await Helper().start("-ha", HA)
        await h.sign_in(http, "guest", "guest-password")
        check("an ordinary user is refused with a reason", await h.finish() == 1 and "administrator" in h.out, h.out)

        with tempfile.TemporaryDirectory() as folder:
            fake = os.path.join(folder, "cloudflared")
            open(fake, "w").write(f'#!/bin/sh\necho "$* / $TUNNEL_TOKEN" > {folder}/seen\nsleep 2\n')
            os.chmod(fake, stat.S_IRWXU)
            h = await Helper().start("-ha", HA, "-cloudflared", fake, token="secret-token")
            await h.open(http)
            ended = await h.finish()
            seen = open(folder + "/seen").read().strip()
            check("a tunnel that stops ends the session", ended == 0 and "tunnel stopped" in h.out and await support() == [], h.out)
            check("the token is passed on, but not on the command line", seen == "tunnel --no-autoupdate run / secret-token", seen)

        print("\n# Trouble")
        h = await Helper().start("-ha", HA)
        await h.open(http)
        h.p.kill()
        await h.finish()
        check("after a crash the account is left", len(await support()) == 1)
        h = await Helper().start("-ha", HA)
        await h.open(http)
        check("the next start removes it", "left from an earlier session" in h.out and len(await support()) == 1, h.out)
        check("and the crashed helper's sign-in", len(await helper_tokens()) == 1, await helper_tokens())

        await ws.close()
        await stop(hass)
        async with http.get(PROXY, headers=FORWARDED) as r:
            check("while Home Assistant restarts, a clear message", r.status == 502, r.status)
        h.say("")
        await h.until("Closing")
        hass = await start_hass(http)
        check("the clean-up waits for Home Assistant to come back", await h.finish(120) == 0, h.out)
        owner = await tokens(http, HA, await log_in(http, HA, "owner", "owner-password"))
        ws = await socket(http, HA, owner["access_token"])
        check("the account is deleted after the restart", await support() == [])

        h = await Helper().start("-ha", HA)
        await h.open(http)
        await ws.close(); await stop(hass)
        hass = await start_hass(http)
        async with http.get(PROXY, headers=FORWARDED) as r:
            check("the session survives a restart of Home Assistant", r.status == 200, r.status)
        h.say(""); await h.finish()

        await asyncio.sleep(5)  # It announces itself a few seconds after it starts to answer.
        h = await Helper().start()
        try:
            m = await h.until(r"Found (.+) at (\S+)\. Is it yours", 15)
            print("ok   found on the network:", m[1], m[2])
        except (AssertionError, asyncio.TimeoutError):
            check("found on the network", False, h.out)
        h.p.kill(); await h.finish()
        await ws.close(); await stop(hass)
    print("\n%d failed" % failed)
    sys.exit(bool(failed))

asyncio.run(main())
