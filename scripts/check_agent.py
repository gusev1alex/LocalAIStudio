"""Offline agent regression. No tool approvals, synthetic workspaces only."""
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
        passed=0
        for index,(goal,name,want) in enumerate([("Создай файл welcome.txt с одной строкой Добрый день.","welcome.txt","Добрый день."),("Save the first word of note.txt in answer.txt.","answer.txt","Apricot"),("Сделай мод для Minecraft на Fabric с командой /fruit и собери JAR.","","")]):
            if len(sys.argv)>2 and index!=int(sys.argv[2]):continue
            ws=pathlib.Path(tmp)/str(index)
            ws.mkdir()
            if index:(ws/'note.txt').write_text('Apricot jam is orange.\n')
            t=time.monotonic()
            with request("agent/start",dict(goal=goal,workspace=str(ws),allow_root=True,model="qwen2",permissions={"workspace_write":True},dry_run=True,max_iterations=7,timeout_sec=90)) as response:
                for line in response:
                    if line.startswith(b'data:'):
                        run=json.loads(line[5:])['run']
            if index==2:
                import zipfile,shutil
                for _ in range(3):
                    a=run.get('pending_approval') or {}
                    if a.get('tool') not in ('minecraft_scaffold_mod','minecraft_build_mod','minecraft_inspect_env'):break
                    with request("agent/approve",dict(run_id=run["id"],approval_id=a["id"],decision="once")) as response:
                        for line in response:
                            if line.startswith(b'data:'):run=json.loads(line[5:])['run']
                jars=list(ws.glob("*/build/libs/*.jar"))
                if jars and os.getenv("STUDIO_TEST_OUTPUT"):
                    with open(pathlib.Path(os.environ["STUDIO_TEST_OUTPUT"])/"demo.jar","xb") as f:f.write(jars[0].read_bytes())
                print(json.dumps(dict(goal=goal,error=run.get("error"),status=run["status"],seconds=round(time.monotonic()-t,2),jars=[j.name for j in jars],steps=[(s["tool"],s["args"],s.get("error")) for s in run["steps"]],pending=(run.get("pending_approval") or {}).get("tool"),fruit=bool(jars and b"fruit" in zipfile.ZipFile(jars[0]).read("studio/Mod.class"))),ensure_ascii=False),flush=True)
                continue
            actual=(ws/name).read_text().strip() if (ws/name).is_file() else ""
            ok=actual==want and run['status']=='completed'
            print(json.dumps(dict(goal=goal,actual=actual,success=ok,seconds=round(time.monotonic()-t,2),status=run['status'],steps=[(s['tool'],s.get('args'),s.get('error')) for s in run['steps']],error=run.get('error')),ensure_ascii=False),flush=True)
            passed+=int(ok)
        request("unload",{}).close()
        if len(sys.argv)==2:assert passed==2
    finally:
        proc.terminate();proc.wait(timeout=15)

