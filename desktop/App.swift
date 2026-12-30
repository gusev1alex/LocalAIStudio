import AppKit
import WebKit

final class StudioApp: NSObject, NSApplicationDelegate, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate {
    let mic = Microphone()
    var window: NSWindow!
    var web: WKWebView!
    var backend: Process?
    var base: URL?
    var snapshotDir: URL?
    var tempData: URL?
    var snapshotsStarted = false
    var uiSmoke = false
    var recallSmoke = false
    var agentSmoke = false
    var screenshotViews = ["chat", "agent", "voice", "photo", "video", "audio", "models", "settings"]
    let appName = "Local AI Studio"
    func applicationDidFinishLaunching(_ notification: Notification) {
        let args=CommandLine.arguments
        agentSmoke=args.contains("--agent-smoke");recallSmoke=args.contains("--recall-smoke");uiSmoke=args.contains("--ui-smoke") || recallSmoke
        if let i=args.firstIndex(of:"--screenshots"), args.count>i+1 { snapshotDir=URL(fileURLWithPath:args[i+1],isDirectory:true) }
        NSApp.setActivationPolicy(snapshotDir == nil ? .regular : .accessory)
        let size=NSSize(width:1120,height:760)
        let config=WKWebViewConfiguration();config.websiteDataStore = .nonPersistent();config.preferences.javaScriptCanOpenWindowsAutomatically=false
        mic.disabled = snapshotDir != nil
        config.userContentController.add(mic,name:"mic")
        web=WKWebView(frame:NSRect(origin:.zero,size:size),configuration:config)
        mic.web=web;web.navigationDelegate=self;web.uiDelegate=self;web.setValue(false,forKey:"drawsBackground")
        window=NSWindow(contentRect:NSRect(origin:.zero,size:size),styleMask:[.titled,.closable,.miniaturizable,.resizable,.fullSizeContentView],backing:.buffered,defer:false)
        window.title=appName;window.titleVisibility = .visible;window.titlebarAppearsTransparent=false;window.appearance=NSAppearance(named:.darkAqua)
        window.backgroundColor=NSColor(calibratedRed:0.165,green:0.161,blue:0.188,alpha:1)
        window.contentView=web;window.minSize=NSSize(width:680,height:490);window.isReleasedWhenClosed=false
        if snapshotDir != nil { let left=NSScreen.screens.map{$0.frame.minX}.min() ?? 0;window.setFrameOrigin(NSPoint(x:left-2000,y:-4000));window.alphaValue=0.01;window.orderBack(nil) } else { window.center();window.makeKeyAndOrderFront(nil);NSApp.activate(ignoringOtherApps:true) }
        let menu=NSMenu();let root=NSMenuItem();menu.addItem(root);let app=NSMenu();root.submenu=app;app.addItem(withTitle:"Quit Local AI Studio",action:#selector(NSApplication.terminate(_:)),keyEquivalent:"q");let editRoot=NSMenuItem();menu.addItem(editRoot)
        let edit=NSMenu(title:"Правка");editRoot.submenu=edit
        for (title,name,key) in [("Отменить","undo:","z"),("Вырезать","cut:","x"),("Копировать","copy:","c"),("Вставить","paste:","v"),("Выделить всё","selectAll:","a")] {
            edit.addItem(withTitle:title,action:Selector(name),keyEquivalent:key)
        }
        let studioRoot=NSMenuItem();menu.addItem(studioRoot)
        let studio=NSMenu(title:"Студия");studioRoot.submenu=studio
        for (index,title) in ["Новый чат","Агент","Модели","Устройство","Разговор"].enumerated() {
            let item=studio.addItem(withTitle:title,action:#selector(showSection(_:)),keyEquivalent:["n","j","m",",","g"][index])
            item.tag=index;item.target=self
            if index==2 {item.keyEquivalentModifierMask=[.command,.shift]}
        }
        NSApp.mainMenu=menu
        startBackend()
    }
    @objc func showSection(_ sender:NSMenuItem) {
        web.evaluateJavaScript(["window.studio?.newChat()","window.studio?.goto('agent')","window.studio?.goto('models')","window.studio?.goto('settings')","window.studio?.goto('voice')"][sender.tag])
    }
    func startBackend() {
        guard let resources=Bundle.main.resourceURL else { showError("Resources unavailable");return }
        let executable=resources.appendingPathComponent("localai-backend"),worker=resources.appendingPathComponent("worker.py")
        let folder:URL
        if snapshotDir != nil {folder=FileManager.default.temporaryDirectory.appendingPathComponent("local-ai-capture-"+UUID().uuidString);tempData=folder}
        else { folder=FileManager.default.urls(for:.applicationSupportDirectory,in:.userDomainMask)[0].appendingPathComponent(appName,isDirectory:true) }
        do {try FileManager.default.createDirectory(at:folder,withIntermediateDirectories:true,attributes:[.posixPermissions:0o700])} catch {showError(error.localizedDescription);return}
        let proc=Process(), stdout=Pipe();proc.executableURL=executable;proc.arguments=["--data",folder.path,"--worker",worker.path,"--owner-pid",String(ProcessInfo.processInfo.processIdentifier)];proc.standardOutput=stdout
        let log=folder.appendingPathComponent("backend.log");FileManager.default.createFile(atPath:log.path,contents:nil,attributes:[.posixPermissions:0o600]);proc.standardError = try? FileHandle(forWritingTo:log)
        backend=proc
        do {try proc.run()}catch {showError(error.localizedDescription);return}
        DispatchQueue.global(qos:.userInitiated).async { [weak self] in
            let h=stdout.fileHandleForReading;var line=Data()
            while let b=try? h.read(upToCount:1), !b.isEmpty {if b[0]==10{break};line.append(b);if line.count>1024{break}}
            let str=String(data:line,encoding:.utf8) ?? ""
            DispatchQueue.main.async{[weak self] in guard let self=self else{return};guard let address=URL(string:str),address.scheme=="http",address.host=="127.0.0.1" else {self.showError("Go backend did not start. See backend.log.");return};self.base=address;self.web.load(URLRequest(url:address))}
        }
    }
    func showError(_ text:String) {if snapshotDir != nil {fputs(text,stderr);NSApp.terminate(nil);return};let alert=NSAlert();alert.messageText="Local AI Studio";alert.informativeText=text;alert.runModal();NSApp.terminate(nil)}
    func applicationShouldTerminateAfterLastWindowClosed(_ sender:NSApplication)->Bool {true}
    func applicationWillTerminate(_ notification:Notification) {mic.shutdown();if let p=backend,p.isRunning{p.terminate();p.waitUntilExit()};if let t=tempData{try? FileManager.default.removeItem(at:t)}}
    func webView(_ webView:WKWebView,decidePolicyFor navigationAction:WKNavigationAction,decisionHandler:@escaping(WKNavigationActionPolicy)->Void) {
        guard let u=navigationAction.request.url, u.scheme=="http",u.host=="127.0.0.1",u.port==base?.port else {decisionHandler(.cancel);return}
        if navigationAction.shouldPerformDownload {decisionHandler(.download)} else {decisionHandler(.allow)}
    }
    func webView(_ webView:WKWebView,navigationAction:WKNavigationAction,didBecome download:WKDownload){download.delegate=self}
    func download(_ download:WKDownload,decideDestinationUsing response:URLResponse,suggestedFilename:String,completionHandler:@escaping(URL?)->Void){let panel=NSSavePanel();panel.nameFieldStringValue=suggestedFilename;panel.beginSheetModal(for:window){r in completionHandler(r == .OK ? panel.url : nil)}}
    func webView(_ webView:WKWebView,runOpenPanelWith parameters:WKOpenPanelParameters,initiatedByFrame frame:WKFrameInfo,completionHandler:@escaping([URL]?)->Void){let panel=NSOpenPanel();panel.allowsMultipleSelection=parameters.allowsMultipleSelection;panel.canChooseDirectories=false;panel.canChooseFiles=true;panel.beginSheetModal(for:window){r in completionHandler(r == .OK ? panel.urls : nil)}}
    func webView(_ webView:WKWebView,runJavaScriptConfirmPanelWithMessage message:String,initiatedByFrame frame:WKFrameInfo,completionHandler:@escaping(Bool)->Void){let a=NSAlert();a.messageText=message;a.addButton(withTitle:"Продолжить");a.addButton(withTitle:"Отмена");a.beginSheetModal(for:window){r in completionHandler(r == .alertFirstButtonReturn)}}
    func webView(_ webView:WKWebView,didFinish navigation:WKNavigation!){guard let folder=snapshotDir,!snapshotsStarted else{return};snapshotsStarted=true;try? FileManager.default.createDirectory(at:folder,withIntermediateDirectories:true);DispatchQueue.main.asyncAfter(deadline:.now()+2){if CommandLine.arguments.contains("--scroll-smoke") { self.testScroll() } else if CommandLine.arguments.contains("--voice-smoke") { self.testVoice() } else if self.agentSmoke { self.testAgent() } else {self.uiSmoke ? self.testChat() : self.capture(0)}}}
    func snap(_ name:String,_ done:@escaping()->Void){
        let c=WKSnapshotConfiguration();c.rect=web.bounds;c.snapshotWidth=1120
        web.takeSnapshot(with:c){image,_ in
            if let image=image,let tiff=image.tiffRepresentation,let rep=NSBitmapImageRep(data:tiff),let png=rep.representation(using:.png,properties:[:]),let dir=self.snapshotDir{try? png.write(to:dir.appendingPathComponent(name))}
            done()
        }
    }
    func testAgent(){
        guard let dir=snapshotDir else {NSApp.terminate(nil);return}
        let goal="Создай файл welcome.txt с одной строкой Добрый день."
        web.callAsyncJavaScript("return await window.studio.testAgent(goal,{model:'qwen2',dryRun:true,maxIter:6,perms:{workspace_write:true}})",arguments:["goal":goal],in:nil,in:.page){ result in
            do {
                let obj=try result.get()
                try JSONSerialization.data(withJSONObject:obj,options:.prettyPrinted).write(to:dir.appendingPathComponent("agent-result.json"))
            } catch { fputs("Agent smoke failed: \\(error)\\n",stderr) }
            DispatchQueue.main.asyncAfter(deadline:.now()+0.5){ self.snap("agent-done.png"){NSApp.terminate(nil)} }
        }
    }
    func testVoice(){
        // Off-screen regression with the generated fixture in the test directory only.
        guard let dir=snapshotDir, let data=try? Data(contentsOf:dir.appendingPathComponent("synthetic.pcm")),data.count<=960000 else {NSApp.terminate(nil);return}
        web.callAsyncJavaScript("return await window.studio.testVoice(pcm)",arguments:["pcm":data.base64EncodedString()],in:nil,in:.page){ result in
            do {
                let obj=try result.get()
                try JSONSerialization.data(withJSONObject:obj,options:.prettyPrinted).write(to:dir.appendingPathComponent("voice-result.json"))
            } catch { fputs("Voice smoke failed: \(error)\\n",stderr) }
            self.screenshotViews=["voice","chat"];self.capture(0)
        }
    }
    func testScroll(){
        guard let dir=snapshotDir, tempData != nil else {NSApp.terminate(nil);return}
        let script = #"""
        const q=s=>document.querySelector(s),box=()=>q('.chat-scroll'),sleep=ms=>new Promise(r=>setTimeout(r,ms));
        async function wait(f){for(let i=0;i<600;i++){if(f())return;await sleep(100)}throw Error('timeout '+f)}
        for(const [id,n] of [['scroll-a',80],['scroll-b',40]]){
          const messages=Array.from({length:n},(_,i)=>({id:id+i,role:i%2?'assistant':'user',active:false,excluded:false,content:(i%2?'Раздел '+(i+1)+' оставим в архиве.':'Сохрани заметку '+(i+1)+' для обсуждения проекта.')}));
          const r=await fetch('/api/history',{method:'POST',headers:{'X-LocalAI':'1','Content-Type':'application/json'},body:JSON.stringify({id,title:'Архив '+n+' сообщений',model:'qwen2',updated:1,messages})});
          if(!r.ok)throw Error(await r.text());
        }
        q('#clearHistory').click();q('#clearHistory').click();
        async function select(id){const sel='.history-item[data-id="'+id+'"]';await wait(()=>q(sel));q(sel).click();await wait(()=>box()?.dataset.chatId===id)}
        await select('scroll-a');
        const gap=()=>box().scrollHeight-box().scrollTop-box().clientHeight;
        const initial=gap(),height=box().scrollHeight,viewport=box().clientHeight;
        q('#prompt').value='Составь нумерованный список из 12 разных идей для прогулки. По одному предложению на пункт.';q('#send').click();
        const answer=()=>q('.message[data-index="81"] .bubble')?.textContent||'';
        await wait(()=>answer().length>5);
        const first=answer().length,follow=gap();
        box().scrollTop=height/4;const top=box().scrollTop;
        let drift=0,changes=0,last=first;
        await wait(()=>{drift=Math.max(drift,Math.abs(box().scrollTop-top));if(answer().length>last){last=answer().length;changes++}return q('#send').textContent!=='■'&&q('.message:last-child .metrics')?.textContent.includes('TTFT')});
        const metrics=q('.message:last-child .metrics').textContent;
        await select('scroll-b');const second=gap();await select('scroll-a');const restored=box().scrollTop;
        return {height,viewport,initial,follow,first,last,changes,drift,top,second,restored,metrics,pass:height>viewport*4&&top>0&&Math.max(initial,second,follow,drift,Math.abs(restored-top))<3&&changes>=2};
        """#
        web.callAsyncJavaScript(script,arguments:[:],in:nil,in:.page){ result in
            do {try JSONSerialization.data(withJSONObject:result.get(),options:.prettyPrinted).write(to:dir.appendingPathComponent("scroll.json"))}
            catch {fputs("Scroll smoke failed: \(error)\n",stderr)}
            self.snap("reading.png"){self.web.evaluateJavaScript("window.studio.goto('settings');true"){_,_ in
                DispatchQueue.main.asyncAfter(deadline:.now()+0.5){self.snap("settings.png"){NSApp.terminate(nil)}}
            }}
        }
    }
    func testChat(){
        if recallSmoke {
            let code = """
            fetch('/api/history',{method:'POST',headers:{'X-LocalAI':'1','Content-Type':'application/json'},body:JSON.stringify({id:'synthetic-archive',title:'Тестовый разговор о фотограмметрии',model:'qwen2',updated:1,messages:[{id:'synthetic-1',role:'user',content:'Фотограмметрия для MacBook. Запомни код проекта.',active:false,excluded:false},{id:'synthetic-2',role:'assistant',content:'Код проекта: АЛЬФА-728. Используем снимки предметов с разных ракурсов.',active:false,excluded:false},{id:'synthetic-3',role:'assistant',content:'СЕКРЕТНЫЙ-МАРКЕР НЕ ДЛЯ КОНТЕКСТА',active:false,excluded:true}]})}).then(r=>{if(!r.ok)throw Error('seed'); document.querySelector('#prompt').value='Вспомни наш разговор о фотограмметрии: какой код проекта?';document.querySelector('#send').click()});true
            """
            web.evaluateJavaScript(code){_,error in if let error=error{fputs("Recall seed failed: \(error)\n",stderr);NSApp.terminate(nil);return};self.waitChat(0)}
            return
        }
        web.evaluateJavaScript("document.querySelector('#prompt').value='Предложи три короткие идеи для проекта на выходные. Не более 80 слов.'; document.querySelector('#send').click(); true") { _,error in
            if let error=error {fputs("UI test trigger failed: \(error)\n",stderr);NSApp.terminate(nil);return}
            self.waitChat(0)
        }
    }
    func waitChat(_ count:Int){
        web.evaluateJavaScript("({text:document.querySelector('.message.assistant .bubble')?.textContent||'',metrics:document.querySelector('.message.assistant .metrics')?.textContent||'',busy:document.querySelector('#send')?.textContent==='■',source:document.querySelector('.source-chat')?.textContent||'',sourceId:document.querySelector('.source-chat')?.dataset.sourceChat||''})") { obj,error in
            if let d=obj as? [String:Any], let txt=d["text"] as? String,let metrics=d["metrics"] as? String,txt.count>10,metrics.contains("TTFT"),d["busy"] as? Bool == false,(!self.recallSmoke || d["sourceId"] as? String == "synthetic-archive") {
                if let dir=self.snapshotDir {try? JSONSerialization.data(withJSONObject:d,options:.prettyPrinted).write(to:dir.appendingPathComponent("ui-chat-result.json"))}
                let c=WKSnapshotConfiguration();c.rect=self.web.bounds;c.snapshotWidth=1120
                self.web.takeSnapshot(with:c){image,error in
                    if let image=image,let tiff=image.tiffRepresentation,let rep=NSBitmapImageRep(data:tiff),let png=rep.representation(using:.png,properties:[:]),let dir=self.snapshotDir{try? png.write(to:dir.appendingPathComponent("chat-live.png"));print("Live native UI chat passed")}
                    self.web.evaluateJavaScript("document.querySelector('#ringButton').click(); true"){_,_ in
                        DispatchQueue.main.asyncAfter(deadline:.now()+0.5){
                            self.web.takeSnapshot(with:c){image,_ in
                                if let image=image,let tiff=image.tiffRepresentation,let rep=NSBitmapImageRep(data:tiff),let png=rep.representation(using:.png,properties:[:]),let dir=self.snapshotDir{try? png.write(to:dir.appendingPathComponent("context.png"));print("Captured context")}
                                self.web.evaluateJavaScript("document.querySelector('#contextDialog').close();window.studio.goto('settings');true"){_,_ in
                                    DispatchQueue.main.asyncAfter(deadline:.now()+0.7){
                                        self.web.takeSnapshot(with:c){image,_ in
                                            if let image=image,let tiff=image.tiffRepresentation,let rep=NSBitmapImageRep(data:tiff),let png=rep.representation(using:.png,properties:[:]),let dir=self.snapshotDir{try? png.write(to:dir.appendingPathComponent("settings-live.png"));print("Captured settings")}
                                            if self.recallSmoke {
                                                self.web.evaluateJavaScript("window.studio.goto('chat');document.querySelector('.source-chat').click();true"){_,_ in
                                                    DispatchQueue.main.asyncAfter(deadline:.now()+0.9){
                                                        self.web.evaluateJavaScript("({opened:document.querySelector('#conversation')?.textContent.includes('АЛЬФА-728'),full:document.querySelector('#conversation')?.textContent.includes('СЕКРЕТНЫЙ-МАРКЕР')})"){obj,_ in
                                                            if let d=obj as? [String:Any],let dir=self.snapshotDir{try? JSONSerialization.data(withJSONObject:d,options:.prettyPrinted).write(to:dir.appendingPathComponent("source-open-result.json"))}
                                                            self.web.takeSnapshot(with:c){image,_ in
                                                                if let image=image,let tiff=image.tiffRepresentation,let rep=NSBitmapImageRep(data:tiff),let png=rep.representation(using:.png,properties:[:]),let dir=self.snapshotDir{try? png.write(to:dir.appendingPathComponent("source-chat.png"));print("Captured full archived chat")}
                                                                NSApp.terminate(nil)
                                                            }
                                                        }
                                                    }
                                                }
                                            }else{NSApp.terminate(nil)}
                                        }
                                    }
                                }
                            }
                        }
                    }
                };return
            }
            if count>=120{fputs("UI chat timeout: \(String(describing:obj))\n",stderr);NSApp.terminate(nil);return}
            DispatchQueue.main.asyncAfter(deadline:.now()+0.5){self.waitChat(count+1)}
        }
    }
    func capture(_ i:Int){guard i<screenshotViews.count else {NSApp.terminate(nil);return};let screen=screenshotViews[i]
        web.evaluateJavaScript("window.studio && window.studio.goto('\(screen)')"){_,error in
            if let error=error {fputs("JS: \(error)\n",stderr)}
            DispatchQueue.main.asyncAfter(deadline:.now()+0.6){
                let c=WKSnapshotConfiguration();c.rect=self.web.bounds;c.snapshotWidth=NSNumber(value:1120)
                self.web.takeSnapshot(with:c){image,error in
                    if let image=image,let tiff=image.tiffRepresentation,let rep=NSBitmapImageRep(data:tiff),let png=rep.representation(using:.png,properties:[:]),let dir=self.snapshotDir {try? png.write(to:dir.appendingPathComponent("\(screen).png"));print("Captured \(screen)")}
                    else {fputs("Snapshot \(screen) failed: \(String(describing:error))\n",stderr)}
                    self.capture(i+1)
                }
            }
        }
    }
}
@main struct Launcher {
    static func main() {
        let app=NSApplication.shared
        let delegate=StudioApp()
        app.delegate=delegate
        withExtendedLifetime(delegate){app.run()}
    }
}
