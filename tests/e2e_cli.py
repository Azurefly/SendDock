#!/usr/bin/env python3
"""Run the shipped CLI + desktop + relay with isolated throw-away profiles."""
import hashlib, json, os, pathlib, secrets, socket, subprocess, sys, tempfile, time, urllib.error, urllib.parse, urllib.request, zipfile
from pathlib import Path

os.umask(0o077)
binary=Path(sys.argv[1]).absolute()
previous=binary
if __name__=="__main__" and len(sys.argv)>2:
    if len(sys.argv)!=4 or sys.argv[2]!="--previous":raise ValueError("usage: e2e_cli.py BINARY [--previous PREVIOUS_BINARY]")
    previous=Path(sys.argv[3]).absolute()
password=secrets.token_urlsafe(24)
processes=[]
def call(args,stdin=None,ok=True):
    program=previous if args[0] in ("pair","send","invite") else binary
    result=subprocess.run([program]+[str(x) for x in args],capture_output=True,text=True,input=(password if stdin is None else stdin)+"\n",timeout=40)
    if bool(result.returncode)==ok: raise ValueError("unexpected exit",args,result.stderr[:220])
    return result.stdout if ok else result.stderr
def start(*args):
    child=subprocess.Popen([binary,*[str(x) for x in args]],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL)
    processes.append(child)
    return child
def wait(check):
    for _ in range(200):
        if check():return
        time.sleep(.1)
    raise TimeoutError("timed out")
def endpoint(url,secret="",data=None,status=200,origin=""):
    headers={}
    if secret:headers["X-SendDock"]=secret
    if origin:headers["Origin"]=origin
    if isinstance(data,dict):
        data=json.dumps(data).encode()
        headers["Content-Type"]="application/json"
    req=urllib.request.Request(url,data,headers)
    try:r=urllib.request.urlopen(req,timeout=20)
    except urllib.error.HTTPError as e:r=e
    with r:
        buf=r.read()
        if r.status!=status:raise ValueError(url,r.status,status,buf[:140])
        return buf
