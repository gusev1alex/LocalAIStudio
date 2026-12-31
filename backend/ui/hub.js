'use strict';
// Discovery is independent of the inference runtime. Never pass remote HTML to the DOM.
window.createModelHub = ({api,esc,gib,toast,limits,openLocal,onImported}) => {
 let query='',format='all',results=[],cursor='',repo=null,selected='',working=false,error='',attempted=false,request=0,show=60,root=null;
 const humanMiB=n=>Number.isFinite(Number(n))&&Number(n)>0?(Number(n)/1024).toFixed(2)+' ГиБ':'—';
 const current=()=>root?.isConnected&&root.dataset.view==='models';
 const gated=x=>x===true||x==='auto'||x==='manual';
 function repoId(v){
  const t=v.trim();
  try{const u=new URL(t);if(u.protocol==='https:'&&u.hostname==='huggingface.co'){const seg=u.pathname.split('/').filter(Boolean);if(seg.length>=2)return seg.slice(0,2).join('/');}}catch{}
  return t;
 }
 async function search(more=false){
  if(working)return;
  const number=++request;working=true;error='';repo=null;selected='';attempted=true;if(!more){results=[];cursor='';}
  render();
  try {
   const params=new URLSearchParams({q:repoId(query),format});if(more&&cursor)params.set('cursor',cursor);
   const r=await api('/api/hf/search?'+params);
   if(number!==request)return;
   const byID=new Map(results.map(x=>[x.id,x]));for(const m of (r.models||[]))if(m?.id)byID.set(m.id,m);
   results=[...byID.values()];cursor=r.next_cursor||'';
  }catch(e){if(number===request)error=e.message;}
  finally{if(number===request){working=false;render();}}
 }
 async function inspect(id){
  if(working||!id)return;
  const number=++request;working=true;error='';repo=null;selected='';show=60;render();
  try{const r=await api('/api/hf/repo?id='+encodeURIComponent(id));if(number!==request)return;repo=r;
   const compatible=(repo.files||[]).filter(f=>f.compatible);
   selected=(compatible.find(f=>f.quantization==='Q4_K_M')||compatible[0])?.name||'';
  }catch(e){if(number===request)error=e.message;}
  finally{if(number===request){working=false;render();}}
 }
 async function install(name=selected,archive=false){
  if(working||!repo)return;
  const f=(repo.files||[]).find(x=>x.name===name&&(archive?x.downloadable&&!x.compatible:x.compatible));if(!f)return;
  const budget=Number(limits().budget||0),disk=Number(limits().disk||0);
  const warning=f.estimated_mib>budget&&budget>0?'\nОценка RAM выше бюджета — перед запуском уменьшите контекст или выберите меньший формат.':'';
  if(disk>0&&f.size/2**30+3>disk){toast('На SSD недостаточно места, нужно оставить 3 ГиБ свободными.');return;}
  if(!confirm('Скачать '+repo.id+'\n'+f.name+'\n'+gib(f.size)+(archive?' · только сохранение файла, запуск не поддержан':' · RAM ≈ '+humanMiB(f.estimated_mib)+warning)+'\nВеса будут проверены по SHA-256.'))return;
  working=true;error='';render();
  try{
   const added=await api('/api/hf/import',{method:'POST',body:JSON.stringify({repo:repo.id,revision:repo.revision,file:f.name,archive})});
   if(!added?.id)throw Error('Не получен ID импортированной модели');
   if(!added.installed&&added.status!=='ready'&&added.status!=='running'&&added.status!=='stored')await api('/api/download',{method:'POST',body:JSON.stringify({id:added.id})});
   toast(archive?'Файл добавлен в раздел загрузок':'Формат добавлен в локальную библиотеку');root=null;onImported(added);
  }catch(e){error=e.message;toast(e.message)}
  finally{working=false;render()}
 }
 function render(target){
  if(target)root=target;if(!current())return;
  const focus=document.activeElement?.id,caret=focus==='hubQuery'?document.activeElement.selectionStart:null;
  const files=repo?.files||[],f=files.find(x=>x.name===selected),budget=Number(limits().budget||0);
  const supported=files.filter(x=>x.compatible),unsupported=files.filter(x=>!x.compatible);
  root.innerHTML=`<section class="page catalog hub-page">
  <div class="page-head"><div class="eyebrow">КАТАЛОГ МОДЕЛЕЙ</div><h1>Модели<span class="muted">.</span></h1><p>Просматривайте репозитории и выбирайте готовую точность весов.</p></div>
  <div class="filters hub-tabs" role="group" aria-label="Источник моделей"><button id="hubLocal" aria-pressed="false">Локальные</button><button aria-pressed="true" disabled>Hugging Face</button></div>
  <form id="hubSearch" class="hub-search"><label for="hubQuery" class="sr-only">Поиск Hugging Face</label><input id="hubQuery" value="${esc(query)}" placeholder="Например, Qwen, Gemma или author/model" maxlength="160" autocomplete="off" ${working?'disabled':''}>
  <select id="hubFormat" aria-label="Формат модели" ${working?'disabled':''}><option value="all" ${format==='all'?'selected':''}>Все модели</option><option value="gguf" ${format==='gguf'?'selected':''}>Только GGUF</option></select>
  <button class="primary" type="submit" ${working?'disabled':''}>Найти</button></form>
  <div class="hub-actions"><button class="subtle" id="hubOpenRepo" ${working||!query.includes('/')?'disabled':''}>Открыть репозиторий по ID</button><small>Публичные репозитории · запросы только по вашему действию</small></div>
  ${error?`<p class="notice warn" role="alert">${esc(error)}</p>`:''}
  ${working?`<p class="notice" role="status">Загружаем метаданные…</p>`:''}
  ${repo?`<article class="card hub-repo"><div class="row"><button id="hubBack" class="subtle">← К результатам</button><small>${esc(repo.pipeline_tag||'тип не указан')}</small></div><h2>${esc(repo.id)}</h2><p class="notice">Ревизия ${esc(repo.revision?.slice(0,12)||'—')}. ${esc(repo.reason||(gated(repo.gated)||repo.private?'Репозиторий требует авторизации, загрузка недоступна.':'Запуск зависит от архитектуры и установленного runtime; размер RAM — ориентир.'))}</p>
   ${supported.length?`<label class="hub-label" for="hubFile">Готовый формат / точность</label><select id="hubFile" ${working?'disabled':''}>${supported.map(x=>`<option value="${esc(x.name)}" ${x.name===selected?'selected':''}>${esc(x.quantization||'GGUF')} · ${gib(x.size)} · ${esc(x.name)}</option>`).join('')}</select>
    ${f?`<div class="hub-metrics"><span><small>Веса / SSD</small><strong>${gib(f.size)}</strong></span><span><small>RAM (оценка)</small><strong class="${budget>0&&f.estimated_mib>budget?'warn':''}">${humanMiB(f.estimated_mib)}</strong></span><span><small>Точность</small><strong>${esc(f.quantization||'GGUF')}</strong></span></div><small>Готовые веса, без повторного квантования. SHA-256 из метаданных LFS. ${esc(f.reason||'')}</small><div class="actions"><button id="hubInstall" class="primary" ${working?'disabled':''}>Скачать и добавить</button></div>`:''}`
   :'<p class="notice">В этом репозитории нет подтверждённого совместимого одиночного GGUF-файла. Файлы с подтверждённым размером и SHA-256 можно скачать отдельно; Studio не запускает неизвестные Python-пайплайны или удалённый код.</p>'}
   ${unsupported.length?`<details class="disclosure"><summary>Другие файлы / неподдерживаемые форматы (${unsupported.length})</summary><div class="hub-other">${unsupported.slice(0,show).map(x=>`<div><strong>${esc(x.name)}</strong><small>${esc(x.reason||'Не поддерживается текущим runtime')}${x.size?' · '+gib(x.size):''}</small>${x.downloadable?`<button class="subtle" data-hf-archive="${esc(x.name)}" ${working?'disabled':''}>Скачать файл</button>`:''}</div>`).join('')}${unsupported.length>show?`<button id="hubMoreFiles" class="subtle">Показать ещё</button>`:''}</div></details>`:''}</article>`
  :`<div class="hub-results">${results.map(m=>`<article class="card hub-result"><div><strong>${esc(m.id)}</strong><small>${esc(m.pipeline_tag||m.library_name||'Модель')} · ${m.gguf?'GGUF':'Другие веса'}${gated(m.gated)||m.private?' · требуется доступ':''}</small></div><button class="subtle" data-hf-repo="${esc(m.id)}" ${working?'disabled':''}>Форматы ↗</button></article>`).join('')}</div>
  ${!working&&!results.length?`<p class="notice">${attempted?'Ничего не найдено. Попробуйте другое название или ID.':'Введите название или оставьте поле пустым, чтобы увидеть популярные модели.'}</p>`:''}
  ${cursor?`<button id="hubMore" class="subtle hub-more" ${working?'disabled':''}>Показать ещё</button>`:''}`}
  <p class="notice">Все типы моделей доступны для поиска. Запускать можно только поддерживаемые форматы. Другие публичные веса с SHA-256 можно сохранить как файл, без запуска; закрытые и составные пакеты отмечены отдельно. Изображения, видео и речь используют отдельные, проверенные runtime.</p>
  </section>`;
  const el=id=>root.querySelector('#'+id);
  el('hubLocal').onclick=()=>{root=null;openLocal()};
  el('hubQuery').oninput=e=>{query=e.target.value;el('hubOpenRepo').disabled=!query.includes('/');};
  el('hubFormat').onchange=e=>{format=e.target.value;};
  el('hubSearch').onsubmit=e=>{e.preventDefault();search();};
  el('hubOpenRepo').onclick=()=>inspect(repoId(query));
  root.querySelectorAll('[data-hf-archive]').forEach(b=>b.onclick=()=>install(b.dataset.hfArchive,true));
  root.querySelectorAll('[data-hf-repo]').forEach(b=>b.onclick=()=>inspect(b.dataset.hfRepo));
  if(el('hubBack'))el('hubBack').onclick=()=>{repo=null;error='';render()};
  if(el('hubMore'))el('hubMore').onclick=()=>search(true);
  if(el('hubMoreFiles'))el('hubMoreFiles').onclick=()=>{show+=60;render();el('hubMoreFiles')?.focus()};
  if(el('hubFile'))el('hubFile').onchange=e=>{selected=e.target.value;render();el('hubFile')?.focus()};
  if(el('hubInstall'))el('hubInstall').onclick=()=>install();
  if(focus&&el(focus)&&!working){el(focus).focus({preventScroll:true});if(caret!==null&&focus==='hubQuery')el(focus).setSelectionRange(caret,caret);}
 }
 return {render};
};
