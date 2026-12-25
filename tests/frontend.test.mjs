import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";

test("i18n.js has complete zh-CN and en key parity", () => {
  const code = fs.readFileSync("web/i18n.js", "utf8");
  const ctx = { window: {} };
  vm.runInNewContext(code, ctx);
  const zh = Object.keys(ctx.window.CLOUDDECK_I18N["zh-CN"]).sort();
  const en = Object.keys(ctx.window.CLOUDDECK_I18N["en"]).sort();
  assert.deepEqual(zh, en, "zh-CN and en i18n keys must match");
  assert.ok(zh.length >= 20, "expected at least 20 i18n keys");
});

test("app.js parses cleanly with zero syntax errors and uses esc() for XSS safety", () => {
  const code = fs.readFileSync("web/app.js", "utf8");
  new vm.Script(code, { filename: "web/app.js" });
  assert.ok(code.includes("function esc("), "esc() XSS helper must exist");
  assert.ok(!code.includes("eval("), "must not use eval()");
});

test("index.html contains token meta placeholder and all core views", () => {
  const html = fs.readFileSync("web/index.html", "utf8");
  assert.ok(html.includes("__CLOUDDECK_TOKEN__"));
  assert.ok(html.includes('data-view="dashboard"'));
  assert.ok(html.includes('data-view="photos"'));
  assert.ok(html.includes('data-view="transfers"'));
  assert.ok(html.includes('data-view="sync"'));
  assert.ok(html.includes('data-view="vault"'));
  assert.ok(html.includes('data-view="trash"'));
  assert.ok(html.includes('data-view="settings"'));
});

test("v11.js parses cleanly with zero syntax errors and registers v1.1 views", () => {
  const code = fs.readFileSync("web/v11.js", "utf8");
  new vm.Script(code, { filename: "web/v11.js" });
  assert.ok(code.includes("window.__CD_V11"), "v11 hook must exist");
  assert.ok(code.includes("/api/player/open"), "PotPlayer launcher must exist");
  assert.ok(code.includes("renderPosterWall"), "Poster Wall renderer must exist");
});


test("v1.6 API wrapper bounds requests and preserves caller cancellation", () => {
  const code = fs.readFileSync("web/app.js", "utf8");
  assert.ok(code.includes("timeoutMs = 60000"), "API requests must have a finite default timeout");
  assert.ok(code.includes("callerSignal.addEventListener(\"abort\""), "caller abort must be forwarded");
  assert.ok(code.includes("clearTimeout(timeoutId)"), "request timeout must always be cleaned up");
  assert.ok(code.includes("请求超时"), "timeout errors must be actionable for users");
});

test("v1.6 UI includes narrow-window, keyboard-focus and reduced-motion support", () => {
  const css = fs.readFileSync("web/styles.css", "utf8");
  assert.ok(css.includes("@media (max-width: 1180px)"));
  assert.ok(css.includes("@media (max-width: 760px)"));
  assert.ok(css.includes("@media (max-width: 520px)"));
  assert.ok(css.includes(":focus-visible"));
  assert.ok(css.includes("prefers-reduced-motion: reduce"));
});


test("release metadata is aligned on v1.9", () => {
  const api = fs.readFileSync("api.go", "utf8");
  const installer = fs.readFileSync("packaging/windows/CloudDeck.iss", "utf8");
  const readme = fs.readFileSync("README.md", "utf8");
  assert.ok(api.includes('const AppVersion = "1.9"'));
  assert.ok(fs.readFileSync("web/app.js", "utf8").includes('version: "1.9"'));
  assert.ok(installer.includes('#define MyAppVersion "1.9"'));
  assert.ok(installer.includes("VersionInfoVersion=1.9.0.0"));
  assert.ok(readme.includes("github.com/lwolf4713/CloudDeck/releases"));
});


test("large file uploads use an extended request timeout", () => {
  const code = fs.readFileSync("web/app.js", "utf8");
  assert.ok(code.includes('api("/api/vault/upload", { method: "POST", body: fd, timeoutMs: 15 * 60 * 1000 })'));
  assert.ok(code.includes('api("/api/files/upload", { method: "POST", body: fd, timeoutMs: 15 * 60 * 1000 })'));
});


test("v1.6 transfer center has summary metrics and accessible progress", () => {
  const code = fs.readFileSync("web/app.js", "utf8");
  assert.ok(code.includes("transfer-stats"));
  assert.ok(code.includes('role="progressbar"'));
  assert.ok(code.includes("待处理异常"));
});


test("v1.6 dashboard view includes drive health, quota and transfer metrics", () => {
  const code = fs.readFileSync("web/app.js", "utf8");
  const css = fs.readFileSync("web/styles.css", "utf8");
  assert.ok(code.includes('api("/api/dashboard"'));
  assert.ok(code.includes("function renderDashboard()"));
  assert.ok(code.includes("连接异常"));
  assert.ok(code.includes("当前上传速度"));
  assert.ok(code.includes("updateDashboardTransferStats"));
  assert.ok(css.includes(".dashboard-drive-grid"));
  assert.ok(css.includes(".dash-health.offline"));
});

test("v1.7 discovery, queue and monitoring integration", () => {
 const code = fs.readFileSync("web/v17.js", "utf8");
 const app = fs.readFileSync("web/app.js", "utf8");
 const html = fs.readFileSync("web/index.html", "utf8");
 new vm.Script(code);
 for (const part of ["/api/search/global","/api/system/monitor","AbortController","item.driveId"]) assert.ok(code.includes(part), part);
 for(const part of ["/api/transfers/cross","confirmMove","data-tact=\"forget\"","sys-cpu"]) assert.ok(app.includes(part), part);
 assert.ok(html.includes('data-view="global"')&&html.includes('data-view="media"')&&html.includes('/v17.js'));
});

test("v1.9 all localized resources parse and have no hard-coded CJK strings", () => {
 for(const name of ["app","v11","v17","v18","v19","v20","platform"]){
  const js=fs.readFileSync("web/en-"+name+".js","utf8");
  new vm.Script(js,{filename:name});
  assert.ok(!/[\u3400-\u9fff]/u.test(js),name+" still contains untranslated source text");
 }
 const enHTML=fs.readFileSync("web/en-index.html","utf8");
 assert.ok(enHTML.includes("/en-app.js"));assert.ok(!/[\u3400-\u9fff]/u.test(enHTML));
 assert.ok(fs.readFileSync("web/en-app.js","utf8").includes("Open containing folder"));
});
