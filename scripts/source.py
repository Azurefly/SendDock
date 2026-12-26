#!/usr/bin/env python3
"""Produce a generic source kit from explicit project paths, never from home."""
import hashlib, os, pathlib, zipfile
from pathlib import Path
root=Path(__file__).resolve().parents[1]
os.chdir(root)
out=Path("dist/SendDock-0.3.0-source.zip")
out.parent.mkdir(exist_ok=True)
allow=["go.mod","go.sum",".gitignore",".dockerignore","README.md","docs/SECURITY.md","docs/MIGRATION.md",
 "web/index.html","web/vite.config.js","web/package.json","web/package-lock.json","web/public/mark.svg",
 "scripts/source.py","scripts/build.sh","scripts/release.sh","scripts/package.py",
 "scripts/linux/install.sh","scripts/linux/senddock-agent.service","scripts/windows/Install.cmd",
 "scripts/macos/bundle.py","scripts/macos/Icon.swift","scripts/macos/SendDock.swift","tests/e2e_cli.py","tests/desktop_session.py","tests/desktop_session.cjs",
 "tests/relay_cli.py","tests/relay_session.py","tests/relay_session.cjs",
 "deploy/compose.yaml","deploy/Dockerfile","deploy/systemd/hub.env","deploy/systemd/senddock.service",
 "deploy/nginx/senddock.conf","deploy/nginx/senddock-limits.conf"]
items=[Path(p) for p in allow]
for folder,extensions in [("cmd",{".go"}),("internal",{".go",".m",".html"}),("internal/ui/static",{".svg",".css",".js"}),("web/src",{".vue",".js",".css"})]:
    items.extend(f for f in Path(folder).rglob("*") if f.is_file() and f.suffix in extensions)
with zipfile.ZipFile(out,"w",zipfile.ZIP_DEFLATED,compresslevel=9) as outzip:
    for file in sorted(set(items)):
        assert not file.is_symlink() and file.resolve().is_relative_to(root)
        name="senddock/"+str(file)
        data=file.read_bytes()
        assert not any(p.startswith("move-") or p in ("receipts","outbox","inbox","parts","blobs","invitations","senddock-data") for p in file.parts)
        assert file.name not in ("desk.json","device.json","pair-code","relay.identity")
        info=zipfile.ZipInfo.from_file(file,name)
        info.compress_type=zipfile.ZIP_DEFLATED
        outzip.writestr(info,data)
    notices=Path("dist/0.3.0/linux-amd64/THIRD-PARTY.txt")
    if not notices.exists():notices=Path("THIRD-PARTY.txt")
    if notices.is_file():
        notice="\n".join(line.rstrip() for line in notices.read_text().splitlines()).rstrip()+"\n"
        outzip.writestr("senddock/THIRD-PARTY.txt",notice)
with zipfile.ZipFile(out) as z:
    assert z.testzip() is None
    print(len(z.namelist()),"files",out)
out.with_suffix(".sha256").write_text(hashlib.sha256(out.read_bytes()).hexdigest()+"  "+out.name+"\n")
