// Conversation uses the same composer / SQLite transaction as the text screen.
window.createVoice = ({$,esc,api,toast,models,selectModel,conversation,send,refresh,goChat})=>{
 let cfg,access='',devices=[],current=null,ac=null,live=false,preview=null,voiceEdit='',promptEdit='',status='Готов к разговору',busySave=false
 const post=(path,obj,signal)=>api('/api/voice/'+path,{method:'POST',body:JSON.stringify(obj),signal})
 const mic=(action,v)=>window.webkit?.messageHandlers.mic.postMessage({action,id:v?.id||'',device:cfg?.Device||''})
 const b64=bytes=>{let s='';for(let i=0;i<bytes.length;i+=8192)s+=String.fromCharCode(...bytes.subarray(i,i+8192));return btoa(s)}
 const bytes=s=>Uint8Array.from(atob(s),x=>x.charCodeAt(0))
 const uuid=()=>crypto.randomUUID?.()||Date.now().toString()+Math.random().toString(36)
 const options=(list,id,empty)=>'<option value="">'+esc(empty)+'</option>'+list.map(x=>'<option value="'+esc(x.ID)+'" '+(id===x.ID?'selected':'')+'>'+esc(x.Name)+'</option>').join('')
 const selected=(list,id)=>list.find(x=>x.ID===id)
 const check=v=>{if(v!==current||v.abort.signal.aborted)throw new DOMException('Остановлено','AbortError')}
 function update(){
  if(!$('#voiceStatus'))return
  $('#voiceStatus').textContent=status
  $('#voiceBox').classList.toggle('active',!!current)
  $('#voiceStop').hidden=!current
  $('#backChat').disabled=!!current
  $('#voiceFinish').hidden=!current?.recording
  $('#voiceStart').hidden=!!current
  $('#voicePTT').hidden=!!current&&!(current.mode==='ptt'&&!current.ended)
  $('#voiceStart').disabled=$('#voicePTT').disabled=access!=='yes'||busySave
  $('#voiceInterrupt').hidden=!current||current.recording||!current.canInterrupt||access!=='yes'
  $('#voicePanel').disabled=!!current||busySave
  $('#voiceLog').innerHTML=conversation()
  $('#voiceLog').scrollTop=$('#voiceLog').scrollHeight
 }
 function state(s){status=s;update()}
 function permission(){
  if(!$('#grant'))return
  $('#grant').textContent=access==='yes'?'Обновить входы':access==='denied'?'Проверить доступ':access==='test'?'Демо без микрофона':'Разрешить микрофон'
  $('#grant').disabled=access==='test'
  if(access==='denied')state('macOS → Конфиденциальность и безопасность → Микрофон')
  const list=devices.map(x=>({ID:x.id,Name:x.name}))
  if(cfg.Device&&!selected(list,cfg.Device))list.push({ID:cfg.Device,Name:'Вход недоступен'})
  $('#voiceDevice').innerHTML=options(list,cfg.Device,'Системный вход')
  update()
 }
 function microphone(e){
  if(e.access){access=e.access;devices=e.devices;permission();return}
  const v=current
  if(!v||e.id!==v.id||!v.recording)return
  if(e.error)return stop(e.error)
  if(e.pcm){
   clearTimeout(v.stall);v.stall=setTimeout(()=>{if(v===current&&v.recording)stop('Нет сигнала устройства')},3000)
   const a=new Int16Array(bytes(e.pcm).buffer)
   let level=0;for(const n of a)level+=n*n
   $('#voiceMeter').value=Math.min(1,Math.sqrt(level/a.length)/10000)
   frame(v,{pcm:e.pcm})
  }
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
  async function start(mode,test=null){
  if(current||busySave)return
  preview?.pause()
  const v=current={offline:[],mode,id:uuid(),abort:new AbortController(),nodes:new Set(),count:0,samples:0,next:0,pending:Promise.resolve(),queue:0,rss:{},test:!!test}
  let again=false,report={}
  try{
   if(!test){
    if(access!=='yes')throw Error('Сначала разрешите микрофон')
    ac=ac||new AudioContext();await ac.resume();check(v)
    if(ac.state!=='running')throw Error('Не удалось включить аудио')
   }
   state('Подготавливаю распознавание…')
   let text='',endTime
   await events(v,{mode},d=>{
    if(d.type==='ready'){
     v.recording=true;state(mode==='ptt'?'Запись • отпустите для отправки':'Слушаю…')
     if(test){
      const src=bytes(test),samples=new Uint8Array(src.length+32000);samples.set(src)
      ;(async()=>{for(let i=0;i<samples.length&&v===current&&!v.ended;i+=4096)await frame(v,{pcm:b64(samples.subarray(i,i+4096))})
       if(v===current&&!v.ended)finish()})()
     }else{
      mic('start',v)
      v.limit=setTimeout(()=>{if(current===v&&v.recording)finish()},(mode==='ptt'?cfg.Maximum:12+cfg.Maximum)*1000+300)
      v.stall=setTimeout(()=>{if(v===current&&v.recording)stop('Микрофон не передаёт звук')},4500)
     }
    }
    if(d.type==='speech')state(mode==='ptt'?'Записываю • отпустите для отправки':'Слышу вас…')
    if(d.type==='endpoint'){
     v.ended=true;closeMic(v);endTime=performance.now();report.endpoint=d.reason;if(d.reason==='limit')live=false;state(d.reason==='limit'?'Предел записи · распознаю…':'Распознаю…')
    }
    if(d.type==='transcript'){text=d.text;report.stt_ms=d.stt_ms;report.text=d.text}
   })
   check(v)
   if(!text){state('Речь не обнаружена. Попробуйте ещё раз.');return}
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
  if(current||busySave)return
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
   const p=selected(items,pick.value)
   $('#presetName').value=p?.Name||'';$('#presetText').value=p?.Text||''
   $('#wavFile').value='';$('#agree').checked=false;$('#removePreset').hidden=!p;$('#preview').hidden=!p||!isVoice
   if(isVoice)voiceEdit=pick.value;else promptEdit=pick.value
   preview?.pause()
  }
  pick.onchange=fill;fill()
  $('#preview').onclick=()=>{if(preview&&!preview.paused){preview.pause();return}preview=new Audio('/api/voice/presets?preview='+encodeURIComponent(pick.value));preview.play().catch(e=>toast(e.message))}
  $('#savePreset').onclick=async()=>{
   let item={Action:'prompt',ID:pick.value,Name:$('#presetName').value,Text:$('#presetText').value}
   if(isVoice){
    const f=new FormData();f.append('id',item.ID);f.append('name',item.Name);f.append('text',item.Text)
    const file=$('#wavFile').files[0]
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
  if(!cfg){el.textContent='Загружаю настройки…';api('/api/voice/presets').then(p=>{cfg=p;if(el.textContent==='Загружаю настройки…')render()}).catch(e=>toast(e.message));return}
  el.innerHTML=window.voiceMarkup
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
  $('#grant').onclick=()=>mic('permission')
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
  $('#closeEditor').onclick=()=>{preview?.pause();$('#presetEditor').hidden=true}
  permission();mic('status')
 }
 return {render,microphone,update,active:()=>!!current,leave:()=>{preview?.pause();stop()},async init(){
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
