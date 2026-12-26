#!/usr/bin/env python3
"""Use two throwaway profiles and one isolated browser to test desktop unlock."""
import json, os, socket, subprocess, sys, tempfile
from pathlib import Path
import e2e_cli as cli

here = Path(__file__).resolve().parent
idle = int(sys.argv[2]) if len(sys.argv)>2 else 1
assert 0 <= idle <= 3600
with tempfile.TemporaryDirectory(prefix='senddock-ui-test-') as tmp:
    d=Path(tmp)
    sock=socket.socket();sock.bind(("127.0.0.1",0));addr="127.0.0.1:"+str(sock.getsockname()[1]);sock.close()
    try:
        hub=d/'relay';home=d/'home'
        server=cli.start('hub','--data',hub,'--listen',addr)
        cli.wait(lambda:(hub/'pair-code').exists())
        cli.call(['pair','--home',home,'--name','Test-Mac','--server','http://'+addr,'--use-passphrase','--bootstrap-owner'],(hub/'pair-code').read_text().strip()+'\n'+cli.password+'\n'+cli.password)
        owner=home
        home=d/'target'
        invite=json.loads(cli.call(['invite','--json','--home',owner]))
        cli.call(['pair','--home',home,'--name','Test-Target','--server','http://'+addr,'--use-passphrase','--inbox',d/'inbox'],invite["code"]+'\n'+cli.password+'\n'+cli.password)
        request=json.loads(cli.call(['requests','--home',owner,'--json']))[0]
        cli.call(['approve','--home',owner,request['id'],request['fingerprint']])
        doc=d/'传输测试.txt'
        doc.write_bytes(os.urandom(4096))
        cli.call(['send','--home',owner,'--to','Test-Target',doc])
        desktop=cli.start('desk','--no-open','--home',home)
        cli.wait(lambda:(home/'desk.json').exists())
        subprocess.run(['node',here/'desktop_session.cjs',home/'desk.json',str(idle)],text=True,input=cli.password,timeout=80+idle,check=True)
        copies=list((d/'SendDock-已解密'/'Test-Mac').glob('*.txt'))
        assert len(copies)==2 and all(x.read_bytes()==doc.read_bytes() for x in copies)
        print('Two explicit UI exports matched the original, one ciphertext retained',flush=True)
        assert len(list((d/'inbox').glob('*.age')))==1
    finally:
        for p in reversed(cli.processes):
            if p.poll() is None:p.terminate();p.wait(timeout=15)
