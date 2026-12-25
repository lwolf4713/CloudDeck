(()=>{
"use strict";
const cd=window.__CD,{state,esc,api,toast,fmtDate,fmtBytes,openModal,closeModal}=cd;
const statuses={ready:"可用",running:"构建中",not_indexed:"未建立",failed:"失败，旧索引保留",interrupted:"中断"};
const cats={all:"全部",image:"图片",video:"视频",audio:"音频",doc:"文档",archive:"压缩包",other:"其他"};
const dd=id=>state.drives.find(d=>d.id===id)?.name||id;
const dt=t=>!t||t.startsWith("0001")?"—":fmtDate(t);
const post=(url,data)=>api(url,{method:"POST",json:data,timeoutMs:120000});
let tab="search",meta={},q={query:"",driveId:"",category:"all",minBytes:0,maxBytes:0,before:"",after:"",page:1,limit:50},versionQ="";
const options=(id,all=true)=>(all?'<option value="">全部网盘</option>':"")+state.drives.map(d=>`<option value="${esc(d.id)}" ${id===d.id?"selected":""}>${esc(d.name)}</option>`).join("");
function locate(x){cd.openDriveLocation(x.driveId,x.path.slice(0,x.path.lastIndexOf("/"))||"/",x.path)}
function exportJSON(name,value){const url=URL.createObjectURL(new Blob([JSON.stringify(value,null,2)],{type:"application/json"}));const a=document.createElement("a");a.href=url;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}
function header(){return `<div class="dashboard-welcome"><div><h1>数据管理中心</h1><p>本地索引、智能文件夹、数据空间治理和备份历史。</p></div><button class="btn btn-tonal" id="di-refresh">刷新状态</button></div><div class="cd-console-tabs"><div class="tabs">${[["search","索引搜索"],["index","索引管理"],["govern","数据治理"],["versions","版本历史 / 健康"],["snapshots","覆盖前版本"],["safety","告警与审计"]].map(([v,l])=>`<button class="tab-btn ${tab===v?"active":""}" data-ditab="${v}">${l}</button>`).join("")}</div></div>`}
async function show(ws=document.getElementById("workspace")){
 if(state.view!=="data")return;
 try{meta=await api("/api/data/index");if(state.view!=="data")return;await render(ws)}catch(e){ws.innerHTML=`<div class="empty-state"><div class="title">数据中心暂不可用</div><div>${esc(e.message)}</div></div>`}
}
function renderIndex(body){
 body.innerHTML=`<div class="card"><div class="panel-header"><div><div class="panel-title">构建搜索索引</div><div class="panel-sub">最多 50,000 文件 / 5,000 目录（每个网盘）。失败不会替换最近成功的索引。</div></div></div><div class="form-grid"><label class="form-field">选择网盘<select id="di-drive">${options("")}</select></label><label class="cross-confirm"><input type="checkbox" id="di-content"> 索引小型纯文本内容（可选，明文本地缓存）</label></div><div class="cd-actions" style="margin-top:12px"><button class="btn btn-primary" id="di-build" ${meta.busy?"disabled":""}>${meta.busy?"正在构建":"建立 / 刷新索引"}</button>${meta.busy?'<button class="btn btn-danger" id="di-cancel">取消</button>':""}</div></div>
 ${(meta.drives||[]).map(d=>`<div class="card cd-console-row"><div><strong>${esc(dd(d.driveId))}</strong><small>${esc(statuses[d.status]||d.status)} · ${d.count} 文件 · ${d.content?"包含文本":"元数据"}</small><div class="global-muted">最近成功：${dt(d.indexedAt)} ${esc(window.CLOUDDECK_SYSTEM_MESSAGE(d.error||""))}</div></div></div>`).join("")}`;
 body.querySelector("#di-build").onclick=async()=>{const content=body.querySelector("#di-content").checked;if(content&&!confirm("内容索引会在本地 SQLite 缓存中保存可搜索的明文文本。确认开启？"))return;try{await post("/api/data/index/build",{driveId:body.querySelector("#di-drive").value,content,confirmContent:content});await show()}catch(e){toast(e.message,"error")}};
 if(body.querySelector("#di-cancel"))body.querySelector("#di-cancel").onclick=async()=>{try{await post("/api/data/index/cancel",{});await show()}catch(e){toast(e.message,"error")}};
}
function readQuery(body){q.query=body.querySelector("#di-q").value.trim();q.driveId=body.querySelector("#di-drive").value;q.category=body.querySelector("#di-cat").value;q.minBytes=Number(body.querySelector("#di-min").value);q.before=body.querySelector("#di-before").value;q.after=body.querySelector("#di-after").value;q.page=1}
let searchSeq=0;
async function results(body){
 const seq=++searchSeq;
 const el=body.querySelector("#di-results");if(!el)return;el.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> 检索中…</div>';
 try{const params={...q,q:q.query};delete params.query;const out=await api("/api/data/search?"+new URLSearchParams(params));if(!el.isConnected||seq!==searchSeq)return;
  el.innerHTML=`<div class="global-result-head"><strong>${out.total} 个索引结果</strong><span>索引可能不是实时状态；定位前请确认文件仍存在。</span></div>
  ${out.items.length?`<div class="global-result-list">${out.items.map((f,i)=>`<article class="global-result-row"><span class="global-file-icon">${cd.fileIcon(f)}</span><div class="global-file-meta"><strong class="global-file-name">${esc(f.name)}</strong><span class="global-file-path">${esc(f.driveName)} · ${esc(f.path)}</span><small>${fmtBytes(f.size)} · ${dt(f.modified)}</small>${f.excerpt?`<small title="${esc(f.excerpt)}">${esc(f.excerpt)}</small>`:""}</div><button class="btn btn-sm btn-tonal" data-diloc="${i}">所在目录</button></article>`).join("")}</div>`:'<div class="empty-state">未找到结果；请先建立索引或调整条件。</div>'}
  <div class="cd-console-tabs" style="margin-top:15px"><button id="di-prev" class="btn btn-tonal" ${out.page<=1?"disabled":""}>上一页</button><span>第 ${out.page} 页 / ${Math.max(1,Math.ceil(out.total/out.limit))}</span><button id="di-next" class="btn btn-tonal" ${out.page*out.limit>=out.total?"disabled":""}>下一页</button></div>`;
  el.querySelectorAll("[data-diloc]").forEach(b=>b.onclick=()=>locate(out.items[Number(b.dataset.diloc)]));
  el.querySelector("#di-prev").onclick=()=>{q.page--;results(body)};el.querySelector("#di-next").onclick=()=>{q.page++;results(body)}
 }catch(e){if(el.isConnected)el.textContent=e.message}
}
function renderSearch(body){
 body.innerHTML=`<form class="card form-grid" id="di-search">
 <label class="form-field full">文件名 / 路径 / 已授权文本内容<input id="di-q" value="${esc(q.query)}" placeholder="例如：年度报告"></label>
 <label class="form-field">网盘<select id="di-drive">${options(q.driveId)}</select></label>
 <label class="form-field">类型<select id="di-cat">${Object.entries(cats).map(([v,l])=>`<option value="${v}" ${q.category===v?"selected":""}>${l}</option>`).join("")}</select></label>
 <label class="form-field">最小大小（字节）<input type="number" min="0" id="di-min" value="${q.minBytes||0}"></label>
 <label class="form-field">早于日期<input type="date" id="di-before" value="${esc(q.before||"")}"></label>
 <label class="form-field">不早于日期<input type="date" id="di-after" value="${esc(q.after||"")}"></label>
 <div class="cd-actions"><button type="submit" class="btn btn-primary">搜索</button><button type="button" class="btn btn-tonal" id="di-save">保存为智能文件夹</button></div></form>
 <div class="cd-console-tabs"><span>智能文件夹（虚拟筛选，不移动文件）</span><div class="cd-actions">${(meta.folders||[]).map((f,i)=>`<button class="btn btn-sm btn-tonal" data-folder="${i}">${esc(f.name)}</button><button class="icon-btn-xs" title="删除虚拟文件夹" data-rmfolder="${i}">×</button>`).join("")}</div></div><div class="cd-actions">${(meta.pluginPresets||[]).map((f,i)=>`<button class="btn btn-sm btn-tonal" data-pluginpreset="${i}">${esc(f.name)}</button>`).join("")}</div><div id="di-results"></div>`;
 body.querySelector("#di-search").onsubmit=e=>{e.preventDefault();readQuery(body);results(body)};
 body.querySelector("#di-save").onclick=async()=>{readQuery(body);const name=prompt("智能文件夹名称");if(!name)return;try{await post("/api/data/folders",{name,query:q});await show()}catch(e){toast(e.message,"error")}};
 body.querySelectorAll("[data-pluginpreset]").forEach(b=>b.onclick=()=>{q={...meta.pluginPresets[Number(b.dataset.pluginpreset)].query,page:1};renderSearch(body)});
 body.querySelectorAll("[data-folder]").forEach(b=>b.onclick=()=>{q={...meta.folders[Number(b.dataset.folder)].query,page:1};renderSearch(body)});
 body.querySelectorAll("[data-rmfolder]").forEach(b=>b.onclick=async()=>{if(!confirm("移除虚拟文件夹？不会删除文件。"))return;try{await api("/api/data/folders?id="+encodeURIComponent(meta.folders[Number(b.dataset.rmfolder)].id),{method:"DELETE"});await show()}catch(e){toast(e.message,"error")}});
 results(body)
}
function renderGovern(body){
 const groups=meta.groups||[],total=groups.reduce((s,g)=>s+g.size,0),count=groups.reduce((s,g)=>s+g.count,0);
 body.innerHTML=`<div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>索引文件大小</span><strong>${fmtBytes(total)}</strong></div><div class="dash-activity"><span>已索引文件</span><strong>${count}</strong></div></div><div class="card"><div class="panel-title">各网盘分类占用</div><p class="global-muted">基于上次成功索引，不等同网盘配额。</p>${groups.map(g=>`<div class="di-storage"><div><strong>${esc(g.driveName)} · ${esc(cats[g.category]||g.category)}</strong><small>${g.count} 文件 · ${fmtBytes(g.size)}</small></div><div class="dash-quota-track"><span style="width:${total?100*g.size/total:0}%"></span></div></div>`).join("")||"<p>请先建立索引。</p>"}</div><div class="card"><b>存储治理建议</b><div class="cross-notice">按文件大小与修改日期检索长期未修改的大文件（不代表未访问）；先预演备份，再处理文件，避免自动删除。</div><button id="di-old" class="btn btn-tonal">筛选一年前的大文件（100 MiB+）</button></div>`;
 body.querySelector("#di-old").onclick=()=>{const date=new Date();date.setFullYear(date.getFullYear()-1);q={...q,query:"",minBytes:104857600,before:date.toISOString().slice(0,10),after:"",page:1};tab="search";show()}
}
async function renderVersions(body){
 body.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> 读取备份版本…</div>';
 const [a,v]=await Promise.all([api("/api/automation"),api("/api/data/versions?q="+encodeURIComponent(versionQ))]);if(!body.isConnected)return;
 const ss=a.state.snapshots||[],items=v.items||[],bad=ss.filter(x=>x.healthy!=="verified").length;
 body.innerHTML=`<div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>快照</span><strong>${ss.length}</strong></div><div class="dash-activity"><span>待核验 / 异常</span><strong>${bad}</strong></div></div>
 <div class="card"><b>备份健康与清单</b><p class="global-muted">健康状态来自最近一次完整哈希检查；不是实时保证。</p>${ss.map((s,i)=>`<div class="cd-console-row" style="margin:10px 0"><div><strong>${dt(s.created)}</strong><small>${s.files.length} 文件 · ${esc(s.healthy)} · ${dt(s.checkedAt)}</small></div><div class="cd-actions"><button class="btn btn-sm btn-tonal" data-vcheck="${i}">重新校验</button><button class="btn btn-sm btn-tonal" data-vexp="${i}">导出快照清单</button><button class="btn btn-sm btn-primary" data-vrestore="${i}">浏览 / 恢复</button></div></div>`).join("")||"<p>暂无快照。请在自动化中心创建备份规则。</p>"}</div>
 <form class="card" id="di-versions"><label class="form-field">搜索原始文件路径<input id="di-vq" value="${esc(versionQ)}"></label><button class="btn btn-primary" type="submit" style="margin-top:10px">搜索版本</button></form><div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>文件</th><th>快照时间</th><th>大小</th><th>SHA-256</th><th>状态</th></tr></thead><tbody>${items.map(x=>`<tr><td>${esc(dd(x.file.originalDrive))}:${esc(x.file.originalPath)}</td><td>${dt(x.created)}</td><td>${fmtBytes(x.file.size)}</td><td title="${esc(x.file.sha256)}">${esc(x.file.sha256.slice(0,14))}…</td><td>${esc(x.healthy)}</td></tr>`).join("")}</tbody></table></div>`;
 body.querySelector("#di-versions").onsubmit=e=>{e.preventDefault();versionQ=body.querySelector("#di-vq").value;renderVersions(body)};
 body.querySelectorAll("[data-vcheck]").forEach(b=>b.onclick=async()=>{b.disabled=true;try{await post("/api/automation/verify",{id:ss[Number(b.dataset.vcheck)].id});await renderVersions(body)}catch(e){toast(e.message,"error");b.disabled=false}});
 body.querySelectorAll("[data-vexp]").forEach(b=>b.onclick=()=>{const s=ss[Number(b.dataset.vexp)];exportJSON("CloudDeck-snapshot-"+s.id+".json",s)});
 body.querySelectorAll("[data-vrestore]").forEach(b=>b.onclick=()=>window.__CD_V18.snapshotModal(ss[Number(b.dataset.vrestore)]));
}

let snapQ="";
async function renderSnapshots(body){
 body.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> 读取覆盖前版本…</div>';
 const [v,pol]=await Promise.all([api("/api/versions"+(snapQ?"?path="+encodeURIComponent(snapQ):"")),api("/api/recycle/policy")]);if(!body.isConnected)return;
 const items=(v.versions||[]).filter(x=>!snapQ||x.originalPath.toLowerCase().includes(snapQ.toLowerCase()));
 body.innerHTML=`<div class="card"><div class="panel-title">同步覆盖前自动快照</div><p class="global-muted">当同步任务使用“覆盖”规则替换远端文件时，以及恢复历史版本之前，系统会自动保存原文件副本，单文件上限 256 MiB。每个文件最多保留 ${esc(pol.maxVersionsPerFile)} 个版本。</p>
 <form id="sv-search" class="form-grid"><label class="form-field">按原始路径筛选<input id="sv-q" value="${esc(snapQ)}"></label><div class="cd-actions"><button class="btn btn-primary" type="submit">筛选</button></div></form>
 ${items.length?`<div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>文件</th><th>网盘</th><th>大小</th><th>原因</th><th>快照时间</th><th>操作</th></tr></thead><tbody>${items.map(x=>`<tr><td>${esc(x.originalPath)}</td><td>${esc(dd(x.driveId))}</td><td>${fmtBytes(x.size)}</td><td>${esc(x.reason)}</td><td>${dt(x.createdAt)}</td><td><div class="cd-actions"><button class="btn btn-sm btn-primary" data-svrestore="${esc(x.id)}">恢复</button><button class="btn btn-sm btn-danger" data-svdel="${esc(x.id)}">删除</button></div></td></tr>`).join("")}</tbody></table></div>`:'<div class="empty-state">暂无覆盖前版本快照。</div>'}</div>
 <form class="card form-grid" id="sv-policy"><div class="panel-title full">回收站与版本保留策略</div><label class="form-field">保留天数（1–3650）<input type="number" min="1" max="3650" id="sv-days" value="${esc(pol.recycleRetentionDays)}"></label><label class="form-field">每文件最多版本数（1–50）<input type="number" min="1" max="50" id="sv-max" value="${esc(pol.maxVersionsPerFile)}"></label><label class="cross-confirm full"><input type="checkbox" id="sv-prune"> 保存后立即清理超过保留天数的版本快照和本地回收站项目（永久删除，不可恢复）</label><div class="cd-actions"><button class="btn btn-primary" type="submit">保存策略</button></div></form>`;
 body.querySelector("#sv-search").onsubmit=e=>{e.preventDefault();snapQ=body.querySelector("#sv-q").value.trim();renderSnapshots(body)};
 body.querySelectorAll("[data-svrestore]").forEach(b=>b.onclick=async()=>{if(!confirm("恢复该版本？当前文件会先自动保存为新的版本快照。"))return;try{await post("/api/versions/restore",{id:b.dataset.svrestore});toast("已恢复历史版本","success");await renderSnapshots(body)}catch(e){toast(e.message,"error")}});
 body.querySelectorAll("[data-svdel]").forEach(b=>b.onclick=async()=>{if(!confirm("删除该版本快照？此操作不可恢复。"))return;try{await api("/api/versions/"+encodeURIComponent(b.dataset.svdel),{method:"DELETE"});await renderSnapshots(body)}catch(e){toast(e.message,"error")}});
 body.querySelector("#sv-policy").onsubmit=async e=>{e.preventDefault();const pruneNow=body.querySelector("#sv-prune").checked;if(pruneNow&&!confirm("确认永久清理超过保留天数的版本快照和本地回收站项目？"))return;try{const out=await post("/api/recycle/policy",{recycleRetentionDays:Number(body.querySelector("#sv-days").value),maxVersionsPerFile:Number(body.querySelector("#sv-max").value),pruneNow});toast(pruneNow?`策略已保存，清理版本 ${out.prunedVersions} 个、回收站 ${out.prunedTrash} 项`:"策略已保存","success");await renderSnapshots(body)}catch(e){toast(e.message,"error")}};
}
let auditQ="",safetyTab="alerts";
const sevLabel={critical:"严重",warning:"警告",info:"提示"};
async function downloadAudit(fmt){
 try{const tok=document.querySelector('meta[name="clouddeck-token"]')?.content||"";const resp=await fetch("/api/audit/logs?format="+fmt,{headers:{Authorization:"Bearer "+tok}});if(!resp.ok)throw new Error("导出失败：HTTP "+resp.status);const url=URL.createObjectURL(await resp.blob());const a=document.createElement("a");a.href=url;a.download="clouddeck-audit."+fmt;a.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}catch(e){toast(e.message,"error")}
}
async function renderSafety(body){
 body.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> 读取告警与审计…</div>';
 const [al,au]=await Promise.all([api("/api/alerts"),api("/api/audit/logs?limit=200&q="+encodeURIComponent(auditQ))]);if(!body.isConnected)return;
 const sum=al.summary||{},alerts=al.alerts||[],logs=au.logs||[];
 body.innerHTML=`<div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>未处理告警</span><strong>${esc(sum.unresolved||0)}</strong></div><div class="dash-activity"><span>严重</span><strong>${esc(sum.critical||0)}</strong></div><div class="dash-activity"><span>警告</span><strong>${esc(sum.warning||0)}</strong></div></div>
 <div class="cd-console-tabs"><div class="tabs">${[["alerts","异常告警"],["audit","审计日志"]].map(([v,l])=>`<button class="tab-btn ${safetyTab===v?"active":""}" data-sftab="${v}">${l}</button>`).join("")}</div></div>`+
 (safetyTab==="alerts"?`<div class="card"><div class="cd-actions"><button class="btn btn-sm btn-tonal" id="sf-resolve-all" ${sum.unresolved?"":"disabled"}>全部标记为已处理</button></div>${alerts.length?alerts.map(a=>`<div class="cd-console-row"><div><strong>${esc(a.title)}</strong><small>${esc(sevLabel[a.severity]||a.severity)} · ${esc(a.category)} · ${dt(a.createdAt)}${a.resolved?" · 已处理":""}</small><div class="global-muted">${esc(a.message||"")}</div></div>${a.resolved?"":`<button class="btn btn-sm btn-tonal" data-sfresolve="${esc(a.id)}">标记已处理</button>`}</div>`).join(""):'<div class="empty-state">暂无告警。</div>'}</div>`
 :`<div class="card"><form id="sf-audit-search" class="form-grid"><label class="form-field">搜索审计日志<input id="sf-aq" value="${esc(auditQ)}"></label><div class="cd-actions"><button class="btn btn-primary" type="submit">搜索</button><button class="btn btn-tonal" type="button" id="sf-csv">导出 CSV</button><button class="btn btn-tonal" type="button" id="sf-json">导出 JSON</button></div></form><p class="global-muted">这里记录本机所有修改类操作和同步执行与策略变更。令牌与密码及 Cookie 与签名链接参数会自动脱敏，最多保留最近 500 条。</p>${logs.length?`<div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>时间</th><th>操作</th><th>目标</th><th>状态</th><th>摘要</th></tr></thead><tbody>${logs.map(e=>`<tr><td>${dt(e.createdAt)}</td><td>${esc(e.action)}</td><td>${esc(e.target)}</td><td>${esc(e.status)}</td><td>${esc(e.summary)}</td></tr>`).join("")}</tbody></table></div>`:'<div class="empty-state">暂无审计日志。</div>'}</div>`);
 body.querySelectorAll("[data-sftab]").forEach(b=>b.onclick=()=>{safetyTab=b.dataset.sftab;renderSafety(body)});
 const ra=body.querySelector("#sf-resolve-all");if(ra)ra.onclick=async()=>{try{await post("/api/alerts/resolve",{all:true});await renderSafety(body)}catch(e){toast(e.message,"error")}};
 body.querySelectorAll("[data-sfresolve]").forEach(b=>b.onclick=async()=>{try{await post("/api/alerts/resolve",{id:b.dataset.sfresolve});await renderSafety(body)}catch(e){toast(e.message,"error")}});
 const f=body.querySelector("#sf-audit-search");if(f){f.onsubmit=e=>{e.preventDefault();auditQ=body.querySelector("#sf-aq").value.trim();renderSafety(body)};body.querySelector("#sf-csv").onclick=()=>downloadAudit("csv");body.querySelector("#sf-json").onclick=()=>downloadAudit("json")}
}
async function render(ws){ws.innerHTML='<section class="global-view cd-console">'+header()+'<div id="di-body"></div></section>';const body=ws.querySelector("#di-body");ws.querySelector("#di-refresh").onclick=()=>show(ws);ws.querySelectorAll("[data-ditab]").forEach(b=>b.onclick=()=>{tab=b.dataset.ditab;render(ws)});if(tab==="search")renderSearch(body);else if(tab==="index")renderIndex(body);else if(tab==="govern")renderGovern(body);else if(tab==="snapshots")try{await renderSnapshots(body)}catch(e){body.textContent=e.message}else if(tab==="safety")try{await renderSafety(body)}catch(e){body.textContent=e.message}else try{await renderVersions(body)}catch(e){body.textContent=e.message}}
window.__CD_V19={show};
let statusPolling=false;setInterval(async()=>{if(state.view!=="data"||tab!=="index"||!meta.busy||statusPolling||!document.getElementById("modal-backdrop").classList.contains("hidden"))return;statusPolling=true;try{await show()}finally{statusPolling=false}},2000);
})();
