// เซิร์ฟเวอร์เล็ก ๆ สำหรับหน้าดูตัวอย่างบิล (ไม่ต้องติดตั้งแพ็กเกจเพิ่ม ใช้ Node 18+)
// - เสิร์ฟไฟล์ในโฟลเดอร์ public/
// - /api/bill?table_no=103 จะส่งต่อไปที่ API ร้าน (แก้ปัญหา CORS / mixed content)
const http = require('http');
const fs = require('fs');
const path = require('path');

const PORT = Number(process.env.PORT) || 3000;
const API_BASE = process.env.API_BASE ||
  'http://203.154.63.211/webapi76/pRoMiSeWebOrderingAPI.svc';
const PUBLIC_DIR = path.join(__dirname, 'public');
const TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.ico': 'image/x-icon',
};

function send(res, status, body, type = 'application/json; charset=utf-8') {
  res.writeHead(status, { 'Content-Type': type, 'Cache-Control': 'no-store' });
  res.end(body);
}

async function proxyBill(url, res) {
  const tableNo = (url.searchParams.get('table_no') || '').trim();
  if (!/^[A-Za-z0-9_-]{1,20}$/.test(tableNo)) {
    return send(res, 400, JSON.stringify({ code: '-1', message: 'เลขโต๊ะไม่ถูกต้อง' }));
  }
  const target = `${API_BASE}/get_billSummary?table_no=${encodeURIComponent(tableNo)}`;
  try {
    const upstream = await fetch(target, { signal: AbortSignal.timeout(15000) });
    const text = await upstream.text();
    send(res, upstream.ok ? 200 : 502, text);
  } catch (err) {
    send(res, 502, JSON.stringify({ code: '-1', message: `เรียก API ไม่สำเร็จ: ${err.message}` }));
  }
}

// เรียก URL ใดก็ได้ที่ผู้ใช้ใส่ (http/https) แล้วส่งผลลัพธ์กลับ ใช้แทน CORS
async function proxyUrl(url, res) {
  let target;
  try { target = new URL(url.searchParams.get('url') || ''); } catch { target = null; }
  if (!target || !/^https?:$/.test(target.protocol)) {
    return send(res, 400, JSON.stringify({ code: '-1', message: 'URL ต้องขึ้นต้นด้วย http:// หรือ https://' }));
  }
  try {
    const upstream = await fetch(target, { signal: AbortSignal.timeout(15000) });
    send(res, upstream.ok ? 200 : 502, await upstream.text());
  } catch (err) {
    send(res, 502, JSON.stringify({ code: '-1', message: `เรียก API ไม่สำเร็จ: ${err.message}` }));
  }
}

function serveStatic(url, res) {
  let rel = decodeURIComponent(url.pathname);
  if (rel === '/') rel = '/index.html';
  const file = path.normalize(path.join(PUBLIC_DIR, rel));
  if (!file.startsWith(PUBLIC_DIR + path.sep)) return send(res, 403, 'Forbidden', 'text/plain');
  fs.readFile(file, (err, data) => {
    if (err) return send(res, 404, 'Not found', 'text/plain');
    send(res, 200, data, TYPES[path.extname(file)] || 'application/octet-stream');
  });
}

http.createServer((req, res) => {
  const url = new URL(req.url, 'http://localhost');
  if (url.pathname === '/api/bill') return proxyBill(url, res);
  if (url.pathname === '/api/fetch') return proxyUrl(url, res);
  serveStatic(url, res);
}).listen(PORT, '127.0.0.1', () => {
  console.log(`Bill preview: http://localhost:${PORT}  (API: ${API_BASE})`);
});
