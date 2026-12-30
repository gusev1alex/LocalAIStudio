import AVFoundation
import WebKit

// One capture session, no changes to the system default or application audio output.
// Delivery is identified by the same per-turn ID as the local backend.
final class Microphone: NSObject, WKScriptMessageHandler, AVCaptureAudioDataOutputSampleBufferDelegate {
    weak var web: WKWebView?
    var disabled = false
    private let queue = DispatchQueue(label: "local.ai.studio.microphone")
    private var session: AVCaptureSession?
    private var source: AVCaptureAudioDataOutput?
    private var token = ""
    private var converter: AVAudioConverter?
    private var pcm = Data()
    private let dst = AVAudioFormat(commonFormat: .pcmFormatInt16,sampleRate:16000,channels:1,interleaved:true)!
    private let pending = DispatchSemaphore(value:12)

    func emit(_ payload: [String:Any]) {
        guard let data=try? JSONSerialization.data(withJSONObject:payload), let json=String(data:data,encoding:.utf8) else {return}
        DispatchQueue.main.async { [weak self] in self?.web?.evaluateJavaScript("window.studio?.microphone(\(json))") }
    }
    func userContentController(_ userContentController: WKUserContentController,didReceive message:WKScriptMessage){
        guard let web=web, web === message.webView, message.frameInfo.isMainFrame,
              let url=web.url,url.host=="127.0.0.1",url.scheme=="http",
              message.frameInfo.securityOrigin.port == url.port,
              let q=message.body as? [String:String],let action=q["action"] else{return}
        if action=="status" || action=="permission" {
            if disabled {emit(["access":"test","devices":[]]);return}
            if action=="permission" && AVCaptureDevice.authorizationStatus(for:.audio) == .notDetermined {
                AVCaptureDevice.requestAccess(for:.audio){[weak self] _ in self?.report()}
            } else { report() }
            return
        }
        let id=q["id"] ?? ""
        if action=="stop" || action=="finishPreset" {queue.async{
            if self.token==id {
                if action=="finishPreset" && !self.pcm.isEmpty {self.emit(["id":id,"pcm":self.pcm.base64EncodedString()])}
                self.stop()
                if action=="finishPreset" {self.emit(["id":id,"recorded":true])}
            }
        };return}
        guard (action=="start" || action=="startPreset"), !disabled, !id.isEmpty,
              AVCaptureDevice.authorizationStatus(for:.audio) == .authorized else {
            emit(["id":id,"error":"Разрешите доступ к микрофону"]);return
        }
        queue.async { self.start(q["device"] ?? "",id,action=="startPreset") }
    }
    private func devices()->[AVCaptureDevice] {
        AVCaptureDevice.DiscoverySession(deviceTypes:[.microphone,.external],mediaType:.audio,position:.unspecified).devices
    }
    private func report(){
        let status=AVCaptureDevice.authorizationStatus(for:.audio)
        var list=[[String:String]]()
        if status == .authorized { list=devices().map { ["id":$0.uniqueID,"name":$0.localizedName] } }
        emit(["access":status == .authorized ? "yes" : status == .notDetermined ? "ask":"denied","devices":list])
    }
    func shutdown(){queue.async{self.stop()}}
    private func stop(){
        source?.setSampleBufferDelegate(nil, queue:nil)
        session?.stopRunning()
        session=nil;source=nil;token="";converter=nil;pcm.removeAll()
    }
    private func fail(_ message:String){
        emit(["id":token,"error":message]);stop()
    }
    private func start(_ uid:String,_ id:String,_ preset:Bool){
        stop();token=id
        guard let d=uid.isEmpty ? AVCaptureDevice.default(for:.audio) : devices().first(where:{$0.uniqueID==uid}) else{
            fail("Микрофон не найден. Обновите список устройств.");return
        }
        let capture=AVCaptureSession(), out=AVCaptureAudioDataOutput()
        do {
            let input=try AVCaptureDeviceInput(device:d)
            guard capture.canAddInput(input) else{fail("Вход занят");return}
            capture.addInput(input)
            guard capture.canAddOutput(out) else{fail("Недоступен поток микрофона");return}
            capture.addOutput(out)
            out.setSampleBufferDelegate(self,queue:queue)
            session=capture;source=out
            capture.startRunning()
            if !capture.isRunning{fail("Не удалось запустить микрофон");return}
            if !preset {queue.asyncAfter(deadline:.now()+45){[weak self] in
                if self?.token==id{self?.fail("Запись остановлена по таймауту")}
            }}
        } catch {fail(error.localizedDescription)}
    }
    func captureOutput(_ output:AVCaptureOutput,didOutput sample:CMSampleBuffer,from connection:AVCaptureConnection){
        guard output === source else{return}
        let n=CMSampleBufferGetNumSamples(sample)
        guard n>0,let desc=CMSampleBufferGetFormatDescription(sample),
              let asbd=CMAudioFormatDescriptionGetStreamBasicDescription(desc),
              let format=AVAudioFormat(streamDescription:asbd),
              let buf=AVAudioPCMBuffer(pcmFormat:format,frameCapacity:AVAudioFrameCount(n)) else {fail("Неподдерживаемый формат входа");return}
        buf.frameLength=buf.frameCapacity
        guard CMSampleBufferCopyPCMDataIntoAudioBufferList(sample,at:0,frameCount:Int32(n),into:buf.mutableAudioBufferList)==noErr else{fail("Не удалось прочитать PCM");return}
        if converter?.inputFormat != format {converter=AVAudioConverter(from:format,to:dst)}
        guard let converter=converter,let converted=AVAudioPCMBuffer(pcmFormat:dst,frameCapacity:AVAudioFrameCount(ceil(Double(n)*16000/format.sampleRate)+32)) else{fail("Ошибка преобразования входа");return}
        var once=false
        let result=converter.convert(to:converted,error:nil){_,status in
            if once{status.pointee = .noDataNow;return nil}
            once=true;status.pointee = .haveData;return buf
        }
        guard result != .error,let data=converted.int16ChannelData?[0] else{fail("Ошибка преобразования PCM");return}
        pcm.append(Data(bytes:data,count:Int(converted.frameLength)*2))
        while pcm.count>=2048 {
            let b64=pcm.prefix(2048).base64EncodedString();pcm.removeFirst(2048)
            guard pending.wait(timeout:.now()) == .success else{fail("Обработка отстаёт. Повторите запись.");return}
            let id=token,gate=pending
            DispatchQueue.main.async { [weak self] in
                guard let web=self?.web else{gate.signal();return}
                web.callAsyncJavaScript("window.studio?.microphone({id,pcm})",arguments:["id":id,"pcm":b64],in:nil,in:.page){_ in gate.signal()}
            }
        }
    }
}
