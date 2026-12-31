// Conversation uses the same composer / SQLite transaction as the text screen.
window.createVoice = ({$,esc,api,toast,models,selectModel,conversation,send,refresh,goChat})=>{
 let cfg,access='',devices=[],current=null,ac=null,live=false,preview=null,voiceEdit='',promptEdit='',status='Готов к разговору',busySave=false,recordingPreset=null,recordedFile=null,recordedURL='',pendingDictation=null
 const post=(path,obj,signal)=>api('/api/voice/'+path,{method:'POST',body:JSON.stringify(obj),signal})
 const nativeMic=()=>!!window.webkit?.messageHandlers?.mic
 const mic=(action,v)=>{if(nativeMic())return window.webkit.messageHandlers.mic.postMessage({action,id:v?.id||'',device:cfg?.Device||''});if(action==='permission')return webPermission(true);if(action==='status')return webPermission(false);if(action==='start')return startWebTurn(v);if(action==='stop')return closeWebPreset(v)}
 const b64=bytes=>{let s='';for(let i=0;i<bytes.length;i+=8192)s+=String.fromCharCode(...bytes.subarray(i,i+8192));return btoa(s)}
 const bytes=s=>Uint8Array.from(atob(s),x=>x.charCodeAt(0))
 const uuid=()=>crypto.randomUUID?.()||Date.now().toString()+Math.random().toString(36)
 const options=(list,id,empty)=>'<option value="">'+esc(empty)+'</option>'+list.map(x=>'<option value="'+esc(x.ID)+'" '+(id===x.ID?'selected':'')+'>'+esc(x.Name)+'</option>').join('')
 const selected=(list,id)=>list.find(x=>x.ID===id)
 const check=v=>{if(v!==current||v.abort.signal.aborted)throw new DOMException('Остановлено','AbortError')}
 // Dictation reuses the voice capture and Whisper SSE pipeline; it never sends or executes a task.
 const micIcon='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="2" width="6" height="13" rx="3"/><path d="M5 10v2a7 7 0 0 0 14 0v-2M12 19v3m-4 0h8"/></svg>';
 const stopIcon='<svg viewBox="0 0 24 24" fill="currentColor"><rect x="6" y="6" width="12" height="12" rx="2.5"/></svg>';
 function syncDictation(){
  const target=pendingDictation?.target||current?.dictation?.target;
  for(const [id,field] of [['dictateChat','prompt'],['dictateAgent','agentGoal']]){
   const b=$('#'+id);if(!b)continue;
   const active=target===field, recording=active&&!!current?.recording;
   let label=active?(recording?'Завершить запись':current?.ended?'Прервать распознавание':'Отменить голосовой ввод'):'Диктовать через Whisper';
   b.innerHTML=(recording?stopIcon:micIcon);
   b.classList.toggle('recording',recording);b.classList.toggle('preparing',active&&!recording);
   b.setAttribute('aria-pressed',String(active));b.setAttribute('aria-label',label);b.title=label;
   const msg=$('#'+id+'Status');if(msg)msg.textContent=active?(recording?'Запись…':current?.ended?'Распознаю…':'Подготовка…'):'';
  }
 }
 function clearPendingDictation(){if(!pendingDictation)return;clearTimeout(pendingDictation.timer);pendingDictation=null;syncDictation()}
 function appendDictation(dest,text){
  const field=$('#'+dest.target),view=$('#content')?.dataset.view;
  if(!field||field.disabled||view!==dest.view)throw Error('Поле ввода изменилось. Повторите запись.');
  const raw=field.value, from=Math.min(dest.from,raw.length), to=Math.min(dest.to,raw.length);
  // Preserve any edits made during recording. Insert at the saved selection only if the draft has not changed.
  const unchanged=raw===dest.original;const i=unchanged?from:raw.length,j=unchanged?to:raw.length;
  const left=raw.slice(0,i),right=raw.slice(j),insert=(left&&!/\s$/.test(left)?' ':'')+text+(right&&!/^\s/.test(right)?' ':'');
  field.value=left+insert+right;field.dispatchEvent(new Event('input',{bubbles:true}));
  field.focus({preventScroll:true});field.setSelectionRange(left.length+insert.length,left.length+insert.length);
 }
 async function toggleDictation(target){
  if(pendingDictation){clearPendingDictation();return}
  if(current?.dictation){if(current.recording)finish();else stop('Голосовой ввод отменён');return}
  if(current||busySave||recordingPreset)return toast('Сначала завершите разговор или запись');
  if(!['prompt','agentGoal'].includes(target))return;
  const field=$('#'+target);if(!field||field.disabled)return;
  const view=$('#content')?.dataset.view;
  if(view!==(target==='prompt'?'chat':'agent'))return;
  const dest={target,view,original:field.value,from:field.selectionStart??field.value.length,to:field.selectionEnd??field.value.length};
  pendingDictation={...dest,timer:setTimeout(()=>{clearPendingDictation();toast('Не получено разрешение микрофона')},60000)};
  syncDictation();
  // Native permission result is asynchronous, web permission uses the same callback.
  try{mic('permission')}catch(e){clearPendingDictation();toast(e.message)}
 }
 function update(){
  syncDictation();
  if(!$('#voiceStatus'))return
  $('#voiceStatus').textContent=status
  $('#voiceBox').classList.toggle('active',!!current)
  $('#voiceStop').hidden=!current
  $('#backChat').disabled=!!current
  $('#voiceFinish').hidden=!current?.recording
  $('#grantQuick').hidden=!!current||access==='yes'||access==='test';$('#grantQuick').textContent=access==='denied'?'Проверить доступ':'Разрешить микрофон';$('#voiceStart').hidden=!!current||access!=='yes'
  $('#voicePTT').hidden=access!=='yes'||!!current&&!(current.mode==='ptt'&&!current.ended)
  $('#voiceStart').disabled=$('#voicePTT').disabled=access!=='yes'||busySave||!!recordingPreset
  $('#voiceInterrupt').hidden=!current||current.recording||!current.canInterrupt||access!=='yes'
  $('#voicePanel').disabled=!!current||busySave
  $('#voiceLog').innerHTML=conversation()
  $('#voiceLog').scrollTop=$('#voiceLog').scrollHeight
 }
 function state(s){status=s;update()}
 function permission(){
  if(pendingDictation){
   const dest=pendingDictation;clearPendingDictation();
   if(access==='yes'){start('dictate',null,dest)}
   else toast(access==='test'?'Микрофон недоступен в деморежиме':'Разрешите микрофон в настройках системы и повторите');
  }
  if(!$('#grant'))return
  $('#grant').textContent=access==='yes'?'Обновить входы':access==='denied'?'Проверить доступ':access==='test'?'Демо без микрофона':'Разрешить микрофон'
  $('#grant').disabled=access==='test'
  if(access==='test')state('Демо без микрофона');else if(access==='denied')state(nativeMic()?'macOS → Конфиденциальность и безопасность → Микрофон':'Разрешите микрофон в настройках браузера')
  const list=devices.map(x=>({ID:x.id,Name:x.name}))
  if(cfg.Device&&!selected(list,cfg.Device))list.push({ID:cfg.Device,Name:'Вход недоступен'})
  $('#voiceDevice').innerHTML=options(list,cfg.Device,'Системный вход')
  update()
 }
 function microphone(e){
  if(e.access){access=e.access;devices=e.devices;permission();return}
  if(recordingPreset&&e.id===recordingPreset.id){
   if(e.error){cancelPreset(e.error);return}
   if(e.pcm){addPresetPCM(bytes(e.pcm));return}
   if(e.recorded){completePreset();return}
  }
  const v=current
  if(!v||e.id!==v.id||!v.recording)return
  if(e.error)return stop(e.error)
  if(e.pcm){
   clearTimeout(v.stall);v.stall=setTimeout(()=>{if(v===current&&v.recording)stop('Нет сигнала устройства')},3000)
   const a=new Int16Array(bytes(e.pcm).buffer)
   let level=0;for(const n of a)level+=n*n
   if($('#voiceMeter'))$('#voiceMeter').value=Math.min(1,Math.sqrt(level/a.length)/10000)
   frame(v,{pcm:e.pcm})
  }
 }

 function clearRecorded(){
  recordedFile=null;if(recordedURL)URL.revokeObjectURL(recordedURL);recordedURL='';
  if($('#previewRecorded'))$('#previewRecorded').hidden=true
 }
 function addPresetPCM(chunk){
  const v=recordingPreset;if(!v||!chunk.length)return;
  // Browser retains a list of small PCM blocks rather than repeatedly copying it.
  v.parts.push(chunk);v.size+=chunk.byteLength;
  if($('#presetRecordStatus'))$('#presetRecordStatus').textContent='Запись… '+(v.size/32000).toFixed(1)+' с'
 }
 function wavFile(parts,size){
  if(size<=0||size>0xffffffff-36)throw Error('Размер превышает границу формата RIFF WAV; сохраните несколько записей.')
  const h=new ArrayBuffer(44),d=new DataView(h),t=(o,s)=>[...s].forEach((x,i)=>d.setUint8(o+i,x.charCodeAt(0)));
  t(0,'RIFF');d.setUint32(4,size+36,true);t(8,'WAVE');t(12,'fmt ');d.setUint32(16,16,true);d.setUint16(20,1,true);d.setUint16(22,1,true);d.setUint32(24,16000,true);d.setUint32(28,32000,true);d.setUint16(32,2,true);d.setUint16(34,16,true);t(36,'data');d.setUint32(40,size,true);
  return new File([h,...parts],'voice-'+Date.now()+'.wav',{type:'audio/wav'})
 }
 function presetControls(active){
  if($('#recordPreset'))$('#recordPreset').hidden=active
  if($('#finishPreset'))$('#finishPreset').hidden=!active
  if($('#savePreset'))$('#savePreset').disabled=active
  if($('#presetPick'))$('#presetPick').disabled=active
  if($('#wavFile'))$('#wavFile').disabled=active
  update()
 }
 function closeWebPreset(v){
  if(!v)return;for(const key of ['processor','source','silent']){try{v[key]?.disconnect()}catch{}v[key]=null}
  v.stream?.getTracks().forEach(t=>t.stop());v.stream=null;v.context?.close().catch(()=>{});v.context=null;
 }
 function cancelPreset(msg='Запись отменена'){
  const v=recordingPreset;if(!v)return;recordingPreset=null;clearTimeout(v.finishTimer);
  if(nativeMic())mic('stop',v);else closeWebPreset(v);
  presetControls(false);if($('#presetRecordStatus'))$('#presetRecordStatus').textContent=msg
 }
 function completePreset(){
  const v=recordingPreset;if(!v)return;recordingPreset=null;clearTimeout(v.finishTimer);
  if(!nativeMic())closeWebPreset(v);presetControls(false);
  try{clearRecorded();recordedFile=wavFile(v.parts,v.size);recordedURL=URL.createObjectURL(recordedFile);$('#wavFile').value='';$('#previewRecorded').hidden=false;$('#presetRecordStatus').textContent='Готово: '+(v.size/32000).toFixed(1)+' с, '+(recordedFile.size/1048576).toFixed(2)+' МиБ WAV';if(!$('#presetName').value)$('#presetName').value='Мой голос';}
  catch(e){toast(e.message)}
 }
 async function webPermission(request){
  if(!navigator.mediaDevices?.getUserMedia){access='denied';permission();return}
  try{
   if(request){const stream=await navigator.mediaDevices.getUserMedia({audio:true});stream.getTracks().forEach(x=>x.stop());access='yes'}
   else if(navigator.permissions?.query){const p=await navigator.permissions.query({name:'microphone'});access=p.state==='granted'?'yes':p.state==='denied'?'denied':'ask'}
   devices=(await navigator.mediaDevices.enumerateDevices()).filter(x=>x.kind==='audioinput').map(x=>({id:x.deviceId,name:x.label||'Микрофон'}));
  }catch(e){access='denied';if(request)toast(e.message)}
  permission()
 }
 function webAudioOptions(){return {channelCount:1,echoCancellation:false,noiseSuppression:false,autoGainControl:false,...(cfg?.Device?{deviceId:{exact:cfg.Device}}:{})}}
 async function startWebTurn(v){
  try{
   v.stream=await navigator.mediaDevices.getUserMedia({audio:webAudioOptions()});if(current!==v||!v.recording){closeWebPreset(v);return}
   v.context=new AudioContext({sampleRate:16000});await v.context.resume();if(current!==v||!v.recording){closeWebPreset(v);return}
   v.source=v.context.createMediaStreamSource(v.stream);v.processor=v.context.createScriptProcessor(4096,1,1);v.silent=v.context.createGain();v.silent.gain.value=0;
   v.processor.onaudioprocess=e=>{if(current!==v||!v.recording)return;const data=e.inputBuffer.getChannelData(0),rate=v.context.sampleRate;let out=new Int16Array(Math.floor(data.length*16000/rate));for(let i=0;i<out.length;i++){const pos=i*rate/16000,j=Math.floor(pos),f=pos-j;out[i]=Math.round(Math.max(-1,Math.min(1,data[j]*(1-f)+data[Math.min(j+1,data.length-1)]*f))*32767)}microphone({id:v.id,pcm:b64(new Uint8Array(out.buffer))})};
   v.source.connect(v.processor);v.processor.connect(v.silent);v.silent.connect(v.context.destination)
  }catch(e){if(current===v)stop(e.message)}
 }
 async function startPreset(){
  if(current||busySave||recordingPreset)return;preview?.pause();clearRecorded();
  const v=recordingPreset={id:uuid(),parts:[],size:0};presetControls(true);
  try {
   if(nativeMic()){if(access!=='yes'){cancelPreset('Разрешите микрофон и нажмите запись снова');mic('permission');return}mic('startPreset',v)}
   else{
    if(!navigator.mediaDevices?.getUserMedia)throw Error('Микрофон недоступен. Разрешите его в браузере.')
    v.stream=await navigator.mediaDevices.getUserMedia({audio:webAudioOptions()});
    if(recordingPreset!==v){closeWebPreset(v);return}
    v.context=new AudioContext({sampleRate:16000});await v.context.resume();
    if(recordingPreset!==v){closeWebPreset(v);return}
    v.source=v.context.createMediaStreamSource(v.stream);v.processor=v.context.createScriptProcessor(4096,1,1);v.silent=v.context.createGain();v.silent.gain.value=0;
    v.processor.onaudioprocess=e=>{
     if(recordingPreset!==v)return;const data=e.inputBuffer.getChannelData(0),rate=v.context.sampleRate;
     const count=Math.floor(data.length*16000/rate),out=new Int16Array(count);
     for(let i=0;i<count;i++){const pos=i*rate/16000,j=Math.floor(pos),f=pos-j;const x=data[j]*(1-f)+(data[Math.min(j+1,data.length-1)]||0)*f;out[i]=Math.round(Math.max(-1,Math.min(1,x))*32767)}
     addPresetPCM(new Uint8Array(out.buffer))
    };v.source.connect(v.processor);v.processor.connect(v.silent);v.silent.connect(v.context.destination)
   }
   if($('#presetRecordStatus'))$('#presetRecordStatus').textContent='Запись началась…'
  }catch(e){cancelPreset(e.message);toast(e.message)}
 }
 function finishPreset(){
  const v=recordingPreset;if(!v)return;
  if(nativeMic()){mic('finishPreset',v);v.finishTimer=setTimeout(()=>{if(recordingPreset===v)completePreset()},1500)}
  else completePreset()
 }
 function frame(v,data){
  if(v.queue++>16)return stop('Перегрузка записи. Повторите фразу.')
  v.pending=v.pending.then(async()=>{
   check(v)
   if(v.ended)return
   await post('frame',{id:v.id,...data},v.abort.signal)
  }).catch(e=>{if(v===current&&!v.ended&&e.name!=='AbortError')stop(e.message)}).finally(()=>v.queue--)
  return v.pending
 }
 function closeMic(v){
  v.recording=false;clearTimeout(v.stall);clearTimeout(v.limit);mic('stop',v)
  if($('#voiceMeter'))$('#voiceMeter').value=0
 }
 function finish(){
  const v=current;if(!v?.recording)return
  closeMic(v);state('Распознаю…');frame(v,{finish:true})
 }
 function stop(msg='Разговор остановлен'){
  const v=current;if(!v)return
  live=false;current=null;v.ended=true
  closeMic(v);v.abort.abort()
  post('frame',{id:v.id,cancel:true}).catch(()=>{})
  for(const node of v.nodes)try{node.stop()}catch{}
  v.nodes.clear()
  if(ac){ac.close().catch(()=>{});ac=null}
  state(msg)
 }
 function toBuffer(ctx,pcm,rate){
  const buffer=ctx.createBuffer(1,pcm.length,rate)
  buffer.getChannelData(0).set(Float32Array.from(pcm,x=>x/32768))
  return buffer
 }
 async function verifyOutput(v){
  const rate=v.offline[0].rate,ctx=new OfflineAudioContext(1,v.samples,rate)
  let pos=0
  for(const block of v.offline){
   const node=ctx.createBufferSource()
   node.buffer=toBuffer(ctx,block.pcm,block.rate)
   node.connect(ctx.destination);node.start(pos/rate);pos+=block.pcm.length
  }
  const rendered=(await ctx.startRendering()).getChannelData(0)
  let i=0
  for(const block of v.offline)for(const value of block.pcm){
   if(Math.abs(rendered[i++]-value/32768)>1/32768)throw Error('Разрыв очереди PCM')
  }
  return i
 }
 function output(v,d){
  if(d.seq!==v.count++)throw Error('Нарушена очередь звука')
  const pcm=new Int16Array(bytes(d.pcm).buffer)
  if(!v.first){v.first=performance.now();state(v.test?'Проверка синтеза':'Отвечаю…')}
  v.samples+=pcm.length
  if(v.test){
   // Exercise the same PCM conversion and sequencing without connection to a speaker.
   v.offline.push({pcm,rate:d.rate});return
  }
  const buffer=toBuffer(ac,pcm,d.rate)
  const node=ac.createBufferSource();node.buffer=buffer;node.connect(ac.destination)
  node.onended=()=>v.nodes.delete(node);v.nodes.add(node)
  v.next=Math.max(v.next,ac.currentTime+.025);node.start(v.next);v.next+=buffer.duration
 }
 async function events(v,job,onEvent){
  const res=await fetch('/api/voice/turn',{method:'POST',headers:{'X-LocalAI':'1','Content-Type':'application/json'},body:JSON.stringify({id:v.id,...job}),signal:v.abort.signal})
  if(!res.ok)throw Error((await res.json()).error)
  const reader=res.body.getReader(),dec=new TextDecoder();let tail='',terminal=false
  for(;;){
   const {value,done}=await reader.read();check(v);if(done)break
   tail+=dec.decode(value,{stream:true});const list=tail.split('\n\n');tail=list.pop()
   for(const line of list){
    if(!line.startsWith('data: '))continue
    const d=JSON.parse(line.slice(6))
    if(d.type==='error')throw Error(d.error)
    if(['transcript','complete','empty'].includes(d.type))terminal=true
    if(d.type==='usage')v.rss[job.mode]=Math.ceil(d.rss)
    onEvent(d)
   }
  }
  if(!terminal)throw Error('Локальный процесс прерван')
 }
  async function start(mode,test=null,dictation=null){
  if(current||busySave||recordingPreset)return
  preview?.pause()
  const v=current={offline:[],mode,id:uuid(),abort:new AbortController(),nodes:new Set(),count:0,samples:0,next:0,pending:Promise.resolve(),queue:0,rss:{},test:!!test,dictation}
  let again=false,report={}
  try{
   if(!test){
    if(access!=='yes')throw Error('Сначала разрешите микрофон')
    if(!dictation){ac=ac||new AudioContext();await ac.resume();check(v);if(ac.state!=='running')throw Error('Не удалось включить аудио')}
   }
   state('Подготавливаю распознавание…')
   let text='',endTime
   await events(v,{mode},d=>{
    if(d.type==='ready'){
     v.recording=true;state(mode==='dictate'?'Запись…':mode==='ptt'?'Запись • отпустите для отправки':'Слушаю…')
     if(test){
      const src=bytes(test),samples=new Uint8Array(src.length+32000);samples.set(src)
      ;(async()=>{for(let i=0;i<samples.length&&v===current&&!v.ended;i+=4096)await frame(v,{pcm:b64(samples.subarray(i,i+4096))})
       if(v===current&&!v.ended)finish()})()
     }else{
      mic('start',v)
      v.limit=setTimeout(()=>{if(current===v&&v.recording)finish()},(mode==='dictate'?40:mode==='ptt'?cfg.Maximum:12+cfg.Maximum)*1000+300)
      v.stall=setTimeout(()=>{if(v===current&&v.recording)stop('Микрофон не передаёт звук')},4500)
     }
    }
    if(d.type==='speech')state(mode==='dictate'?'Записываю…':mode==='ptt'?'Записываю • отпустите для отправки':'Слышу вас…')
    if(d.type==='endpoint'){
     v.ended=true;closeMic(v);endTime=performance.now();report.endpoint=d.reason;if(d.reason==='limit')live=false;state(d.reason==='limit'?'Предел записи · распознаю…':'Распознаю…')
    }
    if(d.type==='transcript'){text=d.text;report.stt_ms=d.stt_ms;report.text=d.text}
   })
   check(v)
   if(!text){state('Речь не обнаружена. Попробуйте ещё раз.');if(dictation)toast('Речь не обнаружена. Попробуйте ещё раз.');return}
   if(dictation){appendDictation(dictation,text);toast('Речь распознана');return report}
   v.canInterrupt=true;state('Обдумываю ответ…')
   const reply=await send(text,v.abort,update)
   check(v)
   if(!reply?.content||!reply.metrics?.type)throw Error('Нет ответа модели. Проверьте лимиты и выбор модели.')
   report.answer=reply.content;report.ttft_ms=reply.metrics.ttft_ms;report.chat_rss=reply.metrics.peak_rss_mib
   v.id=uuid();state('Синтезирую речь…')
   const started=performance.now()
   await events(v,{mode:'speak',text:reply.content},d=>{if(d.type==='audio')output(v,d);if(d.type==='complete')report.mlx_peak_mib=d.mlx_peak_mib})
   if(!v.count)throw Error('Нет звука')
   if(test)report.offlineSamples=await verifyOutput(v)
   report={...report,text,answer:reply.content,rss:v.rss,packets:v.count,samples:v.samples,tts_first_ms:Math.round(v.first-started),endpoint_to_pcm_ms:Math.round(v.first-endTime)}
   while(v.nodes.size){await new Promise(r=>setTimeout(r,60));check(v)}
   again=live&&!test;state(again?'Пауза перед записью…':'Ответ готов · '+v.count+' аудиопакетов')
  }catch(e){if(v===current){report.error=e.message;stop(e.message);toast(e.message)}}
  finally{
   if(current===v){
    closeMic(v)
    if(again){await new Promise(r=>setTimeout(r,500))}
    if(current===v){
     current=null;update()
     if(again)start('auto');else {live=false;if(ac){ac.close().catch(()=>{});ac=null}}
    }
   }
   refresh()
  }
  return report
 }
 async function persist(action){
  if(current||busySave||recordingPreset)return
  busySave=true;preview?.pause();update()
  try{
   cfg=action instanceof FormData?await api('/api/voice/presets',{method:'POST',body:action}):await post('presets',action)
   if(action instanceof FormData)voiceEdit=cfg.Voice
   if(action.Action==='prompt'&&!action.ID)promptEdit=cfg.Prompts.at(-1).ID
   toast('Сохранено на этом Mac')
   return true
  }catch(e){toast(e.message);return false}
  finally{busySave=false;update()}
 }
 function settings(){
  const data={...cfg}
  for(const el of document.querySelectorAll('[data-pref]'))data[el.dataset.pref]=el.type==='range'?+el.value:el.value
  if($('#voiceModel')?.value)data.Model=$('#voiceModel').value
  if($('#voiceLoop'))data.SingleTurn=!$('#voiceLoop').checked
  return persist({Action:'settings',Settings:data})
 }
 function edit(kind){
  const isVoice=kind==='voice',items=isVoice?cfg.Voices:cfg.Prompts
  const box=$('#presetEditor'),pick=$('#presetPick')
  box.hidden=false
  $('#editorName').textContent=isVoice?'Голоса из WAV':'Системные инструкции'
  pick.innerHTML=options(items,isVoice?voiceEdit:promptEdit,'＋ Создать новый')
  $('#wavFields').hidden=!isVoice
  $('#presetText').placeholder=isVoice?'Дословная расшифровка WAV для продолжения (необязательно)':'Как должна отвечать модель?'
  const fill=()=>{
   cancelPreset();clearRecorded();
   const p=selected(items,pick.value)
   $('#presetName').value=p?.Name||'';$('#presetText').value=p?.Text||''
   $('#wavFile').value='';$('#agree').checked=false;$('#removePreset').hidden=!p;$('#preview').hidden=!p||!isVoice
   if(isVoice)voiceEdit=pick.value;else promptEdit=pick.value
   preview?.pause()
  }
  pick.onchange=fill;fill()
  $('#recordPreset').onclick=startPreset;$('#finishPreset').onclick=finishPreset;
  $('#previewRecorded').onclick=()=>{if(recordedURL){preview?.pause();preview=new Audio(recordedURL);preview.play().catch(e=>toast(e.message))}}
  $('#wavFile').onchange=()=>{clearRecorded();$('#presetRecordStatus').textContent=$('#wavFile').files[0]?.name||'Запишите голос или выберите WAV.'}
  $('#preview').onclick=()=>{if(preview&&!preview.paused){preview.pause();return}preview=new Audio('/api/voice/presets?preview='+encodeURIComponent(pick.value));preview.play().catch(e=>toast(e.message))}
  $('#savePreset').onclick=async()=>{
   let item={Action:'prompt',ID:pick.value,Name:$('#presetName').value,Text:$('#presetText').value}
   if(isVoice){
    const f=new FormData();f.append('id',item.ID);f.append('name',item.Name);f.append('text',item.Text)
    const file=recordedFile||$('#wavFile').files[0]
    if(file){f.append('reference',file);f.append('consent',$('#agree').checked?'yes':'no')}
    item=f
   }
   if(await persist(item)){render();edit(kind)}
  }
  $('#removePreset').onclick=async()=>{
   if(!pick.value||!confirm('Удалить пресет из Studio? Исходный файл останется на месте.'))return
   if(await persist({Action:isVoice?'removeVoice':'removePrompt',ID:pick.value})){voiceEdit=promptEdit='';render();edit(kind)}
  }
  box.scrollIntoView({block:'nearest'})
 }
 function render(){
  const el=$('#content')
  if(recordingPreset&&el.querySelector('#presetEditor')){update();return}
  if(!cfg){el.textContent='Загружаю настройки…';api('/api/voice/presets').then(p=>{cfg=p;if(el.textContent==='Загружаю настройки…')render()}).catch(e=>toast(e.message));return}
  el.innerHTML=window.voiceMarkup;$('#voiceAdvanced').open=!!window.studioDisclosure('voice-advanced')
  $('#voiceLoop').checked=!cfg.SingleTurn
  $('#voiceLoop').onchange=async()=>{if(!await settings())render()}
  $('#voiceModel').innerHTML=models()
  $('#voiceModel').onchange=async e=>{selectModel(e.target.value);if(!await settings())render()}
  $('#voicePick').innerHTML=options([{ID:'silero',Name:'Евгений · Silero RU'},...cfg.Voices],cfg.Voice,'Авто · Silero RU / VoxCPM2')
  for(const id of ['VoicePrompt','ChatPrompt'])$('[data-pref="'+id+'"]').innerHTML=options(cfg.Prompts,cfg[id],'Без инструкции')
  for(const node of document.querySelectorAll('[data-pref]')){
   if(node.dataset.pref!=='Device')node.value=cfg[node.dataset.pref]
   if(node.type==='range'){
    node.oninput=()=>node.nextElementSibling.textContent=(node.dataset.pref==='Threshold'?Math.round(node.value*100)+'%':node.value+(node.dataset.pref==='Silence'?' мс':' с'))
    node.oninput()
   }
   node.onchange=async()=>{if(!await settings())render()}
  }
  $('#grant').onclick=()=>mic('permission');$('#grantQuick').onclick=()=>mic('permission')
  $('#voiceStart').onclick=()=>{live=$('#voiceLoop').checked;start('auto')}
  const ptt=$('#voicePTT')
  const release=()=>{if(!current||current.mode!=='ptt')return;if(current.recording)finish();else if(!current.ended)stop('Удерживайте до начала записи')}
  function hold(){if(!current){start('ptt');if(current)current.mode='ptt'}}
  ptt.onpointerdown=e=>{if(e.button!==0)return;e.preventDefault();ptt.setPointerCapture(e.pointerId);hold()}
  ptt.onpointerup=release;ptt.onlostpointercapture=release;ptt.onpointercancel=()=>{if(current?.mode==='ptt')stop()}
  ptt.onkeydown=e=>{if(e.code==='Space'&&!e.repeat){e.preventDefault();hold()}}
  ptt.onkeyup=e=>{if(e.code==='Space')release()};ptt.onblur=release
  $('#voiceFinish').onclick=finish;$('#voiceStop').onclick=()=>stop()
  $('#voiceInterrupt').onclick=()=>{stop();live=$('#voiceLoop').checked;start('auto')}
  $('#showVoices').onclick=()=>{voiceEdit=selected(cfg.Voices,cfg.Voice)?.ID||'';edit('voice')}
  $('#showPrompts').onclick=()=>{promptEdit=cfg.VoicePrompt;edit('prompt')}
  $('#backChat').onclick=goChat
  $('#closeEditor').onclick=()=>{cancelPreset();clearRecorded();preview?.pause();$('#presetEditor').hidden=true}
  permission();mic('status')
 }
 return {render,microphone,update,syncDictation,toggleDictation,dictating:()=>!!pendingDictation||!!current?.dictation,active:()=>!!pendingDictation||!!current||!!recordingPreset,leave:()=>{clearPendingDictation();cancelPreset();clearRecorded();preview?.pause();stop()},async init(){
  if(!cfg)cfg=await api('/api/voice/presets')
  return cfg
 },async setModel(id){
  if(!id)return
  if(!cfg)cfg=await api('/api/voice/presets').catch(()=>null)
  if(!cfg||cfg.Model===id)return
  cfg.Model=id
  post('presets',{Action:'settings',Settings:cfg}).then(p=>{cfg=p}).catch(()=>{})
 },async test(pcm){
  if(!cfg)cfg=await api('/api/voice/presets')
  return start('auto',pcm)
 }}
}
