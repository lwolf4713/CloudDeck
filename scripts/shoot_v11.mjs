import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";

const SHOT_DIR = "/workspace/cloud-drive-desktop/audit-shots-v11";
const DATA_DIR = "/tmp/cd-audit-v11";
fs.rmSync(DATA_DIR, { recursive: true, force: true });
fs.rmSync(SHOT_DIR, { recursive: true, force: true });
fs.mkdirSync(SHOT_DIR, { recursive: true });

const root = path.join(DATA_DIR, "MyCloudDrive");
fs.mkdirSync(path.join(root, "影视收藏", "星际穿越 (2014)"), { recursive: true });
fs.mkdirSync(path.join(root, "影视收藏", "沙丘2 (2024)"), { recursive: true });
fs.mkdirSync(path.join(root, "影视收藏", "繁花 S01"), { recursive: true });
fs.mkdirSync(path.join(root, "重复备份A"), { recursive: true });
fs.mkdirSync(path.join(root, "重复备份B"), { recursive: true });
fs.mkdirSync(path.join(root, "待清理空目录", "嵌套空目录"), { recursive: true });
fs.mkdirSync(path.join(root, "单文件套娃目录"), { recursive: true });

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

// Seed rich 4K/HDR media + posters + NFOs at root AND inside 影视收藏
const posterBlue = makePNG(240, 340, (x, y, w, h) => [
  Math.min(255, Math.round(18 + (x / w) * 45)),
  Math.min(255, Math.round(45 + (y / h) * 95)),
  Math.min(255, Math.round(110 + (y / h) * 120)),
]);
const posterGold = makePNG(240, 340, (x, y, w, h) => [
  Math.min(255, Math.round(180 + (y / h) * 65)),
  Math.min(255, Math.round(105 + (x / w) * 75)),
  Math.min(255, Math.round(35 + (y / h) * 40)),
]);
const posterNeon = makePNG(240, 340, (x, y, w, h) => [
  Math.min(255, Math.round(135 + (x / w) * 95)),
  Math.min(255, Math.round(35 + (y / h) * 65)),
  Math.min(255, Math.round(160 + (y / h) * 70)),
]);

fs.writeFileSync(path.join(root, "影视收藏", "星际穿越 (2014)", "poster.png"), posterBlue);
fs.writeFileSync(path.join(root, "影视收藏", "星际穿越 (2014)", "movie.nfo"), "<movie><title>星际穿越</title><year>2014</year><rating>9.4</rating><plot>穿越虫洞寻找人类新家园</plot><genre>科幻</genre></movie>");
fs.writeFileSync(path.join(root, "影视收藏", "星际穿越 (2014)", "Interstellar.2014.2160p.BluRay.HDR.HEVC.中字.mp4"), Buffer.alloc(1024 * 420, 0x11));
fs.writeFileSync(path.join(root, "影视收藏", "星际穿越 (2014)", "Interstellar.2014.中字.srt"), "1\n00:00:01,000 --> 00:00:05,000\n不要温和地走进那个良夜\n");

fs.writeFileSync(path.join(root, "影视收藏", "沙丘2 (2024)", "poster.png"), posterGold);
fs.writeFileSync(path.join(root, "影视收藏", "沙丘2 (2024)", "movie.nfo"), "<movie><title>沙丘2</title><year>2024</year><rating>8.8</rating><plot>保罗·厄崔迪与弗雷曼人联手</plot><genre>科幻</genre></movie>");
fs.writeFileSync(path.join(root, "影视收藏", "沙丘2 (2024)", "Dune.Part.Two.2024.4K.DV.REMUX.中字.mp4"), Buffer.alloc(1024 * 510, 0x22));

fs.writeFileSync(path.join(root, "影视收藏", "繁花 S01", "poster.png"), posterNeon);
fs.writeFileSync(path.join(root, "影视收藏", "繁花 S01", "Blossoms.Shanghai.2024.S01E01.1080p.HEVC.中字.mp4"), Buffer.alloc(1024 * 260, 0x33));

// Root media files for instant poster wall showcase
fs.writeFileSync(path.join(root, "Interstellar.2014.2160p.HDR.HEVC.中字.mp4"), Buffer.alloc(1024 * 320, 0x44));
fs.writeFileSync(path.join(root, "Interstellar.2014.2160p.HDR.HEVC.中字.nfo"), "<movie><title>星际穿越</title><year>2014</year><rating>9.4</rating></movie>");
fs.writeFileSync(path.join(root, "Dune.2024.4K.DV.BluRay.中字.mkv"), Buffer.alloc(1024 * 280, 0x55));
fs.writeFileSync(path.join(root, "Blossoms.2024.S01E01.1080p.HEVC.中字.mp4"), Buffer.alloc(1024 * 190, 0x66));
fs.writeFileSync(path.join(root, "CloudDeck_v1.1_指南.md"), "# CloudDeck 云匣 v1.1\n\n参考 115 在线版第三方插件深度升级！\n");

// Duplicate files across 重复备份A & 重复备份B
const dupBuf1 = Buffer.alloc(1024 * 380, 0x7a);
const dupBuf2 = Buffer.alloc(1024 * 145, 0x5c);
fs.writeFileSync(path.join(root, "重复备份A", "2026项目归档_副本1.zip"), dupBuf1);
fs.writeFileSync(path.join(root, "重复备份B", "2026项目归档_副本2.zip"), dupBuf1);
fs.writeFileSync(path.join(root, "重复备份A", "设计规范终稿.pdf"), dupBuf2);
fs.writeFileSync(path.join(root, "重复备份B", "设计规范终稿_copy.pdf"), dupBuf2);

// Single-file subfolder for Flatten demo
fs.writeFileSync(path.join(root, "单文件套娃目录", "年度总结PPT.pptx"), Buffer.alloc(1024 * 90, 0x42));

const appProc = spawn("/tmp/clouddeck-v11", ["--server", "--addr", "127.0.0.1:18521", "--data-dir", DATA_DIR], { stdio: "ignore" });
await new Promise(r => setTimeout(r, 900));

const chrome = spawn("google-chrome", [
  "--headless=new", "--no-sandbox", "--disable-gpu",
  "--window-size=1280,800", "--remote-debugging-port=9231", "about:blank"
], { stdio: "ignore" });
await new Promise(r => setTimeout(r, 1400));

const jsErrors = [];
try {
  const targets = await (await fetch("http://127.0.0.1:9231/json")).json();
  const pageTarget = targets.find(t => t.type === "page");
  const ws = new WebSocket(pageTarget.webSocketUrl || pageTarget.webSocketDebuggerUrl);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });

  let seq = 1;
  const pending = new Map();
  ws.onmessage = ev => {
    const m = JSON.parse(ev.data);
    if (m.method === "Runtime.exceptionThrown") {
      jsErrors.push(m.params?.exceptionDetails?.text || "unknown js error");
    }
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
    await new Promise(r => setTimeout(r, 550));
    const { data } = await send("Page.captureScreenshot", { format: "png" });
    fs.writeFileSync(path.join(SHOT_DIR, name), Buffer.from(data, "base64"));
    console.log("Captured:", name);
  };

  await send("Runtime.enable");
  await send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await send("Page.navigate", { url: "http://127.0.0.1:18521/" });
  await new Promise(r => setTimeout(r, 1700));

  // 1. Main File Manager with Folder Tree (Light)
  await snap("v11-01-main-tree-light.png");

  // 2. Poster Wall inside /影视收藏 (Light)
  await evalJS(`
    const card = document.querySelector('.file-card[data-path="/影视收藏"]');
    if (card) card.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
  `);
  await new Promise(r => setTimeout(r, 500));
  await evalJS(`document.querySelector('[data-mode="poster"]')?.click()`);
  await new Promise(r => setTimeout(r, 600));
  await snap("v11-02-poster-wall-light.png");

  // 3. Poster Wall in Dark mode
  await evalJS(`document.getElementById("btn-theme-toggle").click()`);
  await new Promise(r => setTimeout(r, 400));
  await snap("v11-03-poster-wall-dark.png");

  // Switch back to Light for tools screenshots
  await evalJS(`document.getElementById("btn-theme-toggle").click()`);
  await new Promise(r => setTimeout(r, 300));

  // 4. Duplicate File Finder (click nav + trigger scan)
  await evalJS(`document.querySelector('[data-view="duplicates"]')?.click()`);
  await new Promise(r => setTimeout(r, 300));
  await evalJS(`document.getElementById("btn-dup-scan")?.click()`);
  await new Promise(r => setTimeout(r, 700));
  await snap("v11-04-duplicates.png");

  // 5. Storage Space Analyzer
  await evalJS(`document.querySelector('[data-view="storage"]')?.click()`);
  await new Promise(r => setTimeout(r, 700));
  await snap("v11-05-storage.png");

  // 6. Organizer & Batch Export (run dry-run preview on Empty Folders)
  await evalJS(`document.querySelector('[data-view="organizer"]')?.click()`);
  await new Promise(r => setTimeout(r, 300));
  await evalJS(`(() => { const inp = document.getElementById("org-empty-path"); if (inp) inp.value = "/"; document.getElementById("btn-empty-dry")?.click(); })()`);
  await new Promise(r => setTimeout(r, 600));
  await snap("v11-06-organizer.png");

  console.log("JS_ERRORS:", JSON.stringify(jsErrors));
  ws.close();
} finally {
  chrome.kill("SIGKILL");
  appProc.kill("SIGKILL");
}
