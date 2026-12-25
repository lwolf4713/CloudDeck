// Run with CloudDeck Linux server binary and installed Playwright:
// CLOUDDECK_BIN=/path/to/clouddeck CHROMIUM=/usr/bin/chromium node scripts/smoke_v17.mjs
import { createRequire } from "node:module";
const {chromium}=createRequire(import.meta.url)("playwright");
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
const base=fs.mkdtempSync(path.join(os.tmpdir(),"clouddeck-ui-"));
const root=path.join(base,"data");
const secondary=path.join(base,"second");
fs.mkdirSync(secondary);
const port=18591,url="http://127.0.0.1:"+port;
const p=spawn(process.env.CLOUDDECK_BIN||"./clouddeck",["-server","-addr","127.0.0.1:"+port,"-data-dir",root],{stdio:"ignore"});
let browser;
try {
  for(let i=0;i<80;i++){
    try{if((await fetch(url)).ok)break;}catch{}
    await new Promise(r=>setTimeout(r,150));
  }
  const local=path.join(root,"MyCloudDrive");
  fs.writeFileSync(path.join(local,"sample-report.txt"),"CloudDeck v1.7 smoke test");
  fs.writeFileSync(path.join(local,"sample-clip.mp4"),"not a real media file");
  fs.writeFileSync(path.join(secondary,"sample-other.txt"),"Second drive");
  browser=await chromium.launch({headless:true,executablePath:process.env.CHROMIUM||undefined,args:["--no-sandbox"]});
  const page=await browser.newPage({viewport:{width:1450,height:900}});
  const errs=[];page.on("pageerror",e=>errs.push(e.message));
  await page.goto(url);
  await page.locator(".drive-pill").first().waitFor();
  const token=await page.locator('meta[name="clouddeck-token"]').getAttribute("content");
  const response=await fetch(url+"/api/drives",{method:"POST",headers:{Authorization:"Bearer "+token,"Content-Type":"application/json"},body:JSON.stringify({name:"测试第二盘",type:"local",rootPath:secondary})});
  assert.equal(response.status,200,await response.text());
  await page.reload();
  await page.getByRole("button",{name:"全网盘搜索"}).click();
  await page.locator("#global-q").fill("sample");
  await page.locator("#global-form button[type=submit]").click();
  await page.getByText("3 个结果").waitFor();
  console.log("global search UI OK");
  await page.getByRole("button",{name:"复制",exact:true}).first().click();
  const choices=await page.locator("#mc-drive option").count();assert.equal(choices,2);
  const source=await page.locator("#mc-drive").inputValue();
  const target=await page.locator("#mc-drive option").evaluateAll((opts,src)=>opts.find(o=>o.value!==src).value,source);
  await page.locator("#mc-drive").selectOption(target);
  await page.locator("#mc-ok").click();
  await page.locator(".transfer-toolbar").waitFor();
  await page.locator('[data-ttab="history"]').click();
  await page.getByText("跨盘复制 ·",{exact:false}).first().waitFor({timeout:12000});
  console.log("cross transfer UI OK");
  await page.getByRole("button",{name:"跨盘媒体中心"}).click();
  await page.locator("#global-category").selectOption("video");
  await page.getByText("sample-clip.mp4",{exact:true}).first().waitFor();
  console.log("media UI OK");
  await page.getByRole("button",{name:"总览仪表盘"}).click();
  await page.locator("#sys-cpu").waitFor();
  await page.waitForFunction(()=>document.querySelector("#sys-cpu")?.textContent!=="—");
  await page.screenshot({path:"/tmp/clouddeck-dashboard-smoke.png"});
  await page.getByRole("button",{name:"全网盘搜索"}).click();
  await page.getByText("个结果",{exact:false}).first().waitFor();
  await page.screenshot({path:"/tmp/clouddeck-search-smoke.png"});
  await page.setViewportSize({width:720,height:900});
  await page.locator("#btn-theme-toggle").click();
  await page.waitForTimeout(350);
  const overlap=await page.evaluate(()=>{const h=document.querySelector(".topbar").getBoundingClientRect(), w=document.querySelector("#workspace").getBoundingClientRect();return h.bottom>w.top+1||h.top<0;});
  assert.equal(overlap,false,"topbar must not overlap content");
  await page.screenshot({path:"/tmp/clouddeck-narrow-smoke.png"});
  assert.equal(errs.length,0,errs.join("\n"));
  console.log("UI_SMOKE_OK");
} finally {
  await browser?.close();
  p.kill("SIGTERM");
  await new Promise(r=>p.once("exit",r));
  fs.rmSync(base,{recursive:true,force:true});
}