def main(d):
    sock=socket.socket()
    sock.bind(("127.0.0.1",0))
    host="127.0.0.1:"+str(sock.getsockname()[1])
    sock.close()
    url="http://"+host
    hub=d/"relay";packages=d/"packages";packages.mkdir(mode=0o700)
    pkg=packages/"SendDock-Linux-x64.tar.gz"
    pkg.write_bytes(os.urandom(10240))
    server=start("hub","--data",hub,"--listen",host,"--client-dir",packages)
    wait(lambda:(hub/"pair-code").exists())
    owner=d/"owner";target=d/"target";client=d/"inbox"
    def pair(home,name,code,boot=False):
        return call(["pair","--server",url,"--home",home,"--name",name,"--inbox",client if not boot else d/"owner-inbox","--use-passphrase"]+(["--bootstrap-owner"] if boot else []),code+"\n"+password+"\n"+password)
    pair(owner,"Origin",(hub/"pair-code").read_text().strip(),True)
    assert not (hub/"pair-code").exists()
    assert "仅未初始化" in call(["hub-invite","--data",hub,"--owner"],"",False)
    inv=json.loads(call(["invite","--home",owner,"--json"]))
    def installer(code,status=200,origin=url,p="linux-amd64"):
        return endpoint(url+"/installer",data=urllib.parse.urlencode({"ticket":code,"package":p}).encode(),status=status,origin=origin)
    assert "安装".encode() in endpoint(url+"/")
    installer(inv["code"],403)
    installer(inv["download"],403,"https://example.test")
    installer(inv["download"],404,p="../pair-code")
    for _ in range(4):assert installer(inv["download"].lower())==pkg.read_bytes()
    installer(inv["download"],403)
    print("private package access, 4-attempt cap, origin and allowlist OK",flush=True)
    response=pair(target,"Target",inv["code"])
    assert "423" in call(["status","--home",target],ok=False)
    requests=json.loads(call(["requests","--json","--home",owner]))
    who=requests[0]
    assert who["fingerprint"] in response
    def desk(home,unlock=True,watch=False):
        if watch:
            proc=subprocess.Popen([binary,'desk','--home',home,'--no-open','--parent-pipe'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL)
            processes.append(proc)
        else:
            proc=start("desk","--no-open","--home",home)
        wait(lambda:(home/"desk.json").exists())
        bridge=json.loads((home/"desk.json").read_text())
        root="http://"+bridge["host"]
        assert b'id="app"' in endpoint(root+"/")
        def api(path,data=None,status=200):
            body=endpoint(root+"/api/"+path,bridge["key"],data,status,root)
            return json.loads(body)
        assert api("bootstrap")["locked"]
        api("state",status=423)
        if unlock:api("unlock",{"pass":password})
        return proc,api
    vaults={home:(home/"device.vault").read_bytes() for home in (target,owner)}
    desktop,api=desk(target,False)
    parent,manage=desk(owner)
    assert api("bootstrap")["locked"] and not manage("bootstrap")["locked"]
    api("unlock",{"pass":password})
    assert api("state")["waiting"]
    assert not api("bootstrap")["locked"]
    call(["desk","--no-open","--home",target])
    assert not api("bootstrap")["locked"]
    assert len(manage("state")["snapshot"]["approvals"])==1
    auth={"action":"approve","id":who["id"],"fingerprint":who["fingerprint"]}
    manage("action",auth,400)
    manage("action",dict(auth,**{"pass":"incorrect long password!"}),400)
    assert len(manage("state")["snapshot"]["approvals"])==1
    manage("action",dict(auth,**{"pass":password}))
    assert "waiting" not in api("state")
    api("lock",{})
    api("archive",status=423)
    batch=d/"机密 文件夹";batch.mkdir()
    payload=os.urandom(5*1024*1024+111)
    (batch/"nested.bin").write_bytes(payload)
    call(["send","--home",owner,"--to","Target",batch])
    wait(lambda:any((target/"receipts").glob("*.json")))
    job=manage("state")["snapshot"]["jobs"][0]
    wait(lambda:manage("state")["snapshot"]["jobs"][0]["stage"]=="completed")
    assert list(client.iterdir())==[client/(job["id"]+".age")]
    assert not (d/"SendDock-已解密").exists()
    print("independent sessions, approval reauthentication, locked background receipt OK",flush=True)
    revoke={"action":"revoke","id":who["id"]}
    manage("action",revoke,400)
    manage("action",dict(revoke,**{"pass":"incorrect long password!"}),400)
    assert not manage("bootstrap")["locked"]
    api("unlock",{"pass":"incorrect long password!"},403)
    api("export",{"id":job["id"]},423)
    api("unlock",{"pass":password})
    assert not api("bootstrap")["locked"]
    assert not (d/"SendDock-已解密").exists()
    assert not api("state")["snapshot"]["devices"][0].get("revoked",False)
    manage("action",dict(revoke,**{"pass":password}))
    assert any(x["id"]==who["id"] and x["revoked"] for x in manage("state")["snapshot"]["devices"])
    print("revocation independently requires correct owner password OK",flush=True)
    server.terminate();server.wait(timeout=15)
    item=api("archive")[0]
    assert item["name"]=="机密 文件夹.zip"
    assert not (d/"SendDock-已解密").exists()
    exported=api("export",{"id":item["id"]})["path"]
    other=api("export",{"id":item["id"]})["path"]
    assert other!=exported
    for saved in (exported,other):
        with zipfile.ZipFile(saved) as archive:
            assert archive.read("机密 文件夹/nested.bin")==payload
    assert api("archive")[0]["exported"]>0
    api("lock",{})
    api("export",{"id":item["id"]},423)
    api("unlock",{"pass":password})
    assert not api("bootstrap")["locked"]
    print("consecutive offline exports with no additional password, exact ZIP contents, manual lock OK",flush=True)
    api("quit",{});manage("quit",{})
    desktop.wait(timeout=10);parent.wait(timeout=10)
    assert not (target/"desk.json").exists()
    desktop,api=desk(target,False,True)
    api("export",{"id":item["id"]},423)
    api("unlock",{"pass":password})
    assert not api("bootstrap")["locked"]
    desktop.stdin.close()
    desktop.wait(timeout=10)
    assert not (target/"desk.json").exists()
    desktop,api=desk(target,False)
    api("export",{"id":item["id"]},423)
    api("quit",{})
    desktop.wait(timeout=10)
    print("fresh authentication after quit and native parent disappearance OK",flush=True)
    for home,before in vaults.items():
        assert before==(home/"device.vault").read_bytes()
    if previous!=binary:print("previous client pairing and send compatible, both encrypted vaults unchanged OK",flush=True)
if __name__=="__main__":
    with tempfile.TemporaryDirectory(prefix="senddock-e2e-") as base:
        try:main(Path(base))
        finally:
            for p in reversed(processes):
                if p.poll() is None:p.terminate();p.wait(timeout=15)
