'use strict';
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = (v) => String(v ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

const STATUS = { 1: 'Available', 2: 'Sold', 3: 'Redeemed', 4: 'Void', 5: 'Expired' };
let META = {};
let connected = false;

async function api(path, body) {
  const opt = { headers: { 'X-Voucher-Editor': '1' } };
  if (body !== undefined) {
    opt.method = 'POST';
    opt.headers['Content-Type'] = 'application/json';
    opt.body = JSON.stringify(body);
  }
  const res = await fetch(path, opt);
  const data = await res.json().catch(() => ({ error: 'HTTP ' + res.status }));
  if (!res.ok) { const e = new Error(data.error || 'HTTP ' + res.status); e.data = data; e.status = res.status; throw e; }
  return data;
}

function toast(msg, err) {
  const t = $('#toast');
  t.textContent = msg; t.className = 'toast' + (err ? ' err' : ''); t.hidden = false;
  clearTimeout(toast.t); toast.t = setTimeout(() => (t.hidden = true), err ? 9000 : 4000);
}

function modal(title, html, okText = 'ยืนยัน', onOpen) {
  return new Promise((resolve) => {
    $('#mTitle').textContent = title; $('#mBody').innerHTML = html; $('#mOk').textContent = okText;
    $('#modal').hidden = false;
    const done = (v) => { $('#modal').hidden = true; $('#mOk').onclick = $('#mCancel').onclick = null; resolve(v); };
    $('#mOk').onclick = () => done(true); $('#mCancel').onclick = () => done(false);
    if (onOpen) onOpen();
  });
}

// ---------- การเชื่อมต่อ ----------
function isLocal(server) {
  const s = (server || '').toLowerCase().split(/[\\,]/)[0].trim();
  return ['localhost', '.', '(local)', '127.0.0.1', '(localdb)'].includes(s);
}
function showConn(d) {
  const c = d.conn;
  $('#cServer').value = c.server || ''; $('#cDb').value = c.database || ''; $('#cAuth').value = c.auth || 'windows';
  $('#cUser').value = c.user || ''; $('#logDir').textContent = d.logDir;
  syncAuth();
  connected = d.connected;
  const b = $('#connBadge');
  if (d.connected) {
    b.textContent = `${c.server} / ${c.database}` + (isLocal(c.server) ? '' : '  (เครื่องจริง/ระยะไกล)');
    b.className = 'badge ' + (isLocal(c.server) ? 'local' : 'remote');
  } else { b.textContent = 'ยังไม่เชื่อมต่อ'; b.className = 'badge off'; }
}
function syncAuth() { $$('.sqlOnly').forEach((e) => (e.style.display = $('#cAuth').value === 'sql' ? '' : 'none')); }
$('#cAuth').onchange = syncAuth;
$('#connToggle').onclick = () => ($('#connPanel').hidden = !$('#connPanel').hidden);
$('#cGo').onclick = async () => {
  $('#cMsg').className = 'msg'; $('#cMsg').textContent = 'กำลังเชื่อมต่อ...';
  try {
    const d = await api('/api/connect', { server: $('#cServer').value.trim(), database: $('#cDb').value.trim(), auth: $('#cAuth').value, user: $('#cUser').value, password: $('#cPass').value });
    showConn(d); $('#cMsg').textContent = 'เชื่อมต่อแล้ว'; $('#connPanel').hidden = true;
    await loadPromos();
  } catch (e) { $('#cMsg').className = 'msg err'; $('#cMsg').textContent = e.message; }
};

// ---------- แท็บ ----------
$$('.tabs button').forEach((b) => (b.onclick = () => {
  $$('.tabs button').forEach((x) => x.classList.toggle('active', x === b));
  $$('main.tab').forEach((m) => (m.hidden = m.id !== 'tab-' + b.dataset.tab));
  if (b.dataset.tab === 'history') loadHistory();
}));

// ---------- ช่องกรอกค่า ----------
function buildFields(container, table) {
  container.innerHTML = '';
  for (const f of META[table]) {
    const div = document.createElement('div');
    div.className = 'field'; div.dataset.name = f.name; div.dataset.kind = f.kind;
    let input;
    if (f.name === 'StatusID' && table === 'Voucher') {
      input = `<select>${Object.entries(STATUS).map(([k, v]) => `<option value="${k}">${k} ${v}</option>`).join('')}<option value="bySold">ตาม Sold (Sold=1 → 2, อื่น ๆ → 1)</option></select>`;
    } else if (f.kind === 'bit') {
      input = '<select><option value="1">1</option><option value="0">0</option></select>';
    } else if (f.kind === 'datetime') {
      input = '<input type="text" placeholder="yyyy-mm-dd hh:mm:ss หรือ NULL">';
    } else {
      input = '<input type="text" inputmode="numeric">';
    }
    div.innerHTML = `<input type="checkbox" class="on"><span class="name">${f.name}</span>${input}`;
    const chk = $('.on', div); const inp = div.querySelector('select, input[type=text]');
    const sync = () => { inp.disabled = !chk.checked; div.classList.toggle('on', chk.checked); invalidate(table); };
    chk.onchange = sync; inp.oninput = inp.onchange = () => invalidate(table);
    sync();
    container.appendChild(div);
  }
}
function setField(container, name, value) {
  const div = $(`.field[data-name="${name}"]`, container); if (!div) return;
  const chk = $('.on', div); const inp = div.querySelector('select, input[type=text]');
  if (value === undefined) { chk.checked = false; } else { chk.checked = true; inp.value = value === null ? 'NULL' : String(value); }
  chk.onchange();
}
function readSet(container) {
  const set = {};
  for (const div of $$('.field', container)) {
    if (!$('.on', div).checked) continue;
    const inp = div.querySelector('select, input[type=text]');
    let v = inp.value.trim();
    if (div.dataset.kind === 'datetime') {
      if (v.toUpperCase() === 'NULL') v = null;
      else if (!v) throw new Error(`กรุณาใส่วันที่ของ ${div.dataset.name} (หรือพิมพ์ NULL)`);
    } else if (v === 'bySold') { /* keep */ } else {
      if (v === '') throw new Error(`กรุณาใส่ค่า ${div.dataset.name}`);
      v = Number(v);
      if (!Number.isInteger(v)) throw new Error(`${div.dataset.name} ต้องเป็นตัวเลข`);
    }
    set[div.dataset.name] = v;
  }
  return set;
}

const PRESETS = {
  sellable: { StatusID: 2, Sold: 1, Redeemed: 0, Expired: 0, Void: 0, Active: 1, IsDelete: 0, HoldForSale: 0 },
  unexpire: { StatusID: 'bySold', Expired: 0 },
  available: { StatusID: 1, Sold: 0, Redeemed: 0, Expired: 0, Void: 0 },
  expire: { StatusID: 5, Expired: 1 },
  void: { StatusID: 4, Void: 1 },
};
$$('[data-preset]').forEach((b) => (b.onclick = () => {
  const p = PRESETS[b.dataset.preset] || {};
  const keepDates = ['ExpireDateTime', 'SoldDateTime', 'RedeemedDateTime'];
  for (const f of META.Voucher) {
    if (b.dataset.preset !== 'clear' && keepDates.includes(f.name)) continue; // คงค่าวันที่ที่ติ๊กไว้
    setField($('#vFields'), f.name, p[f.name]);
  }
  if (b.dataset.preset === 'unexpire' && $('input[name=mode]:checked').value === 'group') {
    $$('#statusChecks input').forEach((c) => (c.checked = c.value === '5'));
    $('#fRedeemed').value = '0';
    toast('ตั้งตัวกรองเป็น StatusID=5, Redeemed=0 แล้ว อย่าลืมติ๊ก ExpireDateTime ถ้าต้องการขยายวันหมดอายุ');
  }
}));

// ---------- เลือก voucher ----------
$$('input[name=mode]').forEach((r) => (r.onchange = () => {
  const g = $('input[name=mode]:checked').value === 'group';
  $('#modeGroup').hidden = !g; $('#modeCodes').hidden = g; invalidate('Voucher');
}));
$('#statusChecks').innerHTML = Object.entries(STATUS).map(([k, v]) => `<label><input type="checkbox" value="${k}"> ${k} ${v}</label>`).join('');
$$('#codes, #fSold, #fRedeemed, #fExpired, #fDeleted, #statusChecks input').forEach((e) => e.addEventListener('change', () => invalidate('Voucher')));
$('#codes').addEventListener('input', () => invalidate('Voucher'));

let PROMOS = [];
async function loadPromos() {
  PROMOS = await api('/api/promotions');
  const opts = '<option value="">-- เลือกแคมเปญ --</option>' + PROMOS.map((p) =>
    `<option value="${p.id}">${esc(p.code)} · ${esc(p.name)} · ใช้ได้ถึง ${esc((p.redeemFinish || '').slice(0, 10))}${p.runExpireReport ? ' · [expired]' : ''}${p.isDelete ? ' · [deleted]' : ''} (${p.vouchers} ใบ)</option>`).join('');
  for (const id of ['#vPromo', '#pPromo']) { const cur = $(id).value; $(id).innerHTML = opts; $(id).value = cur; }
}

$('#vPromo').onchange = async () => {
  invalidate('Voucher');
  const id = $('#vPromo').value; const box = $('#groupBox');
  if (!id) { box.innerHTML = ''; return; }
  box.innerHTML = 'กำลังโหลด...';
  try {
    const gs = await api('/api/groups?promotionId=' + id);
    box.innerHTML = `<p class="hint">เลือก Voucher Group (ไม่เลือกเลย = ทุกกลุ่มของแคมเปญนี้) ตัวเลขสถานะไม่นับใบที่ IsDelete=1</p>
    <div class="scroll"><table class="groups"><thead><tr><th><input type="checkbox" id="gAll"></th><th>Group</th><th class="num">ทั้งหมด</th>
    ${Object.entries(STATUS).map(([k, v]) => `<th class="num">${k} ${v}</th>`).join('')}<th class="num">IsDelete</th><th>ExpireDateTime (ต่ำสุด – สูงสุด)</th></tr></thead><tbody>
    ${gs.map((g) => `<tr><td><input type="checkbox" class="g" value="${g.grp ?? ''}"></td><td>${g.grp ?? 'NULL'}</td><td class="num">${g.total}</td>
    ${[1, 2, 3, 4, 5].map((s) => `<td class="num">${g['s' + s] || ''}</td>`).join('')}<td class="num">${g.deleted || ''}</td>
    <td>${esc(g.minExpire)}${g.minExpire !== g.maxExpire ? ' – ' + esc(g.maxExpire) : ''}</td></tr>`).join('')}</tbody></table></div>`;
    $('#gAll').onchange = (e) => { $$('.g', box).forEach((c) => (c.checked = e.target.checked)); invalidate('Voucher'); };
    $$('.g', box).forEach((c) => (c.onchange = () => invalidate('Voucher')));
  } catch (e) { box.innerHTML = `<p class="err">${esc(e.message)}</p>`; }
};

function voucherFilter() {
  const mode = $('input[name=mode]:checked').value;
  if (mode === 'codes') {
    const codes = $('#codes').value.split(/[\s,;]+/).map((s) => s.trim()).filter(Boolean);
    if (!codes.length) throw new Error('กรุณาใส่รหัส voucher');
    return { table: 'Voucher', codes };
  }
  const pid = $('#vPromo').value;
  if (!pid) throw new Error('กรุณาเลือกแคมเปญ');
  const groups = $$('#groupBox .g:checked').filter((c) => c.value !== '').map((c) => Number(c.value));
  const tri = (id) => ($(id).value === '' ? null : Number($(id).value));
  return {
    table: 'Voucher', promotionId: pid, groups,
    statuses: $$('#statusChecks input:checked').map((c) => Number(c.value)),
    sold: tri('#fSold'), redeemed: tri('#fRedeemed'), expired: tri('#fExpired'), includeDeleted: $('#fDeleted').checked,
  };
}

// ---------- Preview / Apply (ใช้ร่วมกันทั้ง voucher และแคมเปญ) ----------
const pending = { Voucher: null, Promotion: null };
function invalidate(table) {
  if (!pending[table]) return;
  pending[table] = null;
  const btn = $(table === 'Voucher' ? '#vApply' : '#pApply');
  if (btn) { btn.disabled = true; btn.title = 'มีการเปลี่ยนตัวเลือกหลัง preview กรุณากด Preview ใหม่'; }
  const w = $(table === 'Voucher' ? '#vStale' : '#pStale'); if (w) w.hidden = false;
}

function fmt(name, v) {
  if (v === null || v === undefined) return '<i class="hint">NULL</i>';
  if (name === 'StatusID') return `${v} ${STATUS[v] || ''}`;
  if (typeof v === 'string' && v.endsWith('.000')) return esc(v.slice(0, -4));
  return esc(v);
}
function cell(r, name) {
  const b = r.before[name], a = r.after ? r.after[name] : b;
  if (r.diff && r.diff.includes(name)) return `<td class="chg"><s>${fmt(name, b)}</s>${fmt(name, a)}</td>`;
  return `<td>${fmt(name, b)}</td>`;
}
function comboList(list) {
  return `<table><tbody>${list.map((c) => `<tr><td class="num"><b>${c.n}</b></td><td><code>${esc(c.key)}</code></td></tr>`).join('')}</tbody></table>`;
}

async function preview(table, filter, set, out) {
  out.hidden = false; out.innerHTML = 'กำลังโหลด...';
  const d = await api('/api/preview', { filter, set });
  const hasSet = Object.keys(set).length > 0;
  const fields = META[table].map((f) => f.name);
  const extraCols = table === 'Voucher' ? ['PromotionCode', 'VoucherGroup', 'Sequence'] : ['PromotionName'];
  const changedCols = new Set(d.rows.flatMap((r) => r.diff || []));
  let html = `<h2>${hasSet ? 'Preview การเปลี่ยนแปลง' : 'ข้อมูลปัจจุบัน'}</h2>`;
  if (d.notFound && d.notFound.length) html += `<div class="warn">ไม่พบรหัส: ${d.notFound.map(esc).join(', ')}</div>`;
  html += `<div class="summary"><div class="stat"><b>${d.count.toLocaleString()}</b>แถวที่ตรงเงื่อนไข</div>`;
  if (hasSet) html += `<div class="stat"><b>${d.changed.toLocaleString()}</b>แถวที่ค่าจะเปลี่ยนจริง</div>`;
  html += '</div>';
  if (d.count > 1) {
    html += `<div class="combos"><div><b>${hasSet ? 'สถานะก่อนแก้' : 'สรุปสถานะ'}</b>${comboList(d.before)}</div>${hasSet ? `<div><b>สถานะหลังแก้</b>${comboList(d.after)}</div>` : ''}</div>`;
  }
  const showCols = d.count <= 5 || !hasSet ? fields : fields.filter((f) => changedCols.has(f) || ['StatusID', 'Sold', 'Redeemed', 'Expired', 'ExpireDateTime'].includes(f));
  html += `<div class="scroll"><table><thead><tr><th>${table === 'Voucher' ? 'VoucherCode' : 'PromotionCode'}</th>${extraCols.map((c) => `<th>${c}</th>`).join('')}${showCols.map((c) => `<th>${c}</th>`).join('')}</tr></thead><tbody>
  ${d.rows.map((r) => `<tr><td><b>${esc(r.label)}</b></td>${extraCols.map((c) => `<td>${esc(r.extra[c])}</td>`).join('')}${showCols.map((c) => cell(r, c)).join('')}</tr>`).join('')}
  </tbody></table></div>`;
  if (d.rows.length < d.count) html += `<p class="hint">แสดง ${d.rows.length} แถวแรกจาก ${d.count}</p>`;
  const id = table === 'Voucher' ? 'v' : 'p';
  if (hasSet && d.count > 0) {
    html += `<div id="${id}Stale" class="warn" hidden>ตัวเลือกเปลี่ยนไปหลัง preview กรุณากด Preview ใหม่</div>
    <div class="row"><label>หมายเหตุ (บันทึกใน log) <input id="${id}Note" size="50" placeholder="เช่น ลูกค้าขอขยายวันหมดอายุ"></label>
    <button id="${id}Apply" class="danger">ยืนยันแก้ไข ${d.count.toLocaleString()} แถว</button></div>`;
  }
  out.innerHTML = html;
  pending[table] = hasSet && d.count > 0 ? { filter, set, expected: d.count, changed: d.changed } : null;
  const btn = $(`#${id}Apply`);
  if (btn) btn.onclick = () => apply(table, out);
}

async function apply(table, out) {
  const p = pending[table];
  if (!p) return toast('กรุณา preview ใหม่', true);
  const conn = $('#connBadge').textContent;
  const setTxt = Object.entries(p.set).map(([k, v]) => `<li><code>${k}</code> = ${v === 'bySold' ? 'ตาม Sold' : fmt(k, v)}</li>`).join('');
  let html = `<p>ฐานข้อมูล: <b>${esc(conn)}</b></p><p>ตาราง <b>${table}</b> จำนวน <b>${p.expected.toLocaleString()}</b> แถว (ค่าเปลี่ยนจริง ${p.changed.toLocaleString()} แถว)</p><ul>${setTxt}</ul>`;
  const needType = p.expected > 1;
  if (needType) html += `<label>พิมพ์จำนวนแถว <b>${p.expected}</b> เพื่อยืนยัน <input id="mConfirm" autocomplete="off"></label>`;
  html += '<p class="hint">แก้ใน transaction เดียว ถ้าจำนวนแถวไม่ตรงกับ preview จะยกเลิกทั้งหมด และบันทึกค่าเก่าไว้สำหรับ undo</p>';
  const ok = await modal('ยืนยันการแก้ไข', html, 'แก้ไขเลย', () => {
    if (needType) { $('#mOk').disabled = true; $('#mConfirm').oninput = (e) => ($('#mOk').disabled = e.target.value.trim() !== String(p.expected)); $('#mConfirm').focus(); }
  });
  $('#mOk').disabled = false;
  if (!ok) return;
  const note = ($(table === 'Voucher' ? '#vNote' : '#pNote') || {}).value || '';
  try {
    const r = await api('/api/apply', { filter: p.filter, set: p.set, expected: p.expected, note });
    pending[table] = null;
    toast(`แก้ไขสำเร็จ ${r.count} แถว (รายการ ${r.batch})`);
    // แสดงค่าหลังแก้จากฐานข้อมูลจริง เฉพาะแถวที่เพิ่งแก้
    const filter = table === 'Voucher' && r.codes && r.codes.length ? { table: 'Voucher', codes: r.codes } : p.filter;
    await preview(table, filter, {}, out);
    out.insertAdjacentHTML('afterbegin', `<div class="okbox">แก้ไขสำเร็จ ${r.count} แถว บันทึกไว้เป็นรายการ <b>${r.batch}</b> (ย้อนได้ที่แท็บ ประวัติ / Undo) ด้านล่างคือค่าปัจจุบันหลังแก้</div>`);
    if (table === 'Promotion') { await loadPromos(); loadPromoInfo(); }
    else if ($('#vPromo').value) { const keep = $$('#groupBox .g:checked').map((c) => c.value); await $('#vPromo').onchange(); keep.forEach((v) => { const c = $(`#groupBox .g[value="${v}"]`); if (c) c.checked = true; }); }
  } catch (e) { toast(e.message, true); }
}

$('#vLookup').onclick = async () => {
  try { await preview('Voucher', voucherFilter(), {}, $('#vResult')); } catch (e) { $('#vResult').hidden = false; $('#vResult').innerHTML = `<p class="err">${esc(e.message)}</p>`; }
};
$('#vPreview').onclick = async () => {
  try {
    const set = readSet($('#vFields'));
    if (!Object.keys(set).length) throw new Error('ยังไม่ได้ติ๊กคอลัมน์ที่จะแก้');
    await preview('Voucher', voucherFilter(), set, $('#vResult'));
  } catch (e) { $('#vResult').hidden = false; $('#vResult').innerHTML = `<p class="err">${esc(e.message)}</p>`; }
};

// ---------- แคมเปญ ----------
let promoCounts = null;
async function loadPromoInfo() {
  const id = $('#pPromo').value;
  $('#pResult').hidden = true; $('#pCounts').innerHTML = ''; invalidate('Promotion');
  if (!id) return;
  const [cur, counts] = await Promise.all([api('/api/preview', { filter: { table: 'Promotion', promotionId: id }, set: {} }), api('/api/counts?promotionId=' + id)]);
  promoCounts = counts;
  const r = cur.rows[0];
  for (const f of META.Promotion) {
    const div = $(`.field[data-name="${f.name}"]`, $('#pFields'));
    const inp = div.querySelector('select, input[type=text]');
    const v = r.before[f.name];
    inp.value = v === null ? (f.kind === 'datetime' ? 'NULL' : '') : (f.kind === 'datetime' ? String(v).replace(/\.000$/, '') : String(v));
    $('.on', div).checked = false; $('.on', div).onchange();
  }
  $('#pCounts').innerHTML = `<table style="max-width:760px;margin-top:10px"><thead><tr><th></th><th class="num">ค่าในแคมเปญ</th><th class="num">นับจาก Voucher จริง</th></tr></thead><tbody>
    <tr><td>InitialAllotment / voucher ทั้งหมด</td><td class="num">${r.before.InitialAllotment ?? ''}</td><td class="num">${counts.total} (IsDelete ${counts.deleted || 0})</td></tr>
    <tr><td>AvailableAllotment / StatusID=1</td><td class="num">${r.before.AvailableAllotment ?? ''}</td><td class="num">${counts.available || 0}</td></tr>
    <tr><td>SoldAllotment / Sold=1</td><td class="num">${r.before.SoldAllotment ?? ''}</td><td class="num">${counts.sold || 0}</td></tr>
    <tr><td>RedeemAllotment / Redeemed=1</td><td class="num">${r.before.RedeemAllotment ?? ''}</td><td class="num">${counts.redeemed || 0}</td></tr>
    <tr><td>หมดอายุ (StatusID=5 หรือ Expired=1)</td><td class="num"></td><td class="num">${counts.expired || 0}</td></tr></tbody></table>
    <div class="row"><button id="pUseCounts" class="secondary small">ใช้ค่าที่นับได้กับ Available/Sold Allotment</button></div>`;
  $('#pUseCounts').onclick = () => { setField($('#pFields'), 'AvailableAllotment', counts.available || 0); setField($('#pFields'), 'SoldAllotment', counts.sold || 0); };
  $('#pInfo').textContent = `${r.label} · ${r.extra.PromotionName || ''}`;
}
$('#pPromo').onchange = () => loadPromoInfo().catch((e) => toast(e.message, true));
$('#pPreview').onclick = async () => {
  try {
    const id = $('#pPromo').value; if (!id) throw new Error('กรุณาเลือกแคมเปญ');
    const set = readSet($('#pFields'));
    if (!Object.keys(set).length) throw new Error('ยังไม่ได้ติ๊กคอลัมน์ที่จะแก้');
    await preview('Promotion', { table: 'Promotion', promotionId: id }, set, $('#pResult'));
  } catch (e) { $('#pResult').hidden = false; $('#pResult').innerHTML = `<p class="err">${esc(e.message)}</p>`; }
};

// ---------- ประวัติ ----------
async function loadHistory() {
  const box = $('#hList');
  try {
    const list = await api('/api/history');
    if (!list || !list.length) { box.innerHTML = '<p class="hint">ยังไม่มีประวัติ</p>'; return; }
    box.innerHTML = `<div class="scroll"><table><thead><tr><th>รายการ</th><th>เวลา</th><th>ผู้ใช้</th><th>ฐานข้อมูล</th><th>ตาราง</th><th class="num">แถว</th><th>ค่าที่ตั้ง</th><th>ตัวอย่าง</th><th>หมายเหตุ</th><th></th></tr></thead><tbody>
    ${list.map((b) => `<tr><td><a href="#" data-detail="${b.id}">${b.id}</a></td><td>${esc(b.time)}</td><td>${esc(b.user)}</td><td>${esc(b.server)} / ${esc(b.database)}</td><td>${esc(b.table)}</td>
      <td class="num">${b.count}</td><td class="wrap">${b.action === 'undo' ? `<span class="tag undo">undo ของ ${esc(b.undoOf)}</span>` : esc(Object.entries(b.set || {}).map(([k, v]) => `${k}=${v ?? 'NULL'}`).join(', '))}</td>
      <td class="wrap">${esc(b.labels)}</td><td class="wrap">${esc(b.note)}</td>
      <td>${b.undoneBy ? `<span class="tag done">ย้อนแล้ว (${esc(b.undoneBy)})</span>` : `<button class="small secondary" data-undo="${b.id}">Undo</button>`}</td></tr>`).join('')}
    </tbody></table></div>`;
    $$('[data-detail]', box).forEach((a) => (a.onclick = (e) => { e.preventDefault(); showDetail(a.dataset.detail); }));
    $$('[data-undo]', box).forEach((b) => (b.onclick = () => undo(b.dataset.undo)));
  } catch (e) { box.innerHTML = `<p class="err">${esc(e.message)}</p>`; }
}
$('#hReload').onclick = loadHistory;

async function showDetail(id) {
  const b = await api('/api/history/' + id);
  const cols = [...new Set(b.rows.flatMap((r) => Object.keys(r.old)))];
  const out = $('#hDetail'); out.hidden = false;
  out.innerHTML = `<h2>รายการ ${esc(b.id)} · ${esc(b.table)} · ${b.count} แถว</h2>
  <p class="hint">${esc(b.time)} โดย ${esc(b.user)} บน ${esc(b.server)} / ${esc(b.database)} ${b.note ? '· ' + esc(b.note) : ''}</p>
  <div class="scroll"><table><thead><tr><th>รหัส</th>${cols.map((c) => `<th>${c}</th>`).join('')}</tr></thead><tbody>
  ${b.rows.map((r) => `<tr><td>${esc(r.label)}</td>${cols.map((c) => (String(r.old[c]) !== String(r.new[c]) ? `<td class="chg"><s>${fmt(c, r.old[c])}</s>${fmt(c, r.new[c])}</td>` : `<td>${fmt(c, r.new[c])}</td>`)).join('')}</tr>`).join('')}
  </tbody></table></div>`;
  out.scrollIntoView({ behavior: 'smooth' });
}

async function undo(id) {
  if (!(await modal('Undo', `<p>ย้อนค่าของรายการ <b>${esc(id)}</b> กลับเป็นค่าเดิม?</p><p class="hint">จะย้อนเฉพาะแถวที่ค่าปัจจุบันยังตรงกับค่าที่แก้ไว้</p>`, 'Undo'))) return;
  try {
    const r = await api('/api/undo', { id });
    toast(`ย้อนสำเร็จ ${r.count} แถว`);
  } catch (e) {
    if (e.status === 409) {
      const c = e.data.conflicts || [];
      const ok = await modal('มีแถวที่ถูกแก้ต่อไปแล้ว', `<p>${esc(e.data.error)}</p><p>แถวที่ชน: ${c.slice(0, 30).map(esc).join(', ')}${c.length > 30 ? ' …' : ''}</p><p>ต้องการย้อนเฉพาะแถวที่ไม่ชนหรือไม่? (แถวที่ชนจะไม่ถูกแตะ)</p>`, 'ย้อนเฉพาะแถวที่ไม่ชน');
      if (ok) {
        try { const r = await api('/api/undo', { id, force: true }); toast(`ย้อนสำเร็จ ${r.count} แถว ข้าม ${(r.skipped || []).length} แถว`); } catch (e2) { toast(e2.message, true); }
      }
    } else toast(e.message, true);
  }
  loadHistory();
}

// ---------- เริ่มต้น ----------
(async () => {
  META = await api('/api/meta');
  buildFields($('#vFields'), 'Voucher');
  buildFields($('#pFields'), 'Promotion');
  const d = await api('/api/conn');
  showConn(d);
  $('#connPanel').hidden = d.connected;
  if (d.connected) loadPromos().catch((e) => toast(e.message, true));
})().catch((e) => toast(e.message, true));
