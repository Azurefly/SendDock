#!/usr/bin/env python3
"""Assemble an isolated native desktop without client settings or user data."""
import argparse
from pathlib import Path
import plistlib
import shutil
import subprocess

parser=argparse.ArgumentParser()
parser.add_argument("arch", choices=["arm64","amd64"])
parser.add_argument("output",type=Path)
parser.add_argument("--binary",type=Path)
parser.add_argument("--demo",action="store_true")
arg=parser.parse_args()
root=Path(__file__).resolve().parents[2]
build=root/".build"
binary=arg.binary or (build/"cross"/("darwin-"+arg.arch))
label="SendDock 本机体验" if arg.demo else "SendDock"
app=arg.output/(label+".app")
if app.is_symlink() or app.exists():
    raise SystemExit(f"Use a fresh release directory. {app} already exists.")
contents=app/"Contents"
mac=contents/"MacOS"
mac.mkdir(parents=True)
resources=contents/"Resources"
resources.mkdir()
shutil.copyfile(build/"AppIcon.icns",resources/"AppIcon.icns")
for src,dest in [(binary,mac/"senddock"), (build/("Desktop-"+arg.arch),mac/"SendDockApp")]:
    shutil.copyfile(src,dest)
    dest.chmod(0o755)
info={
    "CFBundleName":label,"CFBundleDisplayName":label,
    "CFBundleIdentifier":"local.senddock.desktop"+(".demo" if arg.demo else ""),
    "CFBundleExecutable":"SendDockApp","CFBundleIconFile":"AppIcon",
    "CFBundlePackageType":"APPL","CFBundleVersion":"4","CFBundleShortVersionString":"0.3.0",
    "LSMinimumSystemVersion":"13.0","NSHighResolutionCapable":True,
    "NSPrincipalClass":"NSApplication","SendDockDemo":arg.demo,
    "NSAppTransportSecurity":{"NSAllowsLocalNetworking":True},
    "NSDownloadsFolderUsageDescription":"将通过校验的收件保存到下载目录下的 SendDock 文件夹。",
    "NSDesktopFolderUsageDescription":"读取你选择发送的桌面文件。",
    "NSDocumentsFolderUsageDescription":"读取你选择发送的文稿。",
    "CFBundleDevelopmentRegion":"zh_CN",
}
if not arg.demo:
    info["CFBundleDocumentTypes"]=[{"CFBundleTypeName":"文件或文件夹","CFBundleTypeRole":"Viewer","LSHandlerRank":"Alternate","LSItemContentTypes":["public.data","public.folder"]}]
    info["NSServices"]=[{
        "NSMenuItem":{"default":"发送到 SendDock"},
        "NSMessage":"sendFiles","NSPortName":"SendDock",
        "NSSendTypes":["public.file-url","NSFilenamesPboardType"],
        "NSRequiredContext":{}
    }]
with (contents/"Info.plist").open("wb") as f:
    plistlib.dump(info,f)
for target in [mac/"senddock",app]:
    subprocess.run(["codesign","--force","--options","runtime","--timestamp=none","--sign","-",target],check=True)
subprocess.run(["codesign","--verify","--strict","--deep",app],check=True)
print(app)
