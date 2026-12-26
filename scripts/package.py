#!/usr/bin/env python3
"""Package explicit allowlists only. Never archive the working directory."""
import argparse
from pathlib import Path
import hashlib, json, os, shutil, subprocess, tarfile, zipfile
root=Path(__file__).resolve().parents[1]
os.chdir(root)
p=argparse.ArgumentParser()
p.add_argument("destination",type=Path)
args=p.parse_args()
out=args.destination.absolute()
out.mkdir(parents=True,exist_ok=False)
local=root/".build"/"cross"
def run(*args):return subprocess.check_output(args,text=True).strip()
notices=[]
mods=run("go","list","-deps","-f","{{if .Module}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}","./cmd/senddock")
def add(title,folder):
    titles=sorted(folder.glob("LICENSE*"))
    if not titles:raise RuntimeError("license missing for "+title)
    for f in titles:
        if f.is_file():notices.append(title+"  "+f.name+"\n\n"+f.read_text(errors="replace"))
add("Go "+run("go","env","GOVERSION"),Path(run("go","env","GOROOT")))
for line in sorted(set(mods.splitlines())):
    if not line or line.startswith("senddock "):continue
    path,version,folder=line.split(" ",2)
    add(path+" "+version,Path(folder))
for name in ("vue","@vue/shared","@vue/reactivity","@vue/runtime-dom","@vue/runtime-core","lucide-vue-next"):
    folder=root/"web"/"node_modules"/name
    add(name+" "+json.loads((folder/"package.json").read_text())["version"],folder)
