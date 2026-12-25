import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";

const SHOT_DIR = "/workspace/cloud-drive-desktop/audit-shots";
const DATA_DIR = "/tmp/cd-audit-data";
fs.rmSync(DATA_DIR, { recursive: true, force: true });
fs.mkdirSync(path.join(DATA_DIR, "MyCloudDrive", "工作项目"), { recursive: true });
fs.mkdirSync(path.join(DATA_DIR, "MyCloudDrive", "家庭相册"), { recursive: true });
fs.mkdirSync(path.join(DATA_DIR, "MyCloudDrive", "学习资料"), { recursive: true });
fs.mkdirSync(SHOT_DIR, { recursive: true });

function makePNG(w, h, fn) {
  const raw = Buffer.alloc((w * 4 + 1) * h);
  for (let y = 0; y < h; y++) {
    raw[y * (w * 4 + 1)] = 0;
    for (let x = 0; x < w; x++) {
      const [r, g, b] = fn(x, y, w, h);
      const off = y * (w * 4 + 1) + 1 + x * 4;
      raw[off] = r; raw[off + 1] = g; raw[off + 2] = b; raw[off + 3] = 255;
    }
  }
  const crcTable = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
    crcTable[n] = c >>> 0;
  }
  function crc32(buf) {
    let c = 0xffffffff;
    for (let i = 0; i < buf.length; i++) c = crcTable[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
    return (c ^ 0xffffffff) >>> 0;
  }
  function chunk(type, data) {
    const len = Buffer.alloc(4); len.writeUInt32BE(data.length, 0);
    const t = Buffer.from(type);
    const crc = Buffer.alloc(4); crc.writeUInt32BE(crc32(Buffer.concat([t, data])), 0);
    return Buffer.concat([len, t, data, crc]);
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4);
  ihdr[8] = 8; ihdr[9] = 6;
  return Buffer.concat([
    Buffer.from([137,80,78,71,13,10,26,10]),
    chunk("IHDR", ihdr),
    chunk("IDAT", zlib.deflateSync(raw)),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

const root = path.join(DATA_DIR, "MyCloudDrive");
fs.writeFileSync(path.join(root, "雪山日落_4K.png"), makePNG(240, 160, (x, y, w, h) => [
  Math.min(255, Math.round(40 + (y / h) * 180)),
  Math.min(255, Math.round(70 + (x / w) * 110)),
  Math.min(255, Math.round(170 - (y / h) * 60)),
]));
fs.writeFileSync(path.join(root, "海滨清晨.png"), makePNG(240, 160, (x, y, w, h) => [
  Math.round(25 + (x / w) * 90),
  Math.round(150 + (y / h) * 80),
  Math.round(220 - (x / w) * 40),
]));
fs.writeFileSync(path.join(root, "家庭相册", "樱花公园.png"), makePNG(240, 160, (x, y, w, h) => [
  240,
  Math.round(155 + (y / h) * 60),
  Math.round(185 + (x / w) * 50),
]));
fs.writeFileSync(path.join(root, "家庭相册", "城市夜景.png"), makePNG(240, 160, (x, y, w, h) => [
  Math.round(20 + (x / w) * 70),
  Math.round(35 + (y / h) * 80),
  Math.round(120 + (x / w) * 100),
]));
fs.writeFileSync(path.join(root, "CloudDeck使用指南.md"), "# CloudDeck 云匣 v1.0\n\n欢迎使用 **CloudDeck** 全能网盘桌面端！\n\n## 核心特性\n- 115 官方开放平台 OAuth2 PKCE 接入\n- WebDAV (OpenList / Alist / 群晖 / 绿联 NAS)\n- S3 兼容对象存储 (Cloudflare R2 / MinIO)\n- 本地加密保险箱 (AES-256-GCM) 与文件夹自动同步\n");
fs.writeFileSync(path.join(root, "系统架构配置.json"), JSON.stringify({ app: "CloudDeck", version: "1.0", protocols: ["open115", "webdav", "s3", "local"], encryption: "AES-256-GCM" }, null, 2));
fs.writeFileSync(path.join(root, "2026年度备份.zip"), Buffer.alloc(1024 * 64, 0x50));
fs.writeFileSync(path.join(root, "项目演示录像.mp4"), Buffer.alloc(1024 * 96, 0x00));

const appProc = spawn("/tmp/clouddeck-audit", ["--server", "--addr", "127.0.0.1:18519", "--data-dir", DATA_DIR], { stdio: "ignore" });
await new Promise(r => setTimeout(r, 900));

const chrome = spawn("google-chrome", [
  "--headless=new", "--no-sandbox", "--disable-gpu",
  "--window-size=1280,800", "--remote-debugging-port=9229", "about:blank"
], { stdio: "ignore" });
await new Promise(r => setTimeout(r, 1400));

try {
  const targets = await (await fetch("http://127.0.0.1:9229/json")).json();
  const pageTarget = targets.find(t => t.type === "page");
  const ws = new WebSocket(pageTarget.webSocketUrl || pageTarget.webSocketDebuggerUrl);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });

  let seq = 1;
  const pending = new Map();
  ws.onmessage = ev => {
    const m = JSON.parse(ev.data);
    if (m.id && pending.has(m.id)) {
      const { res, rej } = pending.get(m.id);
      pending.delete(m.id);
      if (m.error) rej(new Error(m.error.message)); else res(m.result);
    }
  };
  const send = (method, params = {}) => new Promise((res, rej) => {
    const id = seq++;
    pending.set(id, { res, rej });
    ws.send(JSON.stringify({ id, method, params }));
  });
  const evalJS = async expr => {
    const r = await send("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true });
    return r?.result?.value;
  };
  const snap = async name => {
    await new Promise(r => setTimeout(r, 450));
    const { data } = await send("Page.captureScreenshot", { format: "png" });
    fs.writeFileSync(path.join(SHOT_DIR, name), Buffer.from(data, "base64"));
    console.log("Captured:", name);
  };

  await send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await send("Page.navigate", { url: "http://127.0.0.1:18519/" });
  await new Promise(r => setTimeout(r, 1800));

  await evalJS(`
    (async () => {
      const tok = document.querySelector('meta[name="clouddeck-token"]').content;
      const h = { "Authorization": "Bearer " + tok, "Content-Type": "application/json" };
      await fetch("/api/files/star", { method: "POST", headers: h, body: JSON.stringify({ driveId: "local-default", paths: ["/雪山日落_4K.png", "/CloudDeck使用指南.md"], starred: true }) });
      await fetch("/api/files/tags", { method: "POST", headers: h, body: JSON.stringify({ driveId: "local-default", paths: ["/CloudDeck使用指南.md"], tagIds: ["work"] }) });
      await fetch("/api/files/tags", { method: "POST", headers: h, body: JSON.stringify({ driveId: "local-default", paths: ["/雪山日落_4K.png"], tagIds: ["media"] }) });
      document.getElementById("btn-refresh").click();
    })()
  `);
  await new Promise(r => setTimeout(r, 500));

  await snap("01-light-grid.png");

  await evalJS(`document.querySelector('[data-mode="list"]').click()`);
  await snap("02-light-list.png");

  await evalJS(`document.querySelector('[data-view="photos"]').click()`);
  await snap("03-light-photos.png");

  await evalJS(`document.querySelector('[data-view="transfers"]').click()`);
  await snap("04-light-transfers.png");

  await evalJS(`document.querySelector('[data-view="vault"]').click()`);
  await snap("05-light-vault.png");

  await evalJS(`document.querySelector('[data-view="settings"]').click()`);
  await snap("06-light-settings.png");

  await evalJS(`document.getElementById("btn-theme-toggle").click(); document.querySelector('[data-view="files"][data-cat="all"]').click(); document.querySelector('[data-mode="grid"]').click();`);
  await new Promise(r => setTimeout(r, 900));
  await snap("07-dark-grid.png");

  await evalJS(`
    const card = document.querySelector('.file-card[data-path="/CloudDeck使用指南.md"]');
    if (card) card.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
  `);
  await new Promise(r => setTimeout(r, 500));
  await evalJS(`document.getElementById("pv-hash")?.click()`);
  await new Promise(r => setTimeout(r, 400));
  await snap("08-dark-preview.png");

  ws.close();
} finally {
  chrome.kill("SIGKILL");
  appProc.kill("SIGKILL");
}
