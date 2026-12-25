import fs from "node:fs";
import zlib from "node:zlib";

// Generate a crisp 256x256 CloudDeck rounded-square blue-indigo cloud icon PNG
const W = 256, H = 256;
const raw = Buffer.alloc((W * 4 + 1) * H);

function insideRoundedRect(x, y, r) {
  const cx = Math.min(Math.max(x, r), W - 1 - r);
  const cy = Math.min(Math.max(y, r), H - 1 - r);
  const dx = x - cx, dy = y - cy;
  return dx * dx + dy * dy <= r * r;
}

function insideCloud(x, y) {
  const c1 = (x - 102) ** 2 + (y - 122) ** 2 <= 42 ** 2;
  const c2 = (x - 148) ** 2 + (y - 114) ** 2 <= 48 ** 2;
  const c3 = (x - 180) ** 2 + (y - 144) ** 2 <= 30 ** 2;
  const c4 = (x - 82) ** 2 + (y - 148) ** 2 <= 28 ** 2;
  const base = x >= 80 && x <= 182 && y >= 134 && y <= 174;
  return c1 || c2 || c3 || c4 || base;
}

function insideDeckBar(x, y) {
  return x >= 92 && x <= 164 && y >= 186 && y <= 200;
}

for (let y = 0; y < H; y++) {
  raw[y * (W * 4 + 1)] = 0;
  for (let x = 0; x < W; x++) {
    const off = y * (W * 4 + 1) + 1 + x * 4;
    if (!insideRoundedRect(x, y, 54)) {
      raw[off] = 0; raw[off + 1] = 0; raw[off + 2] = 0; raw[off + 3] = 0;
      continue;
    }
    const t = (x + y) / (W + H);
    let r = Math.round(59 + (79 - 59) * t);
    let g = Math.round(130 + (70 - 130) * t);
    let b = Math.round(246 + (229 - 246) * t);
    if (insideCloud(x, y)) {
      r = 255; g = 255; b = 255;
    } else if (insideDeckBar(x, y)) {
      r = 219; g = 234; b = 254;
    }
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
ihdr.writeUInt32BE(W, 0); ihdr.writeUInt32BE(H, 4);
ihdr[8] = 8; ihdr[9] = 6;
const png = Buffer.concat([
  Buffer.from([137,80,78,71,13,10,26,10]),
  chunk("IHDR", ihdr),
  chunk("IDAT", zlib.deflateSync(raw)),
  chunk("IEND", Buffer.alloc(0)),
]);
fs.writeFileSync("/workspace/cloud-drive-desktop/winres/icon.png", png);
console.log("Generated winres/icon.png:", png.length, "bytes");
