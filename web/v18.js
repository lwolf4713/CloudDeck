(()=>{
"use strict";
const cd=window.__CD,{state,esc,api,toast,fmtDate,fmtBytes,openModal,closeModal}=cd;
const names={sync:"跨盘同步",archive:"智能归档（复制）",backup:"增量备份",duplicates:"跨盘查重",cleanup:"清理重复文件"};
const statuses={running:"运行中",completed:"已完成",conflicts:"有冲突",failed:"失败",interrupted:"已中断",canceled:"已取消"};
const dt=x=>!x||x.startsWith("0001")?"—":fmtDate(x);
const drive=id=>state.drives.find(d=>d.id===id)?.name||id;
const options=(current,filter=()=>true)=>state.drives.filter(filter).map(d=>`<option value="${esc(d.id)}" ${d.id===current?"selected":""}>${esc(d.name)} · ${esc(d.type)}</option>`).join("");
let tab="rules",data=null,runBusy=false;
const request=(url,json,timeoutMs=120000)=>api(url,{method:"POST",json,timeoutMs});
function ruleModal(rule){
 const r=rule||{name:"",kind:"sync",sourceDrive:state.activeDriveId,sourceDir:"/",targetDrive:state.drives.find(d=>d.id!==state.activeDriveId)?.id||state.activeDriveId,targetDir:"/Backup",direction:"oneway",conflict:"skip",category:"all",minBytes:0,maxBytes:0,schedule:"manual",intervalMinutes:60,enabled:false};
 const select=(id,items,val)=>`<select id="${id}">${items.map(([v,l])=>`<option value="${v}" ${v===val?"selected":""}>${l}</option>`).join("")}</select>`;
 openModal({title:rule?"编辑自动化规则":"新建自动化规则",wide:true,body:`<div class="form-grid">
  <div class="form-field"><label for="ar-name">规则名称</label><input id="ar-name" value="${esc(r.name)}" maxlength="80"></div>
  <div class="form-field"><label>规则类型</label>${select("ar-kind",Object.entries(names).filter(([v])=>v!=="cleanup"),r.kind)}</div>
  <div class="form-field"><label>源网盘</label><select id="ar-src">${options(r.sourceDrive)}</select></div><div class="form-field"><label>源文件夹</label><input id="ar-sp" value="${esc(r.sourceDir)}"></div>
  <div class="form-field"><label>第二/目标网盘</label><select id="ar-dst">${options(r.targetDrive)}</select></div><div class="form-field"><label>目标文件夹</label><input id="ar-dp" value="${esc(r.targetDir)}"></div>
  <div class="form-field"><label>同步方向（同步有效）</label>${select("ar-dir",[["oneway","单向"],["twoway","双向"]],r.direction)}</div>
  <div class="form-field"><label>冲突处理</label>${select("ar-conflict",[["skip","跳过并保留"],["keep_both","保留冲突副本"]],r.conflict)}</div>
  <div class="form-field"><label>文件分类</label>${select("ar-cat",[["all","所有"],["image","图片"],["video","视频"],["audio","音频"],["doc","文档"],["archive","压缩包"],["other","其他"]],r.category)}</div>
  <div class="form-field"><label>最小文件大小（字节，0 不限）</label><input type="number" min="0" id="ar-min" value="${Number(r.minBytes)||0}"></div>
  <div class="form-field"><label>最大文件大小（字节，0 不限）</label><input type="number" min="0" id="ar-max" value="${Number(r.maxBytes)||0}"></div>
  <div class="form-field"><label>执行周期</label>${select("ar-schedule",[["manual","仅手动"],["daily","每日"],["weekly","每周"],["monthly","每月"],["interval","自定义间隔"]],r.schedule)}</div>
  <div class="form-field"><label>自定义间隔（分钟）</label><input type="number" min="5" max="43200" id="ar-interval" value="${Number(r.intervalMinutes)||60}"></div>
  <label class="cross-confirm"><input type="checkbox" id="ar-enabled" ${r.enabled?"checked":""}> 启用定时执行（不会删除源文件）</label>
 </div><div class="cross-notice">规则扫描最多 1500 文件及 500 目录。同步、归档及备份均禁止覆盖和自动删除；查重仅产生报告。建议先预演。</div>`,footer:'<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="ar-save">保存</button>'});
 document.getElementById("ar-save").onclick=async()=>{
  const v=id=>document.getElementById(id).value;
  const btn=document.getElementById("ar-save");btn.disabled=true;
  try{await request("/api/automation/rules",{id:r.id||"",revision:r.revision||0,name:v("ar-name"),kind:v("ar-kind"),sourceDrive:v("ar-src"),sourceDir:v("ar-sp"),targetDrive:v("ar-dst"),targetDir:v("ar-dp"),direction:v("ar-dir"),conflict:v("ar-conflict"),category:v("ar-cat"),minBytes:Number(v("ar-min")),maxBytes:Number(v("ar-max")),schedule:v("ar-schedule"),intervalMinutes:Number(v("ar-interval")),enabled:document.getElementById("ar-enabled").checked});closeModal();await show();toast("规则已保存","success");}catch(e){toast(e.message,"error");btn.disabled=false;}
 };
}
function actionsTable(actions){return actions.length?`<div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>操作</th><th>源</th><th>目标</th><th>结果</th></tr></thead><tbody>${actions.map(x=>`<tr><td>${esc(x.kind)}</td><td>${esc(drive(x.source.drive))}:${esc(x.source.path)}</td><td>${esc(drive(x.targetDrive))}:${esc(x.targetPath)}</td><td>${esc(x.result||"待执行")}</td></tr>`).join("")}</tbody></table></div>`:"<p class='global-muted'>没有文件操作。</p>"}
async function preview(rule){
 try{
  openModal({title:"正在生成预演",body:'<div class="dashboard-loading"><span class="spinner"></span> 正在扫描目录与验证哈希…</div>',footer:'<button class="btn btn-tonal" data-close-modal="1">关闭</button>'});
  const p=await request("/api/automation/preview",{id:rule.id},125000);
  if(state.view!=="automation")return;
  const dup=p.duplicates||[],acts=p.actions||[];
  openModal({title:rule.name+" · 预演",wide:true,body:`<div class="cross-notice">预演有效 10 分钟。运行时重新验证源和目标。仅新增文件，不覆盖、不传播删除。</div>
  <p style="margin:12px 0">${acts.length} 个文件计划 · ${dup.length} 组重复文件</p>${actionsTable(acts)}
  ${dup.map((g,i)=>`<div class="card" style="margin-top:10px"><b>重复组 ${i+1} · ${fmtBytes(g.size)} × ${g.files.length}</b><div class="form-grid"><label class="form-field">保留<select id="dup-keep-${i}">${g.files.map((f,k)=>`<option value="${k}">${esc(drive(f.drive))}:${esc(f.path)}</option>`).join("")}</select></label><label class="form-field">移入回收站<select id="dup-trash-${i}">${g.files.map((f,k)=>`<option value="${k}" ${k===1?"selected":""}>${esc(drive(f.drive))}:${esc(f.path)}</option>`).join("")}</select></label></div><button class="btn btn-sm btn-danger" data-clean="${i}">确认清理一个副本</button></div>`).join("")}`,footer:'<button class="btn btn-tonal" data-close-modal="1">关闭</button><button class="btn btn-primary" id="ar-run">执行预演</button>'});
  document.getElementById("ar-run").onclick=async()=>{if(!confirm("确认执行本次非覆盖预演？"))return;try{await request("/api/automation/run",{id:rule.id,token:p.token});closeModal();tab="jobs";await show();}catch(e){toast(e.message,"error")}};
  document.querySelectorAll("[data-clean]").forEach(b=>b.onclick=async()=>{const i=Number(b.dataset.clean),g=dup[i],k=Number(document.getElementById("dup-keep-"+i).value),d=Number(document.getElementById("dup-trash-"+i).value);if(k===d)return toast("请选不同文件","error");if(!confirm("将选定本地副本移入回收站？保留文件会重新校验。"))return;try{await request("/api/automation/cleanup",{ruleId:rule.id,token:p.token,sha256:g.sha256,keepDrive:g.files[k].drive,keepPath:g.files[k].path,trashDrive:g.files[d].drive,trashPath:g.files[d].path,confirm:true});closeModal();toast("已移入回收站","success");await show()}catch(e){toast(e.message,"error")}});
 }catch(e){closeModal();toast(e.message,"error")}
}
function snapshotModal(s){
 openModal({title:"备份快照 "+dt(s.created),wide:true,body:`<div class="cross-notice">恢复到新文件路径；不会覆盖不同内容。健康状态：${esc(s.healthy)}。</div><div class="cd-table-scroll"><table class="file-table compact"><thead><tr><th>原文件</th><th>大小</th><th></th></tr></thead><tbody>${(s.files||[]).map((f,i)=>`<tr><td>${esc(drive(f.originalDrive))}:${esc(f.originalPath)}</td><td>${fmtBytes(f.size)}</td><td><button class="btn btn-sm btn-tonal" data-restore="${i}">恢复</button></td></tr>`).join("")}</tbody></table></div>`,footer:'<button class="btn btn-tonal" data-close-modal="1">关闭</button>'});
 document.querySelectorAll("[data-restore]").forEach(b=>b.onclick=()=>{const i=Number(b.dataset.restore),f=s.files[i];openModal({title:"恢复文件",body:`<div class="form-field"><label>恢复至网盘</label><select id="rs-drive">${options(f.originalDrive)}</select></div><div class="form-field"><label>新文件路径</label><input id="rs-path" value="${esc(f.originalPath+".restored")}"></div>`,footer:'<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="rs-ok">验证并恢复</button>'});document.getElementById("rs-ok").onclick=async()=>{try{await request("/api/automation/restore",{snapshotId:s.id,index:i,targetDrive:document.getElementById("rs-drive").value,targetPath:document.getElementById("rs-path").value});closeModal();toast("恢复完成","success")}catch(e){toast(e.message,"error")}}});
}
async function show(ws=document.getElementById("workspace")){
 if(state.view!=="automation")return;
 try{data=await api("/api/automation");if(state.view!=="automation")return;render(ws)}catch(e){toast(e.message,"error")}
}
function render(ws){
 const s=data.state||{},rules=s.rules||[],jobs=s.jobs||[],snaps=s.snapshots||[];
 const active=new Set(jobs.filter(x=>x.status==="running").map(x=>x.ruleId));
 const alerts=jobs.filter(x=>["failed","conflicts","interrupted"].includes(x.status)).length;
 ws.innerHTML=`<section class="global-view cd-console"><div class="dashboard-welcome"><div><h1>自动化中心</h1><p>规则调度、同步、智能归档、查重与备份；默认禁止覆盖与自动删除。</p></div><button class="btn btn-primary" id="ar-new">＋ 新建规则</button></div>
 <div class="dash-activity-grid cd-console-metrics"><div class="dash-activity"><span>自动化规则</span><strong>${rules.length}</strong></div><div class="dash-activity"><span>运行中</span><strong>${active.size}</strong></div><div class="dash-activity"><span>备份快照</span><strong>${snaps.length}</strong></div><div class="dash-activity"><span>异常记录</span><strong>${alerts}</strong></div></div>
 ${data.storageError?'<div class="cross-notice">自动化数据库异常，已停止写入。</div>':""}
 <div class="cd-console-tabs"><div class="tabs">${[["rules","规则"],["jobs","运行日志 / 告警"],["snapshots","备份与恢复"]].map(([v,l])=>`<button class="tab-btn ${tab===v?"active":""}" data-atab="${v}">${l}</button>`).join("")}</div><button class="btn btn-tonal" id="ar-refresh">刷新</button></div>
 ${tab==="rules"?rules.map((r,i)=>`<article class="card cd-console-row"><div><strong>${esc(r.name)}</strong><small>${esc(names[r.kind])} · ${r.enabled?"已启用":"仅手动/暂停"} · 下次 ${dt(r.nextRun)}</small><div class="global-muted">${esc(drive(r.sourceDrive))}:${esc(r.sourceDir)} → ${esc(drive(r.targetDrive))}:${esc(r.targetDir)}</div></div><div class="cd-actions"><button class="btn btn-sm btn-primary" data-preview="${i}" ${active.has(r.id)?"disabled":""}>预演</button><button class="btn btn-sm btn-tonal" data-edit="${i}" ${active.has(r.id)?"disabled":""}>编辑</button><button class="btn btn-sm btn-tonal" data-toggle="${i}" ${active.has(r.id)||r.schedule==="manual"?"disabled":""}>${r.enabled?"暂停":"启用"}</button>${active.has(r.id)?`<button class="btn btn-sm btn-danger" data-cancel="${i}">取消任务</button>`:`<button class="btn btn-sm btn-danger" data-delete="${i}">删除规则</button>`}</div></article>`).join("")||'<div class="empty-state"><div class="ic">⚡</div><div class="title">还没有自动化规则</div><div>新建规则，然后生成预演。</div></div>':tab==="jobs"?jobs.map((j,i)=>`<article class="card cd-console-row"><div><strong>${esc(j.ruleName)}</strong><small>${dt(j.started)} · ${esc(statuses[j.status]||j.status)} · ${esc(window.CLOUDDECK_SYSTEM_MESSAGE(j.error||""))}</small><div class="global-muted">复制 ${j.copied} · 跳过 ${j.skipped} · 冲突 ${j.conflicts} · 失败 ${j.failed} · 重复组 ${(j.duplicates||[]).length}</div></div><button class="btn btn-sm btn-tonal" data-job="${i}">详情</button></article>`).join("")||'<div class="empty-state">暂无运行记录</div>':snaps.map((s,i)=>`<article class="card cd-console-row"><div><strong>${dt(s.created)}</strong><small>${(s.files||[]).length} 个文件 · ${esc(s.healthy)} · 校验 ${dt(s.checkedAt)}</small></div><div class="cd-actions"><button class="btn btn-sm btn-primary" data-snap="${i}">浏览/恢复</button><button class="btn btn-sm btn-tonal" data-verify="${i}">健康检查</button><button class="btn btn-sm btn-danger" data-rmsnap="${i}">移除清单</button></div></article>`).join("")||'<div class="empty-state">暂无成功备份快照</div>'}
 </section>`;
 ws.querySelector("#ar-new").onclick=()=>ruleModal();
 ws.querySelector("#ar-refresh").onclick=()=>show(ws);
 ws.querySelectorAll("[data-atab]").forEach(b=>b.onclick=()=>{tab=b.dataset.atab;render(ws)});
 const bind=(key,items,fn)=>ws.querySelectorAll("[data-"+key+"]").forEach(b=>b.onclick=async()=>{try{await fn(items[Number(b.dataset[key])],b)}catch(e){toast(e.message,"error")}});
 bind("preview",rules,preview);bind("edit",rules,ruleModal);
 bind("toggle",rules,async r=>{await request("/api/automation/rules",{...r,enabled:!r.enabled});await show()});
 bind("cancel",rules,async r=>{await request("/api/automation/cancel",{id:r.id});await show()});
 bind("delete",rules,async r=>{if(confirm("删除规则？不会删除备份数据或历史。")){await api("/api/automation/rules?id="+encodeURIComponent(r.id),{method:"DELETE"});await show()}});
 bind("job",jobs,j=>openModal({title:j.ruleName+" · "+(statuses[j.status]||j.status),wide:true,body:actionsTable(j.actions||[])+`<p>${esc(window.CLOUDDECK_SYSTEM_MESSAGE(j.error||""))} · 重复组 ${(j.duplicates||[]).length}</p>`+(j.duplicates||[]).map(g=>`<div class="card"><b>${fmtBytes(g.size)} · ${g.files.length} 个相同文件</b>${g.files.map(f=>`<div class="global-muted">${esc(drive(f.drive))}:${esc(f.path)}</div>`).join("")}</div>`).join(""),footer:'<button class="btn btn-tonal" data-close-modal="1">关闭</button>'}));
 bind("snap",snaps,snapshotModal);
 bind("verify",snaps,async(s,b)=>{b.disabled=true;b.textContent="校验中";try{await request("/api/automation/verify",{id:s.id});await show()}finally{b.disabled=false}});
 bind("rmsnap",snaps,async s=>{if(confirm("仅移除快照清单；备份对象不会被删除，恢复记录将丢失。确认？")){await request("/api/automation/remove-snapshot",{id:s.id,confirm:true});await show()}});
}
window.__CD_V18={show,snapshotModal,request};
setInterval(()=>{if(state.view==="automation"&&!runBusy&&document.getElementById("modal-backdrop").classList.contains("hidden")){runBusy=true;show().finally(()=>runBusy=false)}},5000);
})();
