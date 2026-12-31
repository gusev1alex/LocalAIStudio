'use strict';
window.createAgent = ({$,$$,esc,api,toast,models,chosenModel,selectModel,goModels,openOnboarding}) => {
 let run=null,runs=[],defaultWS='',comp=null,windows=[],busy=false,ctrl=null,knowledge=[],knowledgeProvider='';
 let formState={goal:'',workspace:'',dryRun:false,maxIter:20,timeoutSec:300,perms:{workspace_write:false,safe_exec:false,network_official:false,external_install:false,computer_use:false,web_read:false,web_memory:false}};

 const safeSourceURL=v=>{try{const u=new URL(v);return u.protocol==='https:'&&!u.username&&!u.password?u.href:''}catch{return ''}};
 const sourceLink=(url,title)=>{const href=safeSourceURL(url);return href?`<a href="${esc(href)}" target="_blank" rel="noopener noreferrer" style="color:#bfa5ff">${esc(title||url)}</a>`:esc(title||url)};
 const runSources=()=>{const out=[],ids=new Set();for(const st of run?.steps||[]){if(!['web_search','web_fetch','knowledge_search'].includes(st.tool)||st.exit_code!==0)continue;try{for(const r of JSON.parse(st.output).sources||[]){if(r.url&&!ids.has(r.url)){out.push(r);ids.add(r.url)}}}catch{}}return out};
 const statusLabel=s=>({running:'Выполняется',awaiting_approval:'Ожидает разрешения',paused:'На паузе',completed:'Выполнено',stopped:'Остановлено',failed:'Ошибка'}[s]||s||'Готов');
 const statusClass=s=>s==='completed'?'ok':s==='awaiting_approval'||s==='paused'?'wait':s==='failed'?'err':'';
 const stepIcon=s=>({done:'✓',in_progress:'◉',failed:'✕'}[s]||'○');

 async function loadMeta(){
  try{
   const [r,c,k]=await Promise.all([api('/api/agent/runs'),api('/api/computer/state'),api('/api/knowledge')]);knowledge=k.items||[];knowledgeProvider=k.provider||'';
   runs=r.runs||[];defaultWS=r.default_workspace||'';comp=c;
   if(!formState.workspace)formState.workspace=defaultWS;
  }catch(e){toast(e.message)}
 }

 async function streamEndpoint(path,payload){
  busy=true;ctrl=new AbortController();renderView();
  try{
   const res=await fetch(path,{method:'POST',headers:{'X-LocalAI':'1','Content-Type':'application/json'},body:JSON.stringify(payload),signal:ctrl.signal});
   if(!res.ok){const j=await res.json().catch(()=>({}));throw Error(j.error||'Ошибка запуска агента')}
   const reader=res.body.getReader(),dec=new TextDecoder();
   let tail='';
   for(;;){
    const {value,done}=await reader.read();
    if(done)break;
    tail+=dec.decode(value,{stream:true});
    const parts=tail.split('\n\n');tail=parts.pop();
    for(const line of parts){
     if(!line.startsWith('data: '))continue;
     const ev=JSON.parse(line.slice(6));
     if(ev.run){run=ev.run;renderView()}
    }
   }
  }catch(e){
   if(e.name!=='AbortError')toast(e.message);
  }finally{
   busy=false;ctrl=null;
   await loadMeta();
   if(run?.id){try{run=await api('/api/agent/runs?id='+encodeURIComponent(run.id))}catch{}}
   renderView();
   if(run)requestAnimationFrame(()=>$(run.pending_approval?'#approvalBox':'#agentResult')?.scrollIntoView({block:'center'}));
  }
 }

 function syncForm(){
  if($('#agentGoal'))formState.goal=$('#agentGoal').value;
  if($('#agentWS'))formState.workspace=$('#agentWS').value.trim()||defaultWS;
  if($('#agentDry'))formState.dryRun=$('#agentDry').checked;
  if($('#agentIter'))formState.maxIter=Number($('#agentIter').value)||20;
  if($('#agentTimeout'))formState.timeoutSec=Number($('#agentTimeout').value)||300;
  for(const el of $$('[data-perm]'))formState.perms[el.dataset.perm]=el.checked;
 }

 function renderView(){
  const root=$('#content');
  if(!root||root.dataset.view!=='agent')return;
  const activeFocus=document.activeElement?.id;
  const chatModels=models().filter(m=>m.kind==='chat');
  const picked=chatModels.find(m=>m.id===chosenModel())||chatModels[0];
  const smallWarn=picked?.agent_note||'';
  const permInfo=comp?.permissions||{};

  root.innerHTML=`<section class="apage">
  <div class="ahead">
   <div><div class="eyebrow">ЛОКАЛЬНАЯ АВТОНОМНАЯ СТУДИЯ</div><h1>Агент<span class="muted">.</span></h1>
   <p>Укажите задачу и рабочую папку. Агент проверяет результат и записывает выполненные действия.</p></div>
   <button type="button" class="subtle" id="agentOnboard">⚙ Мастер среды и разрешений</button>
  </div>
  ${smallWarn?`<div class="awarn"><span><b>Модель (${esc(picked.name)}):</b> ${esc(smallWarn)}</span><button type="button" class="achip" id="goAgentModels">Каталог моделей ↗</button></div>`:''}
  <div class="acard">
   <div class="agent-dictation-wrap"><textarea id="agentGoal" class="agoal" aria-label="Задача агента" placeholder="Что нужно сделать?" ${busy?'disabled':''}>${esc(formState.goal)}</textarea><div class="agent-dictation-actions"><span id="dictateAgentStatus" class="dictate-status" role="status" aria-live="polite"></span><button type="button" class="dictate-btn" id="dictateAgent" aria-label="Диктовать через Whisper" ${busy?'disabled':''}></button></div></div>
   <div class="agrid essential-agent">
    <label>Модель агента<select id="agentModel" ${busy?'disabled':''}>${chatModels.map(m=>`<option value="${esc(m.id)}" ${m.id===picked?.id?'selected':''} ${!['ready','running'].includes(m.status)?'disabled':''}>${esc(m.name)}${!['ready','running'].includes(m.status)?' · не загружена':''}</option>`).join('')}</select></label>
   </div><details class="disclosure" data-disclosure="agent-advanced" ${window.studioDisclosure('agent-advanced')}><summary>Параметры выполнения</summary><div class="agrid">
    <label>Лимит шагов<input id="agentIter" type="number" min="1" max="60" value="${formState.maxIter}" ${busy?'disabled':''}></label>
    <label>Таймаут, с<input id="agentTimeout" type="number" min="30" max="900" step="30" value="${formState.timeoutSec}" ${busy?'disabled':''}></label>

   </div>
   </details><label style="display:block;margin-top:10px;font-size:11px;color:#c2b8d1">Рабочая папка · укажите полный путь к существующему проекту</label>
   <div class="aws-row">
    <input id="agentWS" placeholder="Песочница Studio · отдельная папка по умолчанию" value="${formState.workspace===defaultWS?'':esc(formState.workspace)}" aria-label="Путь workspace" ${busy?'disabled':''}>
    <button type="button" class="achip" id="resetWS" ${busy?'disabled':''}>Песочница Studio</button>
   </div>
   <div class="ascopes">
    <label class="adry"><input id="agentDry" type="checkbox" ${formState.dryRun?'checked':''} ${busy?'disabled':''}> Dry-run (без внешних путей)</label>
    <label class="chk"><input type="checkbox" data-perm="workspace_write" ${formState.perms.workspace_write?'checked':''} ${busy?'disabled':''}> Создавать новые файлы без запроса</label>
    <label class="chk"><input type="checkbox" data-perm="web_read" ${formState.perms.web_read?'checked':''} ${busy?'disabled':''}> Интернет · запрос разрешения на каждый поиск/URL</label>
    <label class="chk"><input type="checkbox" data-perm="web_memory" ${formState.perms.web_memory?'checked':''} ${busy?'disabled':''}> База знаний · локальный поиск и сохранение источников по разрешению</label>
   </div><div style="font-size:11px;color:#a79eb8;margin:6px 0">${esc(knowledgeProvider||'Wikipedia · только энциклопедический поиск')}. Полный веб-поиск: BRAVE_SEARCH_API_KEY или разрешённый HTTPS LOCALAI_SEARXNG_URL. Модель не отправляет файлы; запрос/URL виден перед одобрением.</div>
   <details class="disclosure" data-disclosure="computer-use" ${window.studioDisclosure('computer-use')}><summary>Computer Use${comp?.window_id?' · окно выбрано':' · отключено'}</summary><div class="acomp">
    <div class="acomp-row">
     <strong style="font-size:12px">Computer Use · изоляция одного окна (opt-in)</strong>
     <div style="display:flex;gap:6px;flex-wrap:wrap">
      <span class="abadge ${(permInfo.platform==='windows'||permInfo.screen_recording)?'ok':'wait'}">${permInfo.platform==='windows'?'Windows · UIA':'macOS · экран:'} ${(permInfo.platform==='windows'||permInfo.screen_recording)?'доступна':'проверьте доступ'}</span>
      <span class="abadge ${permInfo.accessibility?'ok':'wait'}">Accessibility / UIA: ${permInfo.accessibility?'доступен':'проверьте доступ'}</span>
     </div>
    </div>
    <div class="aws-row">
     <select id="compWindow" aria-label="Целевое окно Computer Use" ${busy?'disabled':''}>
      <option value="0">Окно не выбрано (автоподключение отключено, включён фильтр заголовков)</option>
      ${windows.map(w=>`<option value="${w.id}" ${comp?.window_id===w.id?'selected':''}>#${w.id} · ${esc(w.owner)} — ${esc(w.title)} (${w.bounds[2]}×${w.bounds[3]})</option>`).join('')}
      ${comp?.window_id&&!windows.some(w=>w.id===comp.window_id)?`<option value="${comp.window_id}" selected>#${comp.window_id} · ${esc(comp.window_owner)} — ${esc(comp.window_title)}</option>`:''}
     </select>
     <button type="button" class="achip" id="refreshWins" ${busy?'disabled':''}>Список окон</button>
    </div>
   </div>
   </details><div class="abar">
    <span style="font-size:11px;color:#9d94ad">Действия с файлами и окном проверяются по разрешениям. Go, Python и Node: изолированные проверки на macOS; Windows пока без запуска проектных тестов. Секреты храните вне выбранной папки.</span>
    <div style="display:flex;gap:8px">
     ${busy?`<button type="button" class="achip" id="pauseAgent">Пауза</button><button type="button" class="achip" id="stopAgent" style="color:#ffb8c9;border-color:#8a4b5d">■ Остановить</button>`:''}
     <button type="button" class="primary" id="startAgent" ${busy||!picked||!['ready','running'].includes(picked.status)?'disabled':''}>✦ Запустить агента</button>
    </div>
   </div>
  </div>

  ${run?.pending_approval?`<div class="aapproval" id="approvalBox">
   <div class="acomp-row"><h3>Требуется ваше разрешение · ${esc(run.pending_approval.tool)}</h3><span class="abadge wait">Риск: ${esc(run.pending_approval.risk)} · ${esc(run.pending_approval.scope)}</span></div>
   <p style="margin:4px 0;font-size:12.5px;color:#e7dcf7">${esc(run.pending_approval.summary)}</p>
   ${run.pending_approval.preview?`<pre>${esc(run.pending_approval.preview)}</pre>`:''}
   <pre>${esc(JSON.stringify(run.pending_approval.args,null,2))}</pre>
   <div style="display:flex;gap:8px;flex-wrap:wrap">
    <button type="button" class="primary" id="approveOnce" ${busy?'disabled':''}>Разрешить этот шаг</button>
    <button type="button" class="achip" id="approveScope" ${run.pending_approval.scope==="workspace_write"?"":"hidden"} ${busy?'disabled':''}>Разрешить создание новых файлов</button>
    <button type="button" class="achip" id="denyStep" style="color:#ffb8c9" ${busy?'disabled':''}>Отклонить</button>
   </div>
  </div>`:''}

  ${run?`<div id="agentResult" class="acard">
   <div class="acomp-row" style="margin-bottom:10px">
    <div><strong style="font-size:14px">${esc(run.title)}</strong>
    <div style="font-size:11px;color:#a79eb8;margin-top:3px">Модель: ${esc(run.model)} · Шаг ${run.iteration} / ${run.max_iterations} · ${run.dry_run?'Dry-run':'Реальный режим'} · <code>${run.workspace?.replace(/^\/private\/var\//,'/var/')===defaultWS.replace(/^\/private\/var\//,'/var/')?'Песочница Studio':esc(run.workspace)}</code></div></div>
    <div style="display:flex;gap:8px;align-items:center">
     <span class="abadge ${statusClass(run.status)}">${statusLabel(run.status)}</span>
     ${!busy&&['paused','stopped','failed'].includes(run.status)&&!run.pending_approval?`<button type="button" class="achip" id="resumeAgent">▶ Продолжить</button><input id="agentNote" placeholder="Уточнение задачи">`:''}
    </div>
   </div>
   ${runSources().length?`<details class="disclosure"><summary>Источники (${runSources().length})</summary>${runSources().map(src=>`<div style="font-size:12px;padding:4px 0">${sourceLink(src.url,src.title)} · ${esc(src.retrieved_at||'')}</div>`).join('')}</details>`:''}
   ${run.summary?`<div class="notice" style="margin:0 0 11px"><strong>Итог</strong> ${esc(run.summary)}</div>`:''}
   ${run.error?`<div class="notice" style="margin:0 0 11px;border:1px solid #7d4557;color:#ffd0dc"><strong>Статус:</strong> ${esc(run.error)}</div>`:''}
   <div class="alayout">
    <div>
     <h3>План задачи</h3>
     ${run.plan?.length?`<ul class="aplan">${run.plan.map(p=>`<li class="${esc(p.status)}"><i>${stepIcon(p.status)}</i><span>${esc(p.title)}</span></li>`).join('')}</ul>`:'<p style="font-size:12px;color:#9b92ab">Для коротких задач модель может сразу перейти к действиям.</p>'}
    </div>
    <div>
     <h3>Журнал действий (${run.steps?.length||0})</h3>
     <div class="asteps">${(run.steps||[]).map(st=>`<div class="astep">
      <div class="astep-head"><strong>#${st.index} · ${esc(({write_file:"Запись файла",read_file:"Чтение файла",finish_task:"Завершение",update_plan:"План",patch_file:"Правка",diff_file:"Сравнение",run_command:"Команда",project_check:"Проверка проекта",git_inspect:"Git · просмотр",search_files:"Поиск"})[st.tool]||st.tool)}</strong>
      <span style="font-size:10.5px;color:#b8aecb">${st.approved==='user'?'✓ Одобрено вами':st.approved==='denied'?'✕ Отклонено':'Авто'} · код ${st.exit_code} · ${st.duration_ms} мс</span></div>
      ${st.thought?`<div class="astep-thought">${esc(st.thought)}</div>`:''}
      ${st.error?`<div style="color:#ffafc2;margin-top:4px">${esc(st.error)}</div>`:''}
      <details><summary>Параметры и результат</summary><pre>ARGS: ${esc(JSON.stringify(st.args,null,2))}\n\nOUT: ${esc(st.output||'—')}</pre></details>
     </div>`).join('')||'<p style="font-size:12px;color:#9b92ab">Шаги появятся по мере выполнения.</p>'}</div>
    </div>
   </div>
  </div>`:''}

  <div class="acard"><details class="disclosure" data-disclosure="knowledge" ${window.studioDisclosure('knowledge')}><summary>База знаний · ${knowledge.length} источников</summary><p style="font-size:12px;color:#a79eb8">Локальная память источников (RAG), не обучение и не изменение весов. Содержимое непроверенное; дата показывает момент получения. Удаление здесь не стирает журналы предыдущих задач.</p><div class="aws-row"><input id="knowledgeQuery" placeholder="Поиск в базе знаний" aria-label="Поиск в базе знаний"><button type="button" class="achip" id="knowledgeRefresh">Найти</button></div>${knowledge.map(item=>`<details style="padding:7px 0"><summary>${esc(item.title)} · ${esc(item.retrieved_at)}</summary><div style="font-size:12px">${sourceLink(item.url,item.url)}<p>${esc(item.excerpt)}</p><button type="button" class="achip" data-knowledge-delete="${esc(item.id)}" ${busy?'disabled':''}>Удалить из базы знаний</button></div></details>`).join('')||'<p class="muted">Нет сохранённых источников.</p>'}</details></div>
  ${runs.length?`<div class="acard"><h3>История задач агента (сохраняется на диске)</h3>
   <div class="aruns">${runs.map(item=>`<button type="button" class="arun-btn ${run?.id===item.id?'current':''}" data-run="${esc(item.id)}" ${busy?'disabled':''}>${esc(item.title)} · ${statusLabel(item.status)}</button>`).join('')}</div>
  </div>`:''}
  </section>`;

  $('#agentOnboard').onclick=openOnboarding;
  $('#knowledgeRefresh').onclick=async()=>{try{const q=$('#knowledgeQuery').value;const k=await api('/api/knowledge?q='+encodeURIComponent(q));knowledge=k.items||[];knowledgeProvider=k.provider||'';renderView()}catch(e){toast(e.message)}};
  $$('[data-knowledge-delete]').forEach(b=>b.onclick=async()=>{if(!confirm('Удалить источник из локальной базы знаний?'))return;try{await api('/api/knowledge',{method:'POST',body:JSON.stringify({id:b.dataset.knowledgeDelete})});const k=await api('/api/knowledge');knowledge=k.items||[];renderView()}catch(e){toast(e.message)}});
  if($('#goAgentModels'))$('#goAgentModels').onclick=goModels;
  $('#agentGoal').oninput=syncForm;$('#dictateAgent').onclick=()=>window.studio?.toggleDictation('agentGoal');window.studio?.syncDictation();
  $('#agentWS').oninput=syncForm;
  $('#agentIter').onchange=syncForm;
  $('#agentTimeout').onchange=syncForm;
  $('#agentDry').onchange=syncForm;
  $$('[data-perm]').forEach(el=>el.onchange=syncForm);
  $('#agentModel').onchange=e=>{selectModel(e.target.value);renderView()};
  $('#resetWS').onclick=()=>{formState.workspace=defaultWS;renderView()};

  $('#refreshWins').onclick=async()=>{
   if(!confirm('Показать локальный список окон для выбора? Модель не получит этот список.'))return;try{const j=await api('/api/computer/windows?consent=once');windows=j.windows||[];renderView()}catch(e){toast(e.message)}
  };
  $('#compWindow').onchange=async e=>{
   const wid=Number(e.target.value)||0;
   try{comp=await api('/api/computer/state',{method:'POST',body:JSON.stringify({opt_in:wid>0,window_id:wid})});formState.perms.computer_use=wid>0;renderView()}catch(e){toast(e.message);renderView()}
  };

  $('#startAgent').onclick=()=>{
   if(window.studio?.dictating())return toast('Сначала завершите голосовой ввод');
   syncForm();
   if(!formState.goal.trim())return toast('Опишите задачу для агента');
   if(!confirm('Разрешить агенту чтение и поиск в папке?\n'+formState.workspace+(formState.perms.workspace_write?'\nТакже разрешено создание новых файлов.':'')))return;
   streamEndpoint('/api/agent/start',{allow_root:true,
    goal:formState.goal,
    model:$('#agentModel').value,
    workspace:formState.workspace,
    dry_run:formState.dryRun,
    max_iterations:formState.maxIter,
    timeout_sec:formState.timeoutSec,
    permissions:formState.perms
   });
  };
  if($('#pauseAgent'))$('#pauseAgent').onclick=()=>api('/api/agent/stop?pause=1',{method:'POST'}).then(()=>toast('Пауза после текущего шага'));
  if($('#stopAgent'))$('#stopAgent').onclick=async()=>{ctrl?.abort();await api('/api/agent/stop',{method:'POST'}).catch(()=>{})};
  if($('#approveOnce'))$('#approveOnce').onclick=()=>streamEndpoint('/api/agent/approve',{run_id:run.id,approval_id:run.pending_approval.id,decision:'once'});
  if($('#approveScope'))$('#approveScope').onclick=()=>streamEndpoint('/api/agent/approve',{run_id:run.id,approval_id:run.pending_approval.id,decision:'scope'});
  if($('#denyStep'))$('#denyStep').onclick=()=>streamEndpoint('/api/agent/approve',{run_id:run.id,approval_id:run.pending_approval.id,decision:'deny'});
  if($('#resumeAgent'))$('#resumeAgent').onclick=()=>streamEndpoint('/api/agent/resume',{run_id:run.id,more_iterations:20,note:$('#agentNote')?.value||''});
  $$('[data-run]').forEach(b=>b.onclick=async()=>{
   try{run=await api('/api/agent/runs?id='+encodeURIComponent(b.dataset.run));renderView()}catch(e){toast(e.message)}
  });
  if(activeFocus&&$('#'+activeFocus))$('#'+activeFocus).focus();
 }

 async function render(){
  const root=$('#content');
  root.dataset.view='agent';
  if(!comp)await loadMeta();
  renderView();
 }

 return {
  render,
  active:()=>busy,
  leave:()=>{if(busy){ctrl?.abort();api('/api/agent/stop',{method:'POST'}).catch(()=>{})}},
  currentRun:()=>run,
  async runSmoke(goal,opts={}){
   await loadMeta();
   formState.goal=goal;
   formState.workspace=opts.workspace||defaultWS;
   formState.dryRun=!!opts.dryRun;
   formState.perms={workspace_write:false,safe_exec:false,network_official:false,external_install:false,computer_use:false,web_read:false,web_memory:false,...(opts.perms||{})};
   await streamEndpoint('/api/agent/start',{allow_root:true,
    goal:formState.goal,model:opts.model||chosenModel(),workspace:formState.workspace,
    dry_run:formState.dryRun,max_iterations:opts.maxIter||10,timeout_sec:180,permissions:formState.perms
   });
   return run;
  },
  async approvePending(decision='once'){
   if(!run?.pending_approval)return run;
   await streamEndpoint('/api/agent/approve',{run_id:run.id,approval_id:run.pending_approval.id,decision});
   return run;
  }
 };
};