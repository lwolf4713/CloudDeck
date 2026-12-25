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
  assert.ok(code.includes("potplayer://"), "PotPlayer launcher must exist");
  assert.ok(code.includes("renderPosterWall"), "Poster Wall renderer must exist");
});
