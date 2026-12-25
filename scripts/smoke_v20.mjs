import {createRequire} from "node:module";
const {chromium}=createRequire(import.meta.url)("playwright");
import assert from "node:assert/strict";
import {spawn} from "node:child_process";
import fs from "node:fs";import os from "node:os";import path from "node:path";
const base=fs.mkdtempSync(path.join(os.tmpdir(),"cd20-smoke-")),root=path.join(base,"data"),dest=path.join(base,"dest");fs.mkdirSync(dest);
const url="http://127.0.0.1:18593",portal="http://127.0.0.1:18594";
const processServer=spawn(process.env.CLOUDDECK_BIN||"./clouddeck",["-server","-addr","127.0.0.1:18593","-data-dir",root,"-platform-addr","127.0.0.1:18594","-platform-host","127.0.0.1"],{stdio:"ignore"});
let browser;const sleep=ms=>new Promise(r=>setTimeout(r,ms));
try{
 for(let i=0;i<100;i++){try{if((await fetch(url)).ok)break}catch{}await sleep(100)}
 fs.writeFileSync(path.join(root,"MyCloudDrive","sample-v20.txt"),"sample test content");
 browser=await chromium.launch({headless:true,executablePath:process.env.CHROMIUM,args:["--no-sandbox"]});
 const page=await browser.newPage({viewport:{width:1400,height:900}});page.setDefaultTimeout(12000);const errors=[];page.on("pageerror",e=>errors.push(e.message));page.on("dialog",d=>d.accept());
 await page.goto(url);await page.locator(".drive-pill").first().waitFor();
 const localToken=await page.locator('meta[name="clouddeck-token"]').getAttribute("content");
 async function api(p,body){const res=await fetch(url+p,{method:body===undefined?"GET":"POST",headers:{Authorization:"Bearer "+localToken, "Content-Type":"application/json"},body:body===undefined?undefined:JSON.stringify(body)});assert(res.ok,await res.clone().text());return res.json()}
 await api("/api/drives",{name:"目标盘",type:"local",rootPath:dest});await page.reload();await page.locator(".drive-pill").first().waitFor();
 await page.locator('[data-view="automation"]').click();await page.locator("#ar-new").click();await page.locator("#ar-name").fill("Smoke rule");await page.locator("#ar-dp").fill("/synced");await page.locator("#ar-save").click();await page.getByText("Smoke rule",{exact:true}).waitFor();
 const st=await api("/api/automation");const rule=st.state.rules.find(r=>r.name==="Smoke rule");assert(rule);
 const plan=await api("/api/automation/preview",{id:rule.id});await api("/api/automation/run",{id:rule.id,token:plan.token});
 for(let i=0;i<100;i++){if(fs.existsSync(path.join(dest,"synced","sample-v20.txt")))break;await sleep(100)}assert(fs.existsSync(path.join(dest,"synced","sample-v20.txt")));console.log("v1.8 rule creation, preview and actual sync OK");
 await page.locator('[data-view="data"]').click();await page.locator('[data-ditab="index"]').click();await page.locator("#di-drive").selectOption(rule.sourceDrive);await page.locator("#di-build").click();
 for(let i=0;i<100;i++){const d=await api("/api/data/index");if(d.drives.some(v=>v.driveId===rule.sourceDrive&&v.status==="ready"))break;await sleep(100)}
 await page.locator('[data-ditab="search"]').click();await page.locator("#di-q").fill("sample-v20");await page.locator("#di-search button[type=submit]").click();await page.getByText("sample-v20.txt",{exact:true}).waitFor();console.log("v1.9 index and search UI OK");
 await page.locator('[data-view="platform"]').click();await page.locator("#p20-new").click();await page.locator("#p20-name").fill("Smoke viewer");await page.locator('input[name="drives"]').first().check();await page.locator("#p20-create").click();await page.locator("#p20-token").waitFor();const token=await page.locator("#p20-token").inputValue();assert.equal(token.length,64);await page.locator("#p20-close").click();
 const remote=await browser.newPage({viewport:{width:420,height:880}});remote.setDefaultTimeout(12000);remote.on("pageerror",e=>errors.push(e.message));
 await remote.goto(portal);await remote.locator("#token").fill(token);await remote.locator("#loginform button").click();await remote.getByText("云存储工作台").waitFor();await remote.getByText("sample-v20.txt",{exact:true}).waitFor();assert.equal(await remote.getByRole("button",{name:"预演"}).count(),0);
 assert.equal((await fetch(portal+"/api/bootstrap")).status,404);
 await page.locator('[data-disable="0"]').click();await remote.locator("#refresh").click();await remote.locator("#login").waitFor();assert.equal(errors.length,0,errors.join("\n"));console.log("v2.0 account, remote portal, scoped search, revoke UI OK");
}finally{await browser?.close();if(processServer.exitCode===null){processServer.kill("SIGTERM");await new Promise(r=>processServer.once("exit",r))}fs.rmSync(base,{recursive:true,force:true})}
