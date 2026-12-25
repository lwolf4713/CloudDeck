(()=>{
"use strict";
const cd=window.__CD,{state,esc,api,toast,fmtDate,fmtBytes,openModal,closeModal}=cd;
const statuses={ready:"Ready",running:"Building",not_indexed:"Not indexed",failed:"Failed, Previous index retained",interrupted:"Interrupted"};
const cats={all:"All",image:"Images",video:"Videos",audio:"Audio",doc:"Documents",archive:"Archives",other:"Other"};
const dd=id=>state.drives.find(d=>d.id===id)?.name||id;
const dt=t=>!t||t.startsWith("0001")?"—":fmtDate(t);
const post=(url,data)=>api(url,{method:"POST",json:data,timeoutMs:120000});
let tab="search",meta={},q={query:"",driveId:"",category:"all",minBytes:0,maxBytes:0,before:"",after:"",page:1,limit:50},versionQ="";
const options=(id,all=true)=>(all?'<option value="">All drives</option>':"")+state.drives.map(d=>`<option value="${esc(d.id)}" ${id===d.id?"selected":""}>${esc(d.name)}</option>`).join("");
function locate(x){cd.openDriveLocation(x.driveId,x.path.slice(0,x.path.lastIndexOf("/"))||"/",x.path)}
function exportJSON(name,value){const url=URL.createObjectURL(new Blob([JSON.stringify(value,null,2)],{type:"application/json"}));const a=document.createElement("a");a.href=url;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}
function header(){return `<div class="dashboard-welcome"><div><h1>Data center</h1><p>Local index, Smart folders, storage governance and backup history. </p></div><button class="btn btn-tonal" id="di-refresh">Refresh status</button></div><div class="cd-console-tabs"><div class="tabs">${[["search","Index search"],["index","Manage index"],["govern","Data governance"],["versions","Version history / Health"]].map(([v,l])=>`<button class="tab-btn ${tab===v?"active":""}" data-ditab="${v}">${l}</button>`).join("")}</div></div>`}
async function show(ws=document.getElementById("workspace")){
 if(state.view!=="data")return;
 try{meta=await api("/api/data/index");if(state.view!=="data")return;await render(ws)}catch(e){ws.innerHTML=`<div class="empty-state"><div class="title">Data center unavailable</div><div>${esc(e.message)}</div></div>`}
}
function renderIndex(body){
 body.innerHTML=`<div class="card"><div class="panel-header"><div><div class="panel-title">Build search index</div><div class="panel-sub">Up to 50,000 Files / 5,000 Folder (per drive). Failure retains the latest successful index. </div></div></div><div class="form-grid"><label class="form-field">Select drive<select id="di-drive">${options("")}</select></label><label class="cross-confirm"><input type="checkbox" id="di-content"> Index small plain-text files (optional, local plaintext cache)</label></div><div class="cd-actions" style="margin-top:12px"><button class="btn btn-primary" id="di-build" ${meta.busy?"disabled":""}>${meta.busy?"Building":"Build / Refresh index"}</button>${meta.busy?'<button class="btn btn-danger" id="di-cancel">Cancel</button>':""}</div></div>
 ${(meta.drives||[]).map(d=>`<div class="card cd-console-row"><div><strong>${esc(dd(d.driveId))}</strong><small>${esc(statuses[d.status]||d.status)} · ${d.count} Files · ${d.content?"Includes text":"Metadata"}</small><div class="global-muted">Last success: ${dt(d.indexedAt)} ${esc(window.CLOUDDECK_SYSTEM_MESSAGE(d.error||""))}</div></div></div>`).join("")}`;
 body.querySelector("#di-build").onclick=async()=>{const content=body.querySelector("#di-content").checked;if(content&&!confirm("Content indexing stores SQLite searchable plaintext in the local cache. Enable it?"))return;try{await post("/api/data/index/build",{driveId:body.querySelector("#di-drive").value,content,confirmContent:content});await show()}catch(e){toast(e.message,"error")}};
 if(body.querySelector("#di-cancel"))body.querySelector("#di-cancel").onclick=async()=>{try{await post("/api/data/index/cancel",{});await show()}catch(e){toast(e.message,"error")}};
}
function readQuery(body){q.query=body.querySelector("#di-q").value.trim();q.driveId=body.querySelector("#di-drive").value;q.category=body.querySelector("#di-cat").value;q.minBytes=Number(body.querySelector("#di-min").value);q.before=body.querySelector("#di-before").value;q.after=body.querySelector("#di-after").value;q.page=1}
let searchSeq=0;
async function results(body){
 const seq=++searchSeq;
 const el=body.querySelector("#di-results");if(!el)return;el.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> Searching…</div>';
 try{const params={...q,q:q.query};delete params.query;const out=await api("/api/data/search?"+new URLSearchParams(params));if(!el.isConnected||seq!==searchSeq)return;
  el.innerHTML=`<div class="global-result-head"><strong>${out.total} indexed results</strong><span>Index may not be up to date; Check that files still exist. </span></div>
  ${out.items.length?`<div class="global-result-list">${out.items.map((f,i)=>`<article class="global-result-row"><span class="global-file-icon">${cd.fileIcon(f)}</span><div class="global-file-meta"><strong class="global-file-name">${esc(f.name)}</strong><span class="global-file-path">${esc(f.driveName)} · ${esc(f.path)}</span><small>${fmtBytes(f.size)} · ${dt(f.modified)}</small>${f.excerpt?`<small title="${esc(f.excerpt)}">${esc(f.excerpt)}</small>`:""}</div><button class="btn btn-sm btn-tonal" data-diloc="${i}">Containing folder</button></article>`).join("")}</div>`:'<div class="empty-state">No results; Build an index or adjust your filters. </div>'}
  <div class="cd-console-tabs" style="margin-top:15px"><button id="di-prev" class="btn btn-tonal" ${out.page<=1?"disabled":""}>Previous</button><span>Page ${out.page} / ${Math.max(1,Math.ceil(out.total/out.limit))}</span><button id="di-next" class="btn btn-tonal" ${out.page*out.limit>=out.total?"disabled":""}>Next</button></div>`;
  el.querySelectorAll("[data-diloc]").forEach(b=>b.onclick=()=>locate(out.items[Number(b.dataset.diloc)]));
  el.querySelector("#di-prev").onclick=()=>{q.page--;results(body)};el.querySelector("#di-next").onclick=()=>{q.page++;results(body)}
 }catch(e){if(el.isConnected)el.textContent=e.message}
}
function renderSearch(body){
 body.innerHTML=`<form class="card form-grid" id="di-search">
 <label class="form-field full">Filename / Path / Authorized text content<input id="di-q" value="${esc(q.query)}" placeholder="e.g.: Annual report"></label>
 <label class="form-field">Drive<select id="di-drive">${options(q.driveId)}</select></label>
 <label class="form-field">Type<select id="di-cat">${Object.entries(cats).map(([v,l])=>`<option value="${v}" ${q.category===v?"selected":""}>${l}</option>`).join("")}</select></label>
 <label class="form-field">Minimum size (bytes)<input type="number" min="0" id="di-min" value="${q.minBytes||0}"></label>
 <label class="form-field">Before date<input type="date" id="di-before" value="${esc(q.before||"")}"></label>
 <label class="form-field">On or after date<input type="date" id="di-after" value="${esc(q.after||"")}"></label>
 <div class="cd-actions"><button type="submit" class="btn btn-primary">Search</button><button type="button" class="btn btn-tonal" id="di-save">Save as smart folder</button></div></form>
 <div class="cd-console-tabs"><span>Smart folders (Virtual filter, Does not move files)</span><div class="cd-actions">${(meta.folders||[]).map((f,i)=>`<button class="btn btn-sm btn-tonal" data-folder="${i}">${esc(f.name)}</button><button class="icon-btn-xs" title="Delete virtual folder" data-rmfolder="${i}">×</button>`).join("")}</div></div><div class="cd-actions">${(meta.pluginPresets||[]).map((f,i)=>`<button class="btn btn-sm btn-tonal" data-pluginpreset="${i}">${esc(f.name)}</button>`).join("")}</div><div id="di-results"></div>`;
 body.querySelector("#di-search").onsubmit=e=>{e.preventDefault();readQuery(body);results(body)};
 body.querySelector("#di-save").onclick=async()=>{readQuery(body);const name=prompt("Smart folder name");if(!name)return;try{await post("/api/data/folders",{name,query:q});await show()}catch(e){toast(e.message,"error")}};
 body.querySelectorAll("[data-pluginpreset]").forEach(b=>b.onclick=()=>{q={...meta.pluginPresets[Number(b.dataset.pluginpreset)].query,page:1};renderSearch(body)});
 body.querySelectorAll("[data-folder]").forEach(b=>b.onclick=()=>{q={...meta.folders[Number(b.dataset.folder)].query,page:1};renderSearch(body)});
 body.querySelectorAll("[data-rmfolder]").forEach(b=>b.onclick=async()=>{if(!confirm("Remove virtual folder?Files will not be deleted. "))return;try{await api("/api/data/folders?id="+encodeURIComponent(meta.folders[Number(b.dataset.rmfolder)].id),{method:"DELETE"});await show()}catch(e){toast(e.message,"error")}});
 results(body)
}
function renderGovern(body){
 const groups=meta.groups||[],total=groups.reduce((s,g)=>s+g.size,0),count=groups.reduce((s,g)=>s+g.count,0);
 body.innerHTML=`<div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>Indexed file size</span><strong>${fmtBytes(total)}</strong></div><div class="dash-activity"><span>Indexed files</span><strong>${count}</strong></div></div><div class="card"><div class="panel-title">Storage by drive and category</div><p class="global-muted">Based on the last successful index, Not the drive quota. </p>${groups.map(g=>`<div class="di-storage"><div><strong>${esc(g.driveName)} · ${esc(cats[g.category]||g.category)}</strong><small>${g.count} Files · ${fmtBytes(g.size)}</small></div><div class="dash-quota-track"><span style="width:${total?100*g.size/total:0}%"></span></div></div>`).join("")||"<p>Build an index first. </p>"}</div><div class="card"><b>Storage recommendations</b><div class="cross-notice">Find large files with older modification dates (This does not indicate last access); Preview backups first, before handling files, Avoid automatic deletion. </div><button id="di-old" class="btn btn-tonal">Find large files older than one year (100 MiB+)</button></div>`;
 body.querySelector("#di-old").onclick=()=>{const date=new Date();date.setFullYear(date.getFullYear()-1);q={...q,query:"",minBytes:104857600,before:date.toISOString().slice(0,10),after:"",page:1};tab="search";show()}
}
async function renderVersions(body){
 body.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> Loading backup versions…</div>';
 const [a,v]=await Promise.all([api("/api/automation"),api("/api/data/versions?q="+encodeURIComponent(versionQ))]);if(!body.isConnected)return;
 const ss=a.state.snapshots||[],items=v.items||[],bad=ss.filter(x=>x.healthy!=="verified").length;
 body.innerHTML=`<div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>Snapshots</span><strong>${ss.length}</strong></div><div class="dash-activity"><span>Unverified / Error</span><strong>${bad}</strong></div></div>
 <div class="card"><b>Backup health and manifests</b><p class="global-muted">Health is from the latest full hash check; Not a real-time guarantee. </p>${ss.map((s,i)=>`<div class="cd-console-row" style="margin:10px 0"><div><strong>${dt(s.created)}</strong><small>${s.files.length} Files · ${esc(s.healthy)} · ${dt(s.checkedAt)}</small></div><div class="cd-actions"><button class="btn btn-sm btn-tonal" data-vcheck="${i}">Verify again</button><button class="btn btn-sm btn-tonal" data-vexp="${i}">Export snapshot manifest</button><button class="btn btn-sm btn-primary" data-vrestore="${i}">Browse / Restore</button></div></div>`).join("")||"<p>No snapshots. Create a backup rule in Automation. </p>"}</div>
 <form class="card" id="di-versions"><label class="form-field">Search original file path<input id="di-vq" value="${esc(versionQ)}"></label><button class="btn btn-primary" type="submit" style="margin-top:10px">Search versions</button></form><div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>Files</th><th>Snapshot time</th><th>Size</th><th>SHA-256</th><th>Status</th></tr></thead><tbody>${items.map(x=>`<tr><td>${esc(dd(x.file.originalDrive))}:${esc(x.file.originalPath)}</td><td>${dt(x.created)}</td><td>${fmtBytes(x.file.size)}</td><td title="${esc(x.file.sha256)}">${esc(x.file.sha256.slice(0,14))}…</td><td>${esc(x.healthy)}</td></tr>`).join("")}</tbody></table></div>`;
 body.querySelector("#di-versions").onsubmit=e=>{e.preventDefault();versionQ=body.querySelector("#di-vq").value;renderVersions(body)};
 body.querySelectorAll("[data-vcheck]").forEach(b=>b.onclick=async()=>{b.disabled=true;try{await post("/api/automation/verify",{id:ss[Number(b.dataset.vcheck)].id});await renderVersions(body)}catch(e){toast(e.message,"error");b.disabled=false}});
 body.querySelectorAll("[data-vexp]").forEach(b=>b.onclick=()=>{const s=ss[Number(b.dataset.vexp)];exportJSON("CloudDeck-snapshot-"+s.id+".json",s)});
 body.querySelectorAll("[data-vrestore]").forEach(b=>b.onclick=()=>window.__CD_V18.snapshotModal(ss[Number(b.dataset.vrestore)]));
}
async function render(ws){ws.innerHTML='<section class="global-view cd-console">'+header()+'<div id="di-body"></div></section>';const body=ws.querySelector("#di-body");ws.querySelector("#di-refresh").onclick=()=>show(ws);ws.querySelectorAll("[data-ditab]").forEach(b=>b.onclick=()=>{tab=b.dataset.ditab;render(ws)});if(tab==="search")renderSearch(body);else if(tab==="index")renderIndex(body);else if(tab==="govern")renderGovern(body);else try{await renderVersions(body)}catch(e){body.textContent=e.message}}
window.__CD_V19={show};
let statusPolling=false;setInterval(async()=>{if(state.view!=="data"||tab!=="index"||!meta.busy||statusPolling||!document.getElementById("modal-backdrop").classList.contains("hidden"))return;statusPolling=true;try{await show()}finally{statusPolling=false}},2000);
})();
