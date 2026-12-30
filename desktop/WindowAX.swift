import AppKit
import ApplicationServices
struct Win: Decodable { let id,pid:Int; let title:String; let bounds:[Int] }
struct Action: Decodable {let kind:String;let x,y:Int?;let text,key:String?}
struct Request: Decodable {let window:Win;let action:Action}
func fail(_ s:String)->Never{FileHandle.standardError.write(Data(s.utf8));exit(1)}
func attr(_ e:AXUIElement,_ k:String)->CFTypeRef?{
 var value:CFTypeRef?
 guard AXUIElementCopyAttributeValue(e,k as CFString,&value) == .success else{return nil}
 return value
}
func string(_ e:AXUIElement,_ k:String)->String{attr(e,k) as? String ?? ""}
func frame(_ e:AXUIElement)->CGRect?{
 guard let pos=attr(e,kAXPositionAttribute),let size=attr(e,kAXSizeAttribute),CFGetTypeID(pos)==AXValueGetTypeID(),CFGetTypeID(size)==AXValueGetTypeID() else{return nil}
 var p=CGPoint.zero;var s=CGSize.zero
 guard AXValueGetValue(pos as! AXValue,.cgPoint,&p),AXValueGetValue(size as! AXValue,.cgSize,&s) else{return nil}
 return CGRect(origin:p,size:s)
}
let request=try JSONDecoder().decode(Request.self,from:FileHandle.standardInput.readDataToEndOfFile())
let w=request.window,a=request.action
guard AXIsProcessTrusted(),w.pid>0,w.bounds.count==4 else{fail("Accessibility required")}
let app=AXUIElementCreateApplication(pid_t(w.pid))
AXUIElementSetMessagingTimeout(app,0.3)
let rect=CGRect(x:w.bounds[0],y:w.bounds[1],width:w.bounds[2],height:w.bounds[3])
func pinned()->AXUIElement{
 guard let list=CGWindowListCopyWindowInfo(.optionIncludingWindow,CGWindowID(w.id)) as? [[String:Any]],list.count==1,list[0]["kCGWindowOwnerPID"] as? Int == w.pid,list[0]["kCGWindowName"] as? String == w.title,let wins=attr(app,kAXWindowsAttribute) as? [AXUIElement] else{fail("Window unavailable")}
 let matches=wins.filter{string($0,kAXTitleAttribute)==w.title && frame($0)==rect}
 guard matches.count==1 else{fail("Ambiguous window")}
 return matches[0]
}
let window=pinned()
var rows=[[String:Any]](),seen=0
let point=CGPoint(x:w.bounds[0]+(a.x ?? 0),y:w.bounds[1]+(a.y ?? 0))
var target:AXUIElement?
func walk(_ node:AXUIElement,_ depth:Int){
 guard seen<180,depth<12,rows.count<55 else{return};seen+=1
 var pid:pid_t=0
 guard AXUIElementGetPid(node,&pid) == .success,pid==w.pid else{return}
 let role=string(node,kAXRoleAttribute)
 guard !string(node,kAXSubroleAttribute).contains("Secure") else{return}
 if let box=frame(node),rect.intersects(box),["AXButton","AXCheckBox","AXTextField","AXTextArea","AXStaticText","AXScrollBar","AXRadioButton","AXLink"].contains(role){
 let editable=role=="AXTextField" || role=="AXTextArea"
 var label=string(node,kAXTitleAttribute)
 if !editable && role=="AXStaticText"{label=string(node,kAXValueAttribute)}
 rows.append(["role":role,"title":String(label.prefix(72)),"x":Int(box.midX-rect.minX),"y":Int(box.midY-rect.minY)])
 if box.contains(point) && ((a.kind=="click" && ["AXButton","AXCheckBox","AXRadioButton"].contains(role)) || (a.kind=="type_text" && editable) || (a.kind=="scroll" && role=="AXScrollBar")){target=node}
 }
 for child in (attr(node,kAXChildrenAttribute) as? [AXUIElement] ?? []){walk(child,depth+1)}
}
walk(window,0)
guard CFEqual(window,pinned()) else{fail("Window changed")}
if a.kind != "observe" {
 guard let t=target,let parent=attr(t,kAXWindowAttribute),CFEqual(parent,window),frame(t)?.contains(point)==true else{fail("No matching control")}
 var result:AXError
 switch a.kind{
 case "click":result=AXUIElementPerformAction(t,kAXPressAction as CFString)
 case "type_text":result=AXUIElementSetAttributeValue(t,kAXValueAttribute as CFString,(a.text ?? "") as CFString)
 case "scroll":result=AXUIElementPerformAction(t,(a.key=="up" ? kAXDecrementAction:kAXIncrementAction) as CFString)
 default:fail("Unsupported action")
 }
 guard result == .success else{fail("Action rejected")}
}
FileHandle.standardOutput.write(try JSONSerialization.data(withJSONObject:rows))
