"""Offline agent regression. Approve only the specified synthetic changes and check both files in a temporary directory."""
import http.cookiejar,json,subprocess,tempfile,time,urllib.request,sys,pathlib,os
root=pathlib.Path(sys.argv[1]).resolve()
with tempfile.TemporaryDirectory(prefix="studio-synthetic-") as tmp:
    data=pathlib.Path(tmp)/'data'
    proc=subprocess.Popen([root/'localai-backend','--data',data,'--worker',root/'worker.py','--owner-pid',str(os.getpid())],stdout=subprocess.PIPE,text=True)
    try:
        url=proc.stdout.readline().strip()
        client=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        client.open(url,timeout=10).close()
        base=url.split('/?')[0]+'/api/'
        def request(path,payload):
            return client.open(urllib.request.Request(base+path,data=json.dumps(payload).encode(),headers={"Content-Type":"application/json","X-LocalAI":"1"}),timeout=120)
        ws=pathlib.Path(tmp)/'project';ws.mkdir()
        (ws/'a.py').write_text('RATE = 3\n')
        (ws/'b.py').write_text('RATE = 3\n')
        goal='Change RATE from 3 to 5 in a.py and b.py. Check both with Python py_compile.'
        def step(route,obj):
            with request("agent/"+route,obj) as resp:
                for line in resp:
                    if line.startswith(b'data:'):run=json.loads(line[5:])['run']
            return run
        run=step("start",dict(goal=goal,allow_root=True,workspace=str(ws),model="qwen2",permissions={},max_iterations=14,timeout_sec=90,dry_run=True))
        for _ in range(6):
            q=run.get("pending_approval") or {}
            a=q.get("args") or {};tool=q.get("tool")
            if tool=="patch_file" and a.get("path") in ["a.py","b.py"]:
                if not a.get("before") or (ws/a["path"]).read_text().replace(a['before'],a['after']).strip()!="RATE = 5":break
            elif tool=="write_file" and a.get("path") in ["a.py","b.py"] and a["content"].strip()=="RATE = 5":pass
            elif tool=="run_command" and a.get("program")=="python3" and a.get("args")==["-m","py_compile","a.py","b.py"]:pass
            else:break
            run=step('approve',dict(run_id=run["id"],approval_id=q["id"],decision="once"))
        print(json.dumps(dict(status=run['status'],steps=[(s['tool'],s.get('args'),s.get("error")) for s in run['steps']],pending=run.get('pending_approval',{}).get("tool"),files=[p.read_text() for p in (ws/'a.py',ws/'b.py')],error=run.get("error")),ensure_ascii=False))
        request("unload",{}).close()
        assert run['status']=='completed'
        assert all((ws/n).read_text().strip()=='RATE = 5' for n in ('a.py','b.py'))
        assert any(s["tool"]=="run_command" and s["exit_code"]==0 for s in run["steps"])
    finally:
        proc.terminate();proc.wait(timeout=15)

