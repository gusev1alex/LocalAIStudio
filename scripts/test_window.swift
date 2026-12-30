import AppKit
import ApplicationServices
let app=NSApplication.shared
app.setActivationPolicy(.accessory)
let panel=NSWindow(contentRect:NSRect(x:-6000,y:-6000,width:400,height:170),styleMask:[.titled],backing:.buffered,defer:false)
panel.title="Studio AX Test"
let button=NSButton(checkboxWithTitle:"Toggle",target:nil,action:nil)
button.frame=NSRect(x:35,y:50,width:150,height:32);panel.contentView?.addSubview(button)
panel.alphaValue=0.01;panel.orderBack(nil)
let pid=ProcessInfo.processInfo.processIdentifier,wid=panel.windowNumber
DispatchQueue.main.asyncAfter(deadline:.now()+0.4){
 guard AXIsProcessTrusted(), CGPreflightScreenCaptureAccess() else{print("Blocked by standard TCC. AX \(AXIsProcessTrusted()), Screen \(CGPreflightScreenCaptureAccess()). No action.");exit(0)}
 guard let list=CGWindowListCopyWindowInfo(.optionIncludingWindow,CGWindowID(wid)) as? [[String:Any]],let b=list.first?["kCGWindowBounds"] as? [String:NSNumber] else{print("offscreen window unavailable");exit(0)}
 let window:[String:Any]=["pid":pid,"id":wid,"title":panel.title,"bounds":["X","Y","Width","Height"].map{b[$0]!.intValue}]
 let binary=CommandLine.arguments[1]
 DispatchQueue.global().async{
 func call(_ a:[String:Any])->[[String:Any]]{
 let p=Process(),inPipe=Pipe(),outPipe=Pipe()
 p.executableURL=URL(fileURLWithPath:binary);p.standardInput=inPipe;p.standardOutput=outPipe
 do{try p.run();try inPipe.fileHandleForWriting.write(contentsOf:JSONSerialization.data(withJSONObject:["window":window,"action":a]));try inPipe.fileHandleForWriting.close()
 let data=outPipe.fileHandleForReading.readDataToEndOfFile()
 return try JSONSerialization.jsonObject(with:data) as! [[String:Any]]
 }catch{print(error);exit(1)}
 }
 guard let found=call(["kind":"observe"]).first(where:{$0["title"] as? String=="Toggle"}) else{print("no test button");exit(1)}
 _=call(["kind":"click","x":found["x"]!,"y":found["y"]!])
 DispatchQueue.main.asyncAfter(deadline:.now()+0.3){print("test checkbox toggled \(button.state == .on)");exit(button.state == .on ? 0:1)}
 }
}
app.run()

