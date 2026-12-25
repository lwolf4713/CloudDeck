(() => {
  "use strict";
  const cd = window.__CD;
  const {state, esc, api, toast, fmtBytes, fmtDate, fileIcon, thumbURL, streamURL, openModal, closeModal} = cd;
  const filters = {global:{q:"",category:"all",driveId:""}, media:{q:"",category:"image",driveId:""}};
  let controller, sequence=0, systemBusy=false, lastMonitor=0;
  const categories = [["all","All types"],["folder","Folder"],["image","Images"],["video","Videos"],["audio","Audio"],["doc","Documents"],["archive","Archives"],["other","Other"]];
  const mediaCategories = categories.filter(([v]) => ["image","video"].includes(v));
  function showMonitor(data) {
    const put=(id,v)=>{const el=document.getElementById(id);if(el)el.textContent=v;};
    put("sys-cpu",data.cpuPercent==null?"Unavailable":Number(data.cpuPercent).toFixed(1)+"%");
    put("sys-cores",data.cpuCores ? data.cpuCores+" logical cores" : "");
    put("sys-memory",data.memoryTotal?(100*data.memoryUsed/data.memoryTotal).toFixed(1)+"%":"Unavailable");
    put("sys-memory-detail",data.memoryTotal?fmtBytes(data.memoryUsed)+" / "+fmtBytes(data.memoryTotal):"");
    put("sys-app-memory",fmtBytes(data.appMemory));
    put("sys-host-network",data.networkRxBps==null||data.networkTxBps==null?"Unavailable":fmtBytes(data.networkRxBps+data.networkTxBps)+"/s");
    put("sys-host-network-detail",data.networkRxBps==null?"":"↓ "+fmtBytes(data.networkRxBps)+"/s · ↑ "+fmtBytes(data.networkTxBps)+"/s");
  }
  async function refreshMonitor() {
    if(state.view!=="dashboard")return;
    if(state.systemMonitor)showMonitor(state.systemMonitor);
    if(systemBusy||Date.now()-lastMonitor<5000)return;
    systemBusy=true;
    try {
      const data=await api("/api/system/monitor",{timeoutMs:5000});
      state.systemMonitor=data;
      if(state.view==="dashboard")showMonitor(data);
    } catch {
      const el=document.getElementById("sys-cpu");if(el)el.textContent="Unavailable";
    } finally {systemBusy=false;lastMonitor=Date.now();}
  }
  function parentPath(p){return p.slice(0,p.lastIndexOf("/"))||"/";}
  function locate(item) {
    if(item.path.startsWith("/.clouddeck-search/")){toast("115 search returned no real parent folder, cannot locate; the file can still be previewed","info");return;}
    cd.openDriveLocation(item.driveId,item.isDir?item.path:parentPath(item.path),item.isDir?"":item.path);
  }
  async function preview(item) {
    const pref=item.category==="image"?state.settings.imageViewer:item.category==="video"?state.settings.videoPlayer:item.category==="audio"?state.settings.audioPlayer:"internal";
    if(pref&&pref!=="internal"){try{await api("/api/player/open",{method:"POST",json:{driveId:item.driveId,path:item.path}});toast("External application launched","success");return;}catch(e){toast(e.message+" · "+"Using built-in preview instead","info");}}

    const url=esc(streamURL(item.driveId,item.path));
    const stage = item.category==="image" ? `<img alt="${esc(item.name)}" src="${url}">` :
      item.category==="video" ? `<video controls preload="metadata" src="${url}"></video>` :
      item.category==="audio" ? `<audio controls preload="metadata" src="${url}"></audio>` :
      item.ext==="pdf" ? `<iframe title="${esc(item.name)}" src="${url}"></iframe>` :
      `<div class="empty-state"><div class="ic">${fileIcon(item)}</div><div>${esc(item.name)}</div><div>${fmtBytes(item.size)}</div></div>`;
    openModal({title:item.name,wide:true,body:`<div class="global-preview">${stage}</div><p class="global-muted">${esc(item.driveName)} · ${esc(item.path)}</p>`,footer:`<button class="btn btn-tonal" data-close-modal="1">Close</button><button class="btn btn-tonal" id="global-locate">Containing folder</button><a class="btn btn-primary" href="${esc(streamURL(item.driveId,item.path,true))}" download>Download</a>`});
    document.getElementById("global-locate").onclick=()=>{closeModal();locate(item);};
  }
  function renderResults(data,view,el) {
    const displayPath = it => it.path.startsWith("/.clouddeck-search/") ? "115 Search results / " + it.name : it.path;
    const list=data.items||[], statuses=data.drives||[], media=view==="media";
    const cards=statuses.map(d=>`<div class="global-drive-chip ${d.error?"is-error":""}"><span class="global-dot"></span><strong>${esc(d.driveName)}</strong><span>${d.error?esc(d.error):Number(d.count)+(d.limited?"+":"")+" items"}</span></div>`).join("");
    el.innerHTML=`<div class="global-status-list">${cards||'<span class="global-muted">No searchable drives</span>'}</div>
      <div class="global-result-head"><strong>${list.length} results</strong><span>Up to ${Number(data.limitPerDrive)||300} items; per drive, subject to scan limits</span></div>
      ${list.length?`<div class="${media?"global-media-grid":"global-result-list"}">${list.map((it,i)=>{
        const thumbnail=media?(it.category==="image"?`<img src="${esc(thumbURL(it.driveId,it.path))}" alt="" loading="lazy">`:`<div class="global-video-poster"><span>▶</span><small>${esc((it.ext||"VIDEO").toUpperCase())}</small></div>`):`<span class="global-file-icon">${fileIcon(it)}</span>`;
        return `<article class="${media?"global-media-card":"global-result-row"}">
          <button type="button" class="global-open" data-open="${i}" aria-label="Open ${esc(it.name)}">${thumbnail}</button>
          <div class="global-file-meta"><button class="global-file-name" data-open="${i}" title="${esc(it.name)}">${esc(it.name)}</button><span class="global-file-path" title="${esc(displayPath(it))}">${esc(it.driveName)} · ${esc(displayPath(it))}</span><small>${it.isDir?"Folder":fmtBytes(it.size)} · ${esc(fmtDate(it.modTime))}</small></div>
          <div class="global-actions"><button class="btn btn-sm btn-tonal" data-locate="${i}">${it.isDir?"Open":"Folder"}</button>${!it.isDir?`<button class="btn btn-sm btn-tonal" data-copy="${i}">Copy</button>`:""}</div>
        </article>`;
      }).join("")}</div>`:`<div class="empty-state"><div class="ic">⌕</div><div class="title">No matching files</div><div>Change the query or category, or check the drive search status above. </div></div>`}`;
    el.querySelectorAll("[data-open]").forEach(b=>b.onclick=()=>{const it=list[Number(b.dataset.open)];if(it.isDir)locate(it);else preview(it);});
    el.querySelectorAll("[data-locate]").forEach(b=>b.onclick=()=>locate(list[Number(b.dataset.locate)]));
    el.querySelectorAll("[data-copy]").forEach(b=>b.onclick=()=>{const it=list[Number(b.dataset.copy)];cd.openMoveCopyModal([it.path],"copy",it.driveId);});
    el.querySelectorAll("img").forEach(img=>img.onerror=()=>{img.replaceWith(Object.assign(document.createElement("span"),{className:"global-fallback",textContent:"▧"}));});
  }
  async function runSearch(view) {
    if(state.view!==view)return;
    controller?.abort();
    const own = new AbortController(); controller=own;
    const id=++sequence, el=document.getElementById("global-results"), f=filters[view];
    if(!el)return;
    if(view==="global"&&!f.q&&f.category==="all"){
      el.innerHTML='<div class="empty-state"><div class="ic">⌕</div><div class="title">Search all connected drives</div><div>Enter a filename, extension, or select a file type to get started. </div></div>';return;
    }
    el.innerHTML='<div class="dashboard-loading" role="status"><span class="spinner"></span> Searching drives concurrently…</div>';
    try {
      const data=await api("/api/search/global?"+new URLSearchParams(f),{signal:own.signal,timeoutMs:28000});
      if(id!==sequence||state.view!==view||!el.isConnected)return;
      renderResults(data,view,el);
    }catch(err){
      if(own.signal.aborted||id!==sequence||state.view!==view||!el.isConnected)return;
      el.innerHTML=`<div class="empty-state"><div class="title">Search failed</div><div>${esc(err.message)}</div></div>`;
    }
  }
  async function handleView(view,ws) {
    const f=filters[view], media=view==="media";
    if(f.driveId&&!state.drives.some(d=>d.id===f.driveId))f.driveId="";
    ws.innerHTML=`<section class="global-view">
      <div class="dashboard-welcome"><div><h1>${media?"Media center":"Search all drives"}</h1><p>${media?"Browse images and videos across drives, Preview, locate or copy. ":"Search all connected drives in one place, find files and categories quickly. "}</p></div></div>
      <form id="global-form" class="global-search-form card">
        <label class="global-field global-query"><span>Keyword</span><input id="global-q" type="search" value="${esc(f.q)}" placeholder="${media?"Search media names":"Filename or extension"}"></label>
        <label class="global-field"><span>File type</span><select id="global-category">${(media?mediaCategories:categories).map(([v,l])=>`<option value="${esc(v)}" ${f.category===v?"selected":""}>${l}</option>`).join("")}</select></label>
        <label class="global-field"><span>Drive scope</span><select id="global-drive"><option value="">All drives</option>${state.drives.map(d=>`<option value="${esc(d.id)}" ${d.id===f.driveId?"selected":""}>${esc(d.name)}</option>`).join("")}</select></label>
        <button class="btn btn-primary" type="submit">Search</button>
      </form><div id="global-results" aria-live="polite"></div></section>`;
    const form=document.getElementById("global-form");
    const read=()=>{f.q=document.getElementById("global-q").value.trim();f.category=document.getElementById("global-category").value;f.driveId=document.getElementById("global-drive").value;runSearch(view);};
    form.onsubmit=e=>{e.preventDefault();read();};
    document.getElementById("global-category").onchange=read;
    document.getElementById("global-drive").onchange=read;
    runSearch(view);
  }
  function searchFromTop(q) {
    const view=state.view;if(!filters[view])return;
    filters[view].q=q;
    const input=document.getElementById("global-q");if(input)input.value=q;
    runSearch(view);
  }
  window.__CD_V17={handleView,refreshMonitor,searchFromTop};
})();
