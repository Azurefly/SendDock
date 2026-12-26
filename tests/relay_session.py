#!/usr/bin/env python3
"""Desktop migration, with loopback-only hubs, disposable vaults and browser."""
import json, os, socket, subprocess, tempfile
from pathlib import Path
import e2e_cli as cli


def start_hub(directory):
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        address = "127.0.0.1:" + str(listener.getsockname()[1])
    cli.start("hub", "--data", directory, "--listen", address)
    cli.wait(lambda: (directory / "pair-code").exists())
    fingerprint = cli.call(["hub-info", "--data", directory], "").strip()
    return {"url": "http://" + address, "code": (directory / "pair-code").read_text().strip(), "fp": fingerprint}


def main(d):
    source = start_hub(d / "source")
    target = start_hub(d / "target")
    home = d / "admin"
    cli.call(["pair", "--home", home, "--name", "主设备", "--server", source["url"], "--use-passphrase", "--bootstrap-owner"],
             source.pop("code") + "\n" + cli.password + "\n" + cli.password)
    inv = json.loads(cli.call(["invite", "--json", "--home", home]))
    peer = d / "peer"
    cli.call(["pair", "--home", peer, "--name", "收件设备", "--server", source["url"], "--use-passphrase", "--inbox", d / "encrypted"],
             inv["code"] + "\n" + cli.password + "\n" + cli.password)
    who = json.loads(cli.call(["requests", "--home", home, "--json"]))[0]
    cli.call(["approve", "--home", home, who["id"], who["fingerprint"]])
    doc = d / "迁移试件.txt"
    doc.write_bytes(os.urandom(2099000))
    cli.call(["send", "--home", home, "--to", "收件设备", doc])
    before = (home / "device.vault").read_bytes()
    cli.start("desk", "--no-open", "--home", home)
    cli.wait(lambda: (home / "desk.json").exists())
    subprocess.run(["node", Path(__file__).with_suffix(".cjs"), home / "desk.json"],
                   input=json.dumps({"source": source, "target": target, "password": cli.password}),
                   text=True, check=True, timeout=120)
    assert before == (home / "device.vault").read_bytes()
    assert "迁移试件".encode() not in (home / "relay-route.age").read_bytes()
    assert target["url"].encode() not in (home / "relay-list.age").read_bytes()
    restored = json.loads(cli.call(["relay", "--json", "--home", home]))
    assert restored["info"]["revision"] == 2 and restored["address"]["server"] == source["url"]
    assert restored["info"]["active"] == 1
    print("Unchanged vault, encrypted routing state and outstanding payload verified")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="senddock-migrate-ui-") as tmp:
        try:
            main(Path(tmp))
        finally:
            for proc in reversed(cli.processes):
                if proc.poll() is None:
                    proc.terminate()
                    proc.wait(timeout=15)
