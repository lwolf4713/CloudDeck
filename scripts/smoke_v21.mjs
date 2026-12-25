import {createRequire} from "node:module"; const {chromium}=createRequire(import.meta.url)("playwright");
import assert from "node:assert/strict"; import {spawn} from "node:child_process"; import fs from "node:fs"; import path from "node:path"; import os from "node:os";
const base=fs.mkdtempSync(path.join(os.tmpdir(),"cd21-smoke-")),root=path.join(base,"data"),dest=path.join(base,"dest"),download=path.join(base,"downloads");
fs.mkdirSync(dest);fs.mkdirSync(path.join(dest,"copied"));fs.mkdirSync(download);
const url="http://127.0.0.1:18597",portal="http://127.0.0.1:18598",sleep=ms=>new Promise(r=>setTimeout(r,ms));
const child=spawn(process.env.CLOUDDECK_BIN||"./clouddeck",["-server","-addr","127.0.0.1:18597","-data-dir",root,"-platform-addr","127.0.0.1:18598","-platform-host","127.0.0.1"],{stdio:"ignore"});
let browser;
try{
 for(let i=0;i<100;i++){try{if((await fetch(url)).ok)break}catch{}await sleep(100)}
 const local=path.join(root,"MyCloudDrive");fs.mkdirSync(path.join(local,"测试目录"));fs.writeFileSync(path.join(local,"测试目录","原始文件.txt"),"original");
 browser=await chromium.launch({headless:true,executablePath:process.env.CHROMIUM,args:["--no-sandbox"]});const page=await browser.newPage({viewport:{width:1380,height:900}});const errors=[];page.on("pageerror",e=>errors.push(e.message));page.on("dialog",d=>d.accept());page.setDefaultTimeout(12000);
 await page.goto(url);await page.locator(".drive-pill").first().waitFor();
 const token=await page.locator('meta[name="clouddeck-token"]').getAttribute("content");
 async function api(p,body){const r=await fetch(url+p,{method:body===undefined?"GET":"POST",headers:{Authorization:"Bearer "+token,"Content-Type":"application/json"},body:body===undefined?undefined:JSON.stringify(body)});assert(r.ok,await r.clone().text());return r.json()}
 async function complete(id){for(let i=0;i<100;i++){const a=await api("/api/transfers");if(a.history.some(t=>t.id===id))return;assert(!a.active.some(t=>t.id===id&&t.status==="failed"),JSON.stringify(a.active));await sleep(100)}throw Error("transfer timeout")}
 await api("/api/drives",{name:"Destination",type:"local",rootPath:dest});await page.reload();await page.locator(".drive-pill").first().waitFor();
 const state=await api("/api/bootstrap"),a=state.drives[0].id,b=state.drives[1].id;
 // Double-click card background and the folder-name single-click affordance.
 await page.locator('[data-path="/测试目录"] .card-thumb').dblclick();await page.getByText("原始文件.txt",{exact:true}).waitFor();
 await page.locator("#btn-up").click();await page.locator('[data-path="/测试目录"] .file-open-name').click();await page.getByText("原始文件.txt",{exact:true}).waitFor();
 await page.locator("#file-upload-input").setInputFiles({name:"new-upload.txt",mimeType:"text/plain",buffer:Buffer.from("upload from browser")});
 let rec;for(let i=0;i<100;i++){const t=await api("/api/transfers");rec=t.history.find(x=>x.fileName==="new-upload.txt");if(rec)break;await sleep(100)}assert(rec);assert(fs.existsSync(path.join(local,"测试目录","new-upload.txt")));
 await page.locator('[data-view="transfers"]').click();await page.locator('[data-ttab="history"]').click();await page.getByRole("button",{name:"打开所在文件夹",exact:true}).first().waitFor();
 // Keep a concrete DOM reference over two poll periods; unchanged history cannot be rerendered.
 const marker=await page.locator(".transfer-row").first().evaluate(el=>{el.dataset.marker="stable";return true});await sleep(3300);assert.equal(await page.locator('.transfer-row[data-marker="stable"]').count(),1);
 await page.getByRole("button",{name:"打开所在文件夹",exact:true}).first().click();await page.locator('[data-path="/测试目录/new-upload.txt"]').waitFor();assert.equal(await page.locator('[data-path="/测试目录/new-upload.txt"].located-file').count(),1);
 // Cross-drive completed record opens destination, not the source.
 let x=await api("/api/transfers/cross",{driveId:a,targetDriveId:b,paths:["/测试目录/new-upload.txt"],targetDir:"/copied",move:false});await complete(x.transfers[0].id);
 await page.locator('[data-view="transfers"]').click();await page.locator('[data-ttab="history"]').click();
 let row=page.locator(".transfer-row").filter({hasText:"跨盘复制"});await row.getByRole("button",{name:"打开所在文件夹",exact:true}).click();await page.locator('[data-path="/copied/new-upload.txt"]').waitFor();assert.equal(await page.locator('.drive-pill.active').getAttribute("data-drive-id"),b);await page.locator('[data-tree-path="/copied"]').waitFor();assert.equal(await page.locator('[data-tree-path="/测试目录"]').count(),0);
 // Headless local download returns the actual directory, with a safe copy fallback.
 x=await api("/api/transfers/download",{driveId:b,paths:["/copied/new-upload.txt"],localDir:download});await complete(x.transfers[0].id);
 await page.locator('[data-view="transfers"]').click();await page.locator('[data-ttab="history"]').click();
 row=page.locator(".transfer-row").filter({hasText:download});await row.getByRole("button",{name:"打开所在文件夹",exact:true}).click();await page.locator("#transfer-copy-path").waitFor();assert.equal(await page.locator("#transfer-copy-path").inputValue(),download);await page.locator('[data-close-modal="1"]').first().click();
 console.log("folder open, upload, cross-drive destination, local download path, stable polling OK");
 // Settings language switch reloads the actual locale, not just sidebar.
 await page.locator('[data-view="settings"]').click();await page.locator("#st-lang").selectOption("en");await Promise.all([page.waitForNavigation(),page.locator("#st-save").click()]);await page.locator(".drive-pill").first().waitFor();assert.equal(await page.locator("html").getAttribute("lang"),"en");assert.equal(await page.locator("#brand-version").innerText(),"v1.9");
 await page.locator("#advanced-nav > summary").click();
 const checks=[["dashboard","Storage overview"],["transfers","Transfers"],["automation","Automation"],["data","Data center"],["platform","Platform"],["sync","Local folder sync and backup"],["vault","Initialize encrypted vault"],["trash","Recycle bin"],["duplicates","Find and clean duplicates"],["organizer","Organize and batch export"],["global","Search all drives"],["media","Media center"],["settings","Settings"]];
 for(const [view,label] of checks){await page.locator('[data-view="'+view+'"]').first().click();await page.locator("#workspace").getByText(label,{exact:false}).first().waitFor();const txt=await page.locator("#workspace").innerText();assert(!/[\u3400-\u9fff]/u.test(txt.replaceAll("本地云匣空间","").replaceAll("本地云盘","").replaceAll("本地网盘","").replaceAll("测试目录","").replaceAll("原始文件.txt","")),"unexpected Chinese on "+view+": "+txt)}
 await page.locator('[data-view="transfers"]').click();await page.locator('[data-ttab="history"]').click();await page.getByRole("button",{name:"Open containing folder",exact:true}).first().waitFor();
 await page.locator('[data-drive-id="'+a+'"]').click();await page.locator('[data-path="/测试目录"] .file-open-name').click();await page.getByText("原始文件.txt",{exact:true}).waitFor();
 const rem=await browser.newPage();await rem.goto(portal+"/?lang=en");await rem.getByText("Access your cloud storage",{exact:true}).waitFor();
 await page.locator('[data-view="settings"]').click();await page.locator("#st-lang").selectOption("zh-CN");await Promise.all([page.waitForNavigation(),page.locator("#st-save").click()]);await page.locator(".drive-pill").first().waitFor();assert.equal(await page.locator("html").getAttribute("lang"),"zh-CN");assert.equal(errors.length,0,errors.join("\n"));console.log("English pages, persistent locale, remote portal, switch back OK");
 // Open About directly from version, verify owner contact and settings persistence.
 await page.locator("#brand-version").click();await page.locator("#st-updates[open]").waitFor();
 assert.equal(await page.locator('a[href="mailto:WOLFF@muse.ai"]').innerText(),"WOLFF@muse.ai");
 await page.locator("#st-playback > summary").click();await page.locator("#st-video").selectOption("vlc");await page.locator("#st-audio").selectOption("vlc");await page.locator("#st-image").selectOption("qview");await page.locator("#st-save").click();
 let saved=await api("/api/settings");assert.equal(saved.videoPlayer,"vlc");assert.equal(saved.audioPlayer,"vlc");assert.equal(saved.imageViewer,"qview");
 await page.route("**/api/update/check",route=>route.fulfill({json:{current:"1.9",latest:"v1.10",available:true,url:"https://github.com/lwolf4713/CloudDeck/releases",source:"github"}}));
 await page.locator("#st-check-update").click();await page.locator("#st-update-download").waitFor();assert((await page.locator("#st-update-result").innerText()).includes("v2.2.0"));
 // Actual folder copy and download preserve nested content.
 fs.mkdirSync(path.join(local,"tree","empty"),{recursive:true});fs.mkdirSync(path.join(local,"tree","nested"),{recursive:true});fs.writeFileSync(path.join(local,"tree","nested","x.txt"),"x");
 x=await api("/api/transfers/cross",{driveId:a,targetDriveId:b,paths:["/tree"],targetDir:"/copied",move:false});await complete(x.transfers[0].id);
 x=await api("/api/transfers/download",{driveId:b,paths:["/copied/tree"],localDir:download});await complete(x.transfers[0].id);assert.equal(fs.readFileSync(path.join(download,"tree","nested","x.txt"),"utf8"),"x");assert(fs.statSync(path.join(download,"tree","empty")).isDirectory());
 // Check large folder pagination instead of rendering every card.
 for(let i=0;i<150;i++)fs.writeFileSync(path.join(local,"fixture-"+i+".txt"),"x");
 await page.locator('[data-drive-id="'+a+'"]').click();await page.locator("#file-next").waitFor();assert.equal(await page.locator(".file-card").count(),120);await page.locator("#file-next").click();assert(await page.locator(".file-card").count()<120);
 assert.equal(errors.length,0,errors.join("\n"));console.log("Version, About, persisted media preferences, update flow, recursive transfer and pagination OK");
}finally{await browser?.close();if(child.exitCode===null){child.kill("SIGTERM");await new Promise(r=>child.once("exit",r))}fs.rmSync(base,{recursive:true,force:true})}
