(()=>{
"use strict";
const cd=window.__CD,{state,esc,api,toast,fmtDate,fmtBytes,openModal,closeModal}=cd;
const names={sync:"Cross-drive sync",archive:"Smart archive (Copy)",backup:"Incremental backup",duplicates:"Cross-drive duplicates",cleanup:"Clean duplicates"};
const statuses={running:"Running",completed:"Completed",conflicts:"Conflicts",failed:"Failed",interrupted:"Interrupted",canceled:"Canceled"};
const dt=x=>!x||x.startsWith("0001")?"—":fmtDate(x);
const drive=id=>state.drives.find(d=>d.id===id)?.name||id;
const options=(current,filter=()=>true)=>state.drives.filter(filter).map(d=>`<option value="${esc(d.id)}" ${d.id===current?"selected":""}>${esc(d.name)} · ${esc(d.type)}</option>`).join("");
let tab="rules",data=null,runBusy=false;
const request=(url,json,timeoutMs=120000)=>api(url,{method:"POST",json,timeoutMs});
function ruleModal(rule){
 const r=rule||{name:"",kind:"sync",sourceDrive:state.activeDriveId,sourceDir:"/",targetDrive:state.drives.find(d=>d.id!==state.activeDriveId)?.id||state.activeDriveId,targetDir:"/Backup",direction:"oneway",conflict:"skip",category:"all",minBytes:0,maxBytes:0,schedule:"manual",intervalMinutes:60,enabled:false};
 const select=(id,items,val)=>`<select id="${id}">${items.map(([v,l])=>`<option value="${v}" ${v===val?"selected":""}>${l}</option>`).join("")}</select>`;
 openModal({title:rule?"Edit automation rule":"New automation rule",wide:true,body:`<div class="form-grid">
  <div class="form-field"><label for="ar-name">Rule name</label><input id="ar-name" value="${esc(r.name)}" maxlength="80"></div>
  <div class="form-field"><label>Rule type</label>${select("ar-kind",Object.entries(names).filter(([v])=>v!=="cleanup"),r.kind)}</div>
  <div class="form-field"><label>Source drive</label><select id="ar-src">${options(r.sourceDrive)}</select></div><div class="form-field"><label>Source folder</label><input id="ar-sp" value="${esc(r.sourceDir)}"></div>
  <div class="form-field"><label>Secondary/Destination drive</label><select id="ar-dst">${options(r.targetDrive)}</select></div><div class="form-field"><label>Destination folder</label><input id="ar-dp" value="${esc(r.targetDir)}"></div>
  <div class="form-field"><label>Sync direction (for sync)</label>${select("ar-dir",[["oneway","One-way"],["twoway","Two-way"]],r.direction)}</div>
  <div class="form-field"><label>Conflict handling</label>${select("ar-conflict",[["skip","Skip and keep"],["keep_both","Keep conflict copies"]],r.conflict)}</div>
  <div class="form-field"><label>File category</label>${select("ar-cat",[["all","All"],["image","Images"],["video","Videos"],["audio","Audio"],["doc","Documents"],["archive","Archives"],["other","Other"]],r.category)}</div>
  <div class="form-field"><label>Minimum file size (bytes, 0 unlimited)</label><input type="number" min="0" id="ar-min" value="${Number(r.minBytes)||0}"></div>
  <div class="form-field"><label>Maximum file size (bytes, 0 unlimited)</label><input type="number" min="0" id="ar-max" value="${Number(r.maxBytes)||0}"></div>
  <div class="form-field"><label>Schedule</label>${select("ar-schedule",[["manual","Manual only"],["daily","Daily"],["weekly","Weekly"],["monthly","Monthly"],["interval","Custom interval"]],r.schedule)}</div>
  <div class="form-field"><label>Custom interval (minutes)</label><input type="number" min="5" max="43200" id="ar-interval" value="${Number(r.intervalMinutes)||60}"></div>
  <label class="cross-confirm"><input type="checkbox" id="ar-enabled" ${r.enabled?"checked":""}> Enable scheduled runs (Source files are not deleted)</label>
 </div><div class="cross-notice">Rule scan supports up to 1500 files and 500 Folder. Sync, archive and backup never overwrite or auto-delete; Duplicate scans only create reports. Preview before running. </div>`,footer:'<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="ar-save">Save</button>'});
 document.getElementById("ar-save").onclick=async()=>{
  const v=id=>document.getElementById(id).value;
  const btn=document.getElementById("ar-save");btn.disabled=true;
  try{await request("/api/automation/rules",{id:r.id||"",revision:r.revision||0,name:v("ar-name"),kind:v("ar-kind"),sourceDrive:v("ar-src"),sourceDir:v("ar-sp"),targetDrive:v("ar-dst"),targetDir:v("ar-dp"),direction:v("ar-dir"),conflict:v("ar-conflict"),category:v("ar-cat"),minBytes:Number(v("ar-min")),maxBytes:Number(v("ar-max")),schedule:v("ar-schedule"),intervalMinutes:Number(v("ar-interval")),enabled:document.getElementById("ar-enabled").checked});closeModal();await show();toast("Rule saved","success");}catch(e){toast(e.message,"error");btn.disabled=false;}
 };
}
function actionsTable(actions){return actions.length?`<div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>Actions</th><th>Source</th><th>Destination</th><th>Result</th></tr></thead><tbody>${actions.map(x=>`<tr><td>${esc(x.kind)}</td><td>${esc(drive(x.source.drive))}:${esc(x.source.path)}</td><td>${esc(drive(x.targetDrive))}:${esc(x.targetPath)}</td><td>${esc(x.result||"Pending")}</td></tr>`).join("")}</tbody></table></div>`:"<p class='global-muted'>No file operations planned. </p>"}
async function preview(rule){
 try{
  openModal({title:"Generating preview",body:'<div class="dashboard-loading"><span class="spinner"></span> Scanning folders and checking hashes…</div>',footer:'<button class="btn btn-tonal" data-close-modal="1">Close</button>'});
  const p=await request("/api/automation/preview",{id:rule.id},125000);
  if(state.view!=="automation")return;
  const dup=p.duplicates||[],acts=p.actions||[];
  openModal({title:rule.name+" · Preview",wide:true,body:`<div class="cross-notice">Preview valid for 10 minutes. Source and destination are rechecked at runtime. New files only, No overwrites, No delete propagation. </div>
  <p style="margin:12px 0">${acts.length} planned file operations · ${dup.length} duplicate groups</p>${actionsTable(acts)}
  ${dup.map((g,i)=>`<div class="card" style="margin-top:10px"><b>Duplicate group ${i+1} · ${fmtBytes(g.size)} × ${g.files.length}</b><div class="form-grid"><label class="form-field">Keep<select id="dup-keep-${i}">${g.files.map((f,k)=>`<option value="${k}">${esc(drive(f.drive))}:${esc(f.path)}</option>`).join("")}</select></label><label class="form-field">Move to recycle bin<select id="dup-trash-${i}">${g.files.map((f,k)=>`<option value="${k}" ${k===1?"selected":""}>${esc(drive(f.drive))}:${esc(f.path)}</option>`).join("")}</select></label></div><button class="btn btn-sm btn-danger" data-clean="${i}">Confirm removing one copy</button></div>`).join("")}`,footer:'<button class="btn btn-tonal" data-close-modal="1">Close</button><button class="btn btn-primary" id="ar-run">Run preview</button>'});
  document.getElementById("ar-run").onclick=async()=>{if(!confirm("Run this non-overwriting plan?"))return;try{await request("/api/automation/run",{id:rule.id,token:p.token});closeModal();tab="jobs";await show();}catch(e){toast(e.message,"error")}};
  document.querySelectorAll("[data-clean]").forEach(b=>b.onclick=async()=>{const i=Number(b.dataset.clean),g=dup[i],k=Number(document.getElementById("dup-keep-"+i).value),d=Number(document.getElementById("dup-trash-"+i).value);if(k===d)return toast("Choose different files","error");if(!confirm("Move the selected local copy to recycle bin?Retained copy will be rechecked. "))return;try{await request("/api/automation/cleanup",{ruleId:rule.id,token:p.token,sha256:g.sha256,keepDrive:g.files[k].drive,keepPath:g.files[k].path,trashDrive:g.files[d].drive,trashPath:g.files[d].path,confirm:true});closeModal();toast("Moved to recycle bin","success");await show()}catch(e){toast(e.message,"error")}});
 }catch(e){closeModal();toast(e.message,"error")}
}
function snapshotModal(s){
 openModal({title:"Backup snapshots "+dt(s.created),wide:true,body:`<div class="cross-notice">Restore to a new path; Different content will not be overwritten. Health status: ${esc(s.healthy)}. </div><div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>Original file</th><th>Size</th><th></th></tr></thead><tbody>${(s.files||[]).map((f,i)=>`<tr><td>${esc(drive(f.originalDrive))}:${esc(f.originalPath)}</td><td>${fmtBytes(f.size)}</td><td><button class="btn btn-sm btn-tonal" data-restore="${i}">Restore</button></td></tr>`).join("")}</tbody></table></div>`,footer:'<button class="btn btn-tonal" data-close-modal="1">Close</button>'});
 document.querySelectorAll("[data-restore]").forEach(b=>b.onclick=()=>{const i=Number(b.dataset.restore),f=s.files[i];openModal({title:"Restore file",body:`<div class="form-field"><label>Restore to drive</label><select id="rs-drive">${options(f.originalDrive)}</select></div><div class="form-field"><label>New file path</label><input id="rs-path" value="${esc(f.originalPath+".restored")}"></div>`,footer:'<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="rs-ok">Verify and restore</button>'});document.getElementById("rs-ok").onclick=async()=>{try{await request("/api/automation/restore",{snapshotId:s.id,index:i,targetDrive:document.getElementById("rs-drive").value,targetPath:document.getElementById("rs-path").value});closeModal();toast("Restore complete","success")}catch(e){toast(e.message,"error")}}});
}
async function show(ws=document.getElementById("workspace")){
 if(state.view!=="automation")return;
 try{data=await api("/api/automation");if(state.view!=="automation")return;render(ws)}catch(e){toast(e.message,"error")}
}
function render(ws){
 const s=data.state||{},rules=s.rules||[],jobs=s.jobs||[],snaps=s.snapshots||[];
 const active=new Set(jobs.filter(x=>x.status==="running").map(x=>x.ruleId));
 const alerts=jobs.filter(x=>["failed","conflicts","interrupted"].includes(x.status)).length;
 ws.innerHTML=`<section class="global-view cd-console"><div class="dashboard-welcome"><div><h1>Automation</h1><p>Rule scheduling, Sync, Smart archive, duplicate scans and backup; No overwrites or automatic deletion by default. </p></div><button class="btn btn-primary" id="ar-new">＋ New rule</button></div>
 <div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>Automation rules</span><strong>${rules.length}</strong></div><div class="dash-activity"><span>Running</span><strong>${active.size}</strong></div><div class="dash-activity"><span>Backup snapshots</span><strong>${snaps.length}</strong></div><div class="dash-activity"><span>Alerts</span><strong>${alerts}</strong></div></div>
 ${data.storageError?'<div class="cross-notice">Automation database error, Writes stopped. </div>':""}
 <div class="cd-console-tabs"><div class="tabs">${[["rules","Rules"],["jobs","Run log / Alerts"],["snapshots","Backup and restore"]].map(([v,l])=>`<button class="tab-btn ${tab===v?"active":""}" data-atab="${v}">${l}</button>`).join("")}</div><button class="btn btn-tonal" id="ar-refresh">Refresh</button></div>
 ${tab==="rules"?rules.map((r,i)=>`<article class="card cd-console-row"><div><strong>${esc(r.name)}</strong><small>${esc(names[r.kind])} · ${r.enabled?"Enabled":"Manual only/Pause"} · Next ${dt(r.nextRun)}</small><div class="global-muted">${esc(drive(r.sourceDrive))}:${esc(r.sourceDir)} → ${esc(drive(r.targetDrive))}:${esc(r.targetDir)}</div></div><div class="cd-actions"><button class="btn btn-sm btn-primary" data-preview="${i}" ${active.has(r.id)?"disabled":""}>Preview</button><button class="btn btn-sm btn-tonal" data-edit="${i}" ${active.has(r.id)?"disabled":""}>Edit</button><button class="btn btn-sm btn-tonal" data-toggle="${i}" ${active.has(r.id)||r.schedule==="manual"?"disabled":""}>${r.enabled?"Pause":"Enable"}</button>${active.has(r.id)?`<button class="btn btn-sm btn-danger" data-cancel="${i}">Cancel task</button>`:`<button class="btn btn-sm btn-danger" data-delete="${i}">Delete rule</button>`}</div></article>`).join("")||'<div class="empty-state"><div class="ic">⚡</div><div class="title">No automation rules yet</div><div>New rule, then generate a preview. </div></div>':tab==="jobs"?jobs.map((j,i)=>`<article class="card cd-console-row"><div><strong>${esc(j.ruleName)}</strong><small>${dt(j.started)} · ${esc(statuses[j.status]||j.status)} · ${esc(window.CLOUDDECK_SYSTEM_MESSAGE(j.error||""))}</small><div class="global-muted">Copy ${j.copied} · Skip ${j.skipped} · Conflict ${j.conflicts} · Failed ${j.failed} · Duplicate group ${(j.duplicates||[]).length}</div></div><button class="btn btn-sm btn-tonal" data-job="${i}">Details</button></article>`).join("")||'<div class="empty-state">No run history</div>':snaps.map((s,i)=>`<article class="card cd-console-row"><div><strong>${dt(s.created)}</strong><small>${(s.files||[]).length} files per batch · ${esc(s.healthy)} · Verify ${dt(s.checkedAt)}</small></div><div class="cd-actions"><button class="btn btn-sm btn-primary" data-snap="${i}">Browse/Restore</button><button class="btn btn-sm btn-tonal" data-verify="${i}">Health check</button><button class="btn btn-sm btn-danger" data-rmsnap="${i}">Remove manifest</button></div></article>`).join("")||'<div class="empty-state">No successful backup snapshots</div>'}
 </section>`;
 ws.querySelector("#ar-new").onclick=()=>ruleModal();
 ws.querySelector("#ar-refresh").onclick=()=>show(ws);
 ws.querySelectorAll("[data-atab]").forEach(b=>b.onclick=()=>{tab=b.dataset.atab;render(ws)});
 const bind=(key,items,fn)=>ws.querySelectorAll("[data-"+key+"]").forEach(b=>b.onclick=async()=>{try{await fn(items[Number(b.dataset[key])],b)}catch(e){toast(e.message,"error")}});
 bind("preview",rules,preview);bind("edit",rules,ruleModal);
 bind("toggle",rules,async r=>{await request("/api/automation/rules",{...r,enabled:!r.enabled});await show()});
 bind("cancel",rules,async r=>{await request("/api/automation/cancel",{id:r.id});await show()});
 bind("delete",rules,async r=>{if(confirm("Delete rule?Backup files and history will not be deleted. ")){await api("/api/automation/rules?id="+encodeURIComponent(r.id),{method:"DELETE"});await show()}});
 bind("job",jobs,j=>openModal({title:j.ruleName+" · "+(statuses[j.status]||j.status),wide:true,body:actionsTable(j.actions||[])+`<p>${esc(window.CLOUDDECK_SYSTEM_MESSAGE(j.error||""))} · Duplicate group ${(j.duplicates||[]).length}</p>`+(j.duplicates||[]).map(g=>`<div class="card"><b>${fmtBytes(g.size)} · ${g.files.length} identical files</b>${g.files.map(f=>`<div class="global-muted">${esc(drive(f.drive))}:${esc(f.path)}</div>`).join("")}</div>`).join(""),footer:'<button class="btn btn-tonal" data-close-modal="1">Close</button>'}));
 bind("snap",snaps,snapshotModal);
 bind("verify",snaps,async(s,b)=>{b.disabled=true;b.textContent="Verifying";try{await request("/api/automation/verify",{id:s.id});await show()}finally{b.disabled=false}});
 bind("rmsnap",snaps,async s=>{if(confirm("Remove only the snapshot manifest; Backup objects will not be deleted, Restore history will be lost. Confirm?")){await request("/api/automation/remove-snapshot",{id:s.id,confirm:true});await show()}});
}
window.__CD_V18={show,snapshotModal,request};
setInterval(()=>{if(state.view==="automation"&&!runBusy&&document.getElementById("modal-backdrop").classList.contains("hidden")){runBusy=true;show().finally(()=>runBusy=false)}},5000);
})();
