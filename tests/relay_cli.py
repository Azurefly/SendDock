#!/usr/bin/env python3
"""Upgrade a previous hub in place, migrate, recover an offline member and return."""
import json, os, socket, subprocess, sys, tempfile, urllib.request
from pathlib import Path
import e2e_cli as cli


def loopback():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return "127.0.0.1:" + str(sock.getsockname()[1])


def ready(url):
    try:
        with urllib.request.urlopen(url + "/healthz", timeout=2) as r:
            return json.load(r)["ok"]
    except OSError:
        return False


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        proc.wait(timeout=15)


def main(d):
    a, b = loopback(), loopback()
    url, dest = "http://" + a, "http://" + b
    src, dst, owner, peer = (d / name for name in ("old", "new", "owner", "peer"))
    old = subprocess.Popen([cli.previous, "hub", "--data", src, "--listen", a],
                           stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    cli.processes.append(old)
    cli.wait(lambda: (src / "pair-code").exists() and ready(url))
    pair = lambda home, name: ["pair", "--server", url, "--use-passphrase", "--name", name, "--home", home, "--inbox", home / "received"]
    suffix = "\n" + cli.password + "\n" + cli.password
    cli.call(pair(owner, "Owner") + ["--bootstrap-owner"], (src / "pair-code").read_text().strip() + suffix)
    inv = json.loads(cli.call(["invite", "--home", owner, "--json"]))
    cli.call(pair(peer, "Peer"), inv["code"] + suffix)
    who = json.loads(cli.call(["requests", "--home", owner, "--json"]))[0]
    cli.call(["approve", "--home", owner, who["id"], who["fingerprint"]])
    payload = d / "迁移保密测试.dat"
    payload.write_bytes(os.urandom(3 * 1024 * 1024 + 99))
    cli.call(["send", "--home", owner, "--to", "Peer", payload])
    stop(old)
    before = {x: (x / "device.vault").read_bytes() for x in (owner, peer)}
    def start(directory, address):
        p = cli.start("hub", "--data", directory, "--listen", address)
        cli.wait(lambda: ready("http://" + address))
        return p
    active = start(src, a)
    staged = start(dst, b)
    assert not (src / "pair-code").exists()
    assert (src / "relay.identity").stat().st_mode & 0o077 == 0
    fp = lambda root: cli.call(["hub-info", "--data", root]).strip()
    old_fp, new_fp = fp(src), fp(dst)
    admin = lambda cmd, *args, **kw: cli.call([cmd, "--home", owner, *args], **kw)
    relay = lambda: json.loads(admin("relay", "--json"))
    assert relay()["info"]["active"] == 1
    target = json.loads(admin("relay-check", "--server", dest, "--json"))
    assert target["fingerprint"] == new_fp and target["setupAvailable"]
    admin("relay-move", "--server", dest, "--fingerprint", old_fp, ok=False)
    assert relay()["info"]["revision"] == 0
    code = (dst / "pair-code").read_text().strip()
    moved = admin("relay-move", "--server", dest, "--fingerprint", new_fp, stdin=cli.password + "\n" + code)
    assert dest in moved and code not in moved
    assert not (dst / "pair-code").exists()
    assert relay()["info"]["active"] == 1
    ticket = admin("relay-ticket").strip()
    assert ticket.startswith("SD1-")
    print("In-place hub upgrade preserved both vaults, pending payload and device trust. Source fenced.", flush=True)
    stop(active)
    stop(staged)
    start(dst, b)
    desk = cli.start("desk", "--no-open", "--home", peer)
    cli.wait(lambda: (peer / "desk.json").exists())
    bridge = json.loads((peer / "desk.json").read_text())
    origin = "http://" + bridge["host"]

    def api(path, data=None, status=200):
        return json.loads(cli.endpoint(origin + "/api/" + path, bridge["key"], data, status, origin))

    api("relay", status=423)
    api("unlock", {"pass": cli.password})
    assert api("relay")["server"]["error"]
    api("relay/start", {"confirm": True, "pass": cli.password}, 403)
    api("relay/check", {"server": dest}, 403)
    api("relay/preview", {"ticket": "SD1-bad"}, 400)
    preview = api("relay/preview", {"ticket": ticket})
    assert preview["to"]["server"] == dest and preview["revision"] == 1
    api("relay/apply", {"ticket": ticket, "pass": cli.password}, 400)
    api("relay/apply", {"ticket": ticket, "pass": "wrong pass", "confirm": True}, 403)
    assert api("relay")["server"]["revision"] == 0
    api("relay/apply", {"ticket": ticket, "pass": cli.password, "confirm": True})
    assert api("relay")["server"]["revision"] == 1
    assert not api("bootstrap")["locked"]
    cli.wait(lambda: len(list((peer / "received").glob("*.age"))) == 1)
    cli.wait(lambda: relay()["info"]["active"] == 0)
    assert relay()["info"]["updated"] == 2
    assert len(list((peer / "received").iterdir())) == 1
    assert not (peer / "SendDock-已解密").exists()
    print("Offline signed import, owner checks, independent reauthentication and encrypted receipt OK", flush=True)
    stop(desk)
    start(src, a)
    admin("relay-back", "--fingerprint", old_fp)
    assert relay()["info"]["revision"] == 2
    assert relay()["info"]["active"] == 0 and relay()["info"]["jobs"] == 1
    cli.call(["status", "--home", peer])
    cli.call(["relay-apply", "--home", peer], cli.password + "\n" + ticket, ok=False)
    job = json.loads(cli.call(["archive", "--json", "--home", peer]))[0]
    cli.call(["export", "--out", d / "exports", "--home", peer, job["id"]])
    copies = list((d / "exports").rglob("*.dat"))
    assert len(copies) == 1 and copies[0].read_bytes() == payload.read_bytes()
    assert all((x / "device.vault").read_bytes() == before[x] for x in before)
    print("Reverse migration preserved the latest receipt. Export matches original and vaults unchanged.", flush=True)


if __name__ == "__main__":
    if len(sys.argv) != 2:
        if len(sys.argv) != 4 or sys.argv[2] != "--previous":
            raise ValueError("usage: relay_cli.py BINARY [--previous PREVIOUS_BINARY]")
        cli.previous = Path(sys.argv[3]).absolute()
    with tempfile.TemporaryDirectory(prefix="senddock-handoff-cli-") as tmp:
        try:
            main(Path(tmp))
        finally:
            for item in reversed(cli.processes):
                stop(item)