notice="\n\n"+("- "*40).rstrip()+"\n\n"
tips="""SendDock 0.3.0  ·  个人保密传输

在管理员电脑打开「我的设备」→「添加设备 · 生成配对码」。
下载码为 8 位，只能下载安装包。26 位配对码只在客户端输入，15 分钟有效。
在两端核对完整设备指纹，再由管理员批准。不要把任何验证码发给他人。

只在自己信任的电脑上运行。使用默认服务前，请对照管理员客户端核对 HTTPS 地址。
程序为自托管的个人构建，未经过 Apple 公证或 Windows 商用签名。请从可信管理员处核对 SHA-256。
不确定来源或校验失败时请停止安装，勿关闭系统防护。

"""
ending="""
收发与保密
  文件在发送设备加密。只有指定设备持有文件解密密钥。
  其他已配对设备能看进度、设备名、时间和大小，看不到无关文件的原名。
  确认已暂存后可关闭发件端。签收后副本保存在收件电脑的加密收件箱。
  签收只确认已收到密文。请保留原件，直到在收件端成功导出并核对。
  选择「加密收件箱」→「导出明文」→「确认导出」。收件不会自动变成明文，导出的副本请自行保护。
  脚本、快捷方式和部分可执行文件导出时附加 .download 后缀，先确认来源和安全性。
  桌面客户端每次启动只需解锁一次，收发、查看、导出不再重复验证。批准或撤销设备仍要单独验证。
  关闭窗口或网页、切换应用、休眠和闲置都不会自动锁定。离开前点右上角的锁，或在「设置」中退出客户端。
  手动锁定时继续后台收发密文。只有当前电脑保持解锁，退出后下次打开需再次验证。
  更换中转时，请先升级全部客户端和两端服务。管理员在侧栏「中转服务器」添加并检测新地址。
  对照新机 hub-info 指纹，用新机初始化码和本机身份验证迁移。切换前保持管理电脑联网、解锁。
  保留旧入口，直到设备全部确认。离线设备可从「中转服务器」导入管理员签发的迁移凭证。
  请备份本机密钥和配置，服务器不能恢复丢失的文件密钥。请勿把刚配对好的配置复制给其他设备。
"""
systems={
"darwin":"""macOS 13 或更高版本
  将 SendDock.app 拖入个人应用程序目录并启动。系统身份验证只通过系统弹窗完成。
  首次使用需配对并同意登录钥匙串保存本地密钥。每次启动后解锁一次即可后台接收密文。
  使用 ⌘O 或拖至程序图标选择文件及目录。⌘W 关闭窗口并保留当前状态，⌘Q 完全退出。
  命令行程序在 SendDock.app/Contents/MacOS/senddock 内。
  当前为本机临时签名构建。其他 Mac 如提示无法验证开发者，请仅在确认校验值后使用自己信任的本地构建。
""",
"windows":"""Windows 64 位
  请先解压整个目录。运行 Install.cmd 为当前用户安装并添加「发送到」和开始菜单快捷方式。
  也可直接双击 SendDock.exe。桌面在本机默认浏览器打开，只监听 127.0.0.1。
  首次配对时设置至少 14 字符的独立口令，建议使用密码管理器保存。
  右键文件 → 显示更多选项 → 发送到 → SendDock，仍需在界面中选择目标并确认。
  命令行版本是 senddock-cli.exe。请勿分享本机浏览器入口，避免安装能读取网页的扩展。
""",
"linux":"""Linux
  解压后运行 ./senddock version。可选运行 sh install.sh，仅安装至当前用户的个人目录。
  桌面模式运行 ./senddock desk 即可，无桌面服务器执行以下命令。
    ./senddock pair --name 构建机
    ./senddock devices
    ./senddock agent
  先设置至少 14 字符的独立本机口令，在管理员电脑上核对指纹并批准。
  若为通用构建，请在 pair 后通过 --server 指明地址。
  另一个终端中可执行
    ./senddock send --to '主力 Mac' ./report.pdf
    ./senddock status
    ./senddock archive
    ./senddock export --out "$HOME/Downloads/SendDock-已解密" 完整任务ID
  无人值守使用具备加密凭据支持的 systemd 用户单元。不要在命令行、脚本或环境变量中写明文本机口令。
  同一个配置目录仅启动一个 desk 或 agent 进程。独立命令行进程各自验证，不借用桌面的解锁状态。
"""}
for system,pretty in (("darwin","macOS"),("windows","Windows"),("linux","Linux")):
 for arch,display in (("arm64","arm64"),("amd64","x64")):
    target=system+"-"+arch
    go=local/target
    metadata=run("go","version","-m",go)
    assert "go1.27.5" in metadata and "v0.62.0" in metadata and "GOOS="+system in metadata and "GOARCH="+arch in metadata,target
    if system=="darwin":assert "CGO_ENABLED=1" in metadata
    name="SendDock-"+pretty+"-"+display
    folder=out/target
    folder.mkdir()
    if system=="darwin":
        subprocess.run(["python3","scripts/macos/bundle.py",arch,folder],check=True)
    elif system=="windows":
        shutil.copyfile(go,folder/"senddock-cli.exe")
        assert "v0.62.0" in run("go","version","-m",local/(target+"-gui"))
        shutil.copyfile(local/(target+"-gui"),folder/"SendDock.exe")
        (folder/"Install.cmd").write_bytes((root/"scripts/windows/Install.cmd").read_text().replace("\n","\r\n").encode("ascii"))
    else:
        shutil.copy(go,folder/"senddock")
        for src in ["scripts/linux/install.sh","scripts/linux/senddock-agent.service","web/public/mark.svg"]:
            shutil.copy(src,folder/Path(src).name)
    content=tips+systems[system]+ending
    if system=="windows":content="\ufeff"+content.replace("\n","\r\n")
    (folder/"README.txt").write_text(content)
    (folder/"THIRD-PARTY.txt").write_text("\n".join(line.rstrip() for line in notice.join(notices).splitlines()).rstrip()+"\n")
    if system=="linux":
        output=out/(name+".tar.gz")
        with tarfile.open(output,"w:gz",format=tarfile.PAX_FORMAT) as ar:
            for file in sorted(folder.rglob("*")):
                if not file.is_file():continue
                ti=ar.gettarinfo(str(file),arcname="SendDock/"+str(file.relative_to(folder)))
                ti.uid=ti.gid=0;ti.uname=ti.gname="";ti.mtime=0
                with file.open("rb") as fp:ar.addfile(ti,fp)
        with tarfile.open(output) as ar:assert all(x.isfile() for x in ar)
    else:
        output=out/(name+".zip")
        with zipfile.ZipFile(output,"w",compression=zipfile.ZIP_DEFLATED,compresslevel=7) as ar:
            for file in sorted(folder.rglob("*")):
                if file.is_file():ar.write(file,"SendDock/"+str(file.relative_to(folder)))
        with zipfile.ZipFile(output) as ar:assert ar.testzip() is None
    print(output.name,output.stat().st_size,flush=True)
forbidden={"relay.identity","relay.lock","hub.lock","device.vault","device.json","pair-code","desk.json",".env"}
assert not any(p.name in forbidden or p.suffix in {".age",".key",".sqlite",".sock",".vault"} for p in out.rglob("*"))
artifacts=sorted(p for p in out.iterdir() if p.is_file() and p.suffix in (".zip",".gz"))
assert len(artifacts)==6
(out/"SHA256SUMS").write_text("".join(hashlib.sha256(p.read_bytes()).hexdigest()+"  "+p.name+"\n" for p in artifacts))
