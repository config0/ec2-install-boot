'use strict';

/* ---------- helpers. Everything from the API goes into the page as text, never as HTML. ---------- */
const $ = (s, r = document) => r.querySelector(s);

// h builds an element. A string child becomes a text node.
function h(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') e.className = v;
    else if (k === 'for') e.htmlFor = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k in e) e[k] = v;
    else e.setAttribute(k, v === true ? '' : v);
  }
  e.append(...kids.flat(Infinity).filter(k => k != null && k !== false));
  return e;
}

function icon(name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('class', 'i');
  svg.setAttribute('aria-hidden', 'true');
  const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
  use.setAttribute('href', '#i-' + name);
  svg.append(use);
  return svg;
}

const plural = (n, one, many = one + 's') => n + ' ' + (n === 1 ? one : many);
const link = (href, text, cls) => h('a', { href, class: cls }, text);
const faint = text => h('span', { class: 'faint' }, text);
const code = text => h('code', {}, text);
const shortImage = image => (image || '').replace(/^docker\.io\//, '');

// ago says how long ago a time was: 40s, 12m, 3h, 5d.
function ago(iso) {
  if (!iso) return '';
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (s < 120) return Math.floor(s) + 's';
  if (s < 7200) return Math.floor(s / 60) + 'm';
  if (s < 172800) return Math.floor(s / 3600) + 'h';
  return Math.floor(s / 86400) + 'd';
}
const agoText = iso => (iso ? ago(iso) + ' ago' : 'never');

class ApiError extends Error {}
class UnreadableResponse extends Error {}

// api asks the API. A body that is a string is sent as it is, anything else as JSON.
async function api(method, path, body, headers = {}) {
  const init = { method, headers: { ...headers } };
  if (typeof body === 'string') {
    init.body = body;
    init.headers['Content-Type'] = 'text/plain';
  } else if (body !== undefined) {
    init.body = JSON.stringify(body);
    init.headers['Content-Type'] = 'application/json';
  }
  let r, data;
  try {
    r = await fetch('/api/' + path, init);
    data = await r.json();
  } catch (e) {
    if (!(e instanceof TypeError || e instanceof SyntaxError)) throw e;
    throw new UnreadableResponse(e.message, { cause: e });
  }
  if (!r.ok) throw Object.assign(new ApiError(data.error), { status: r.status, output: data.output, needYes: data.need_yes === true, confirmation: data.confirmation });
  if (method !== 'GET') loadCounts();
  return data;
}

// The sentences of an error, as the CLI says them.
const sentences = e => [h('pre', { class: 'lines' }, e.message), e.output && h('pre', { class: 'lines soft' }, e.output)];
const note = (kind, ic, ...kids) => h('div', { class: 'note is-' + kind, role: kind === 'bad' ? 'alert' : null }, icon(ic), h('div', {}, ...kids));
const errorNote = e => note('bad', 'error', sentences(e));

function toast(text) {
  const t = h('div', { class: 'toast' }, h('span', { class: 'lines' }, text));
  $('#toasts').append(t);
  setTimeout(() => t.remove(), 9000);
}

/* ---------- one action at a time. While one is asked about or runs, the action buttons are off. ---------- */
let busy = false;
let stale = false;

function lockActions() {
  for (const b of document.querySelectorAll('button[data-act]')) b.disabled = busy || stale || b.dataset.off === 'yes';
}

// actionButton is a button that starts an action. off: the machine cannot do it.
const actionButton = (props, ...kids) => h('button', { type: 'button', ...props, 'data-act': 'yes', 'data-off': props.disabled ? 'yes' : null, disabled: props.disabled || busy || stale }, ...kids);

// exclusive runs fn when no other action is on. A failure that is not an answer of the API is shown, and the action is not tried again.
async function exclusive(fn) {
  if (busy) return null;
  busy = true;
  lockActions();
  try {
    return await fn();
  } catch (e) {
    await ask({ title: 'Not done', parts: h('p', {}, `The request failed: ${e.message}. Read the page again to see what was done.`) });
    return null;
  } finally {
    busy = false;
    lockActions();
  }
}

/* ---------- the dialog. ask resolves when the person has chosen: {reboot} for the button, null for the rest. ok is the text of the button, or a function of the box. ---------- */
function ask({ title, parts = [], ok, danger, reboot }) {
  const dlg = $('#dlg');
  const text = typeof ok === 'function' ? ok : () => ok;
  let okButton = null;
  const box = reboot === undefined ? null : h('label', { class: 'box' }, h('input', { type: 'checkbox', checked: reboot, onchange: e => { okButton.textContent = text(e.target.checked); } }), 'Reboot now');
  okButton = ok && h('button', { class: 'btn ' + (danger ? 'wipe' : 'pri'), value: 'ok' }, text(reboot === true));
  const form = h('form', { method: 'dialog' }, h('h2', { id: 'dlg-t' }, title), parts, box,
    h('div', { class: 'foot' }, h('button', { class: 'btn', value: 'cancel' }, ok ? 'Cancel' : 'Close'), okButton));
  dlg.replaceChildren(form);
  dlg.returnValue = '';
  return new Promise(resolve => {
    dlg.addEventListener('close', () => resolve(dlg.returnValue === 'ok' ? { reboot: box ? $('input', box).checked : false } : null), { once: true });
    dlg.showModal();
  });
}

/* ---------- the states of a machine, from what the API says ---------- */
const GROUPS = { up: 'In stage 2', moving: 'Moving', parked: 'In stage 0', needs: 'Need you', off: 'Stopped' };

const errorsOf = m => [].concat(m.ERRORS || []).filter(Boolean);
const warningsOf = m => [].concat(m.WARNINGS || []).filter(Boolean);
const definitionProblems = doc => (doc.PROBLEM || '').split('; ').filter(Boolean);

const definitionsOf = m => m.DEFINITION_NAMES || [];
const allowed = (m, action) => m.ALLOWED_ACTIONS?.includes(action);
const actionLimit = m => m.PREPARING && allowed(m, 'install') ? preparation : m.ACTION_LIMIT;
const SETTING_KEYS = ['STAGE1_IMAGE', 'STAGE2_IMAGE', 'TRANSITION', 'STAGE0_SCRIPTS', 'STAGE2_SCRIPTS', 'KERNEL_OPTIONS'];
// Physical OS 2 volume on EC2 (section 4). The API sets DISK2_ATTACHED from DescribeInstances.
const disk2PhysicallyAttached = m => !!m.DISK2_ATTACHED;
// disk2Counts in the utility: attached volume or instances/<id>/disk2/definition.env in S3.
const disk2SettingsActive = m => !!m.DISK2_SETTINGS_ACTIVE;
const disk2OnPage = m => disk2SettingsActive(m) || m.DISK2_INSTALL || (m.DISK2 && m.DISK2 !== 'unknown');
const diskBootName = b => ({ disk0: 'memory OS', disk1: 'disk 1', disk2: 'disk 2', unknown: 'unknown' }[b] || b || 'unknown');

function installedImageLabel(img) {
  if (img === 'unknown') return faint('unknown');
  if (!img) return faint('none');
  return h('span', { class: 'mono', title: img }, shortImage(img));
}

// osUp is true only when status says an OS runs and S3 matches it (section 8). starts alone is not enough.
const osUp = m => m.STATUS === 'starts' && (m.CURRENT_BOOT === 'disk1' || m.CURRENT_BOOT === 'disk2') && m.SYNC === 'in sync';

const pendingRequest = m => !!(m.HOLD || m.DISK1_INSTALL || m.DISK2_INSTALL || m.SYNC === 'needs a reboot');

function bootSummary(m) {
  return h('div', { class: 'boot' },
    h('span', { class: 'sr' }, 'Running boot '), diskBootName(m.CURRENT_BOOT),
    h('span', { class: 'faint', 'aria-hidden': 'true' }, ' → '),
    h('span', { class: 'sr' }, 'Requested boot '), diskBootName(m.REQUESTED_BOOT || 'disk0'),
    h('span', { class: 'sub' + (m.SYNC === 'needs a reboot' ? ' reboot' : '') }, m.SYNC || 'Sync unknown'));
}

function diskCell(m) {
  const line = (n, def, img, detached) => h('div', { class: 'disk' },
    h('span', { class: 'soft' }, `Disk ${n} · `), def ? link('#/definitions/' + def, def) : faint('no def'),
    detached && h('span', { class: 'soft' }, ' · detached'),
    img && img !== 'unknown' ? h('details', { class: 'image' },
      h('summary', { title: img }, icon('right'), h('span', { class: 'mono' }, h('bdi', { dir: 'ltr' }, img.split('/').at(-1)))),
      code(img)) : h('span', { class: 'sub' }, installedImageLabel(img)));
  const rows = [line(1, m.DISK1_DEFINITION, m.DISK1, false)];
  if (disk2OnPage(m)) rows.push(line(2, m.DISK2_DEFINITION, m.DISK2, !disk2PhysicallyAttached(m)));
  return rows;
}

// Requested boot is a target. In particular, disk0 does not prove a boot/disk0 key exists.
function requestFiles(m) {
  const files = [];
  if (m.HOLD) files.push('hold');
  if (m.DISK1_INSTALL) files.push('disk1/install');
  if (m.DISK2_INSTALL) files.push('disk2/install');
  if (m.NEXTBOOT) files.push(m.NEXTBOOT + '/nextboot');
  return files;
}

function requestPills(m) {
  return requestFiles(m).map(file => h('span', { class: 'tag file' }, file));
}

function issueLines(m) {
  const problems = errorsOf(m).map(p => h('div', { class: 'problem lines error' }, icon('error'), p));
  for (const w of warningsOf(m)) problems.push(h('div', { class: 'problem lines' }, icon('warn'), w));
  if (!problems.length && stateOf(m).group === 'needs' && m.STATUS === 'stays' && !m.HOLD) {
    problems.push(h('div', { class: 'problem' }, icon('info'), 'Hold is not set. Open the machine to read the status log.'));
  }
  return problems;
}

// EC2 shows a terminated instance for about an hour and then forgets it. Only confirmed termination permits Forget.
const isGone = m => m.EC2_STATE === 'gone' || m.EC2_STATE === 'terminated';

// holdActive is true when hold already runs in the memory OS and S3 matches (section 8).
const holdActive = m => m.HOLD && m.CURRENT_BOOT === 'disk0' && m.STATUS === 'stays' && m.SYNC === 'in sync';

function stateOf(m) {
  const errs = errorsOf(m);
  let s;
  if (m.EC2_STATE !== 'running') s = [isGone(m) ? 'Gone' : 'Stopped', 'off', null];
  else if (m.HOLD) s = holdActive(m) ? ['Holding', 'parked', [20, 4]] : ['Queued', 'parked', [20, 4]];
  else if (errs.length || m.STATE === 0) s = ['Need you', 'needs', null];
  else if (osUp(m)) s = [m.CURRENT_BOOT === 'disk2' ? 'OS 2' : 'OS 1', 'up', [31, 12]];
  else if (m.STATUS === 'starts') {
    s = pendingRequest(m) && m.SYNC === 'needs a reboot' ? ['Queued', 'parked', [9, 12]] : ['Starting OS', 'moving', [20, 4]];
  } else if (m.STATUS === 'runs') s = [(m.DISK1_INSTALL || m.DISK2_INSTALL) ? 'Installing' : 'Memory OS runs', 'moving', [20, 4]];
  else if (m.STATUS === 'stays') s = ['Stays in memory OS', 'needs', [20, 4]];
  else if (pendingRequest(m)) s = ['Queued', 'parked', [9, 12]];
  else s = ['No status', 'parked', null];
  if (s[1] !== 'off' && errs.length) s[1] = 'needs';
  return { label: s[0], group: s[1], lamp: s[2] };
}

function pill(m) {
  const s = stateOf(m);
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('class', 'glyph g-' + s.group);
  svg.setAttribute('viewBox', '0 0 40 16');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS(ns, 'path');
  path.setAttribute('d', 'M2 12h36M9 12l6-8h10l6 8');
  svg.append(path);
  for (const [x, y] of [[9, 12], [20, 4], [31, 12]]) {
    const lit = s.lamp && s.lamp[0] === x && s.lamp[1] === y;
    const c = document.createElementNS(ns, 'circle');
    c.setAttribute('cx', x);
    c.setAttribute('cy', y);
    c.setAttribute('r', lit ? 3.7 : 2.4);
    if (lit) c.setAttribute('class', 'lit');
    svg.append(c);
  }
  return h('span', { class: 'pill' }, svg, s.label);
}

const claimed = m => m.USED == null ? 'Unknown' : m.USED ? 'Yes' : 'No';
const marker = m => m.MEMBERSHIP && m.MEMBERSHIP !== 'unregistered' ? m.MEMBERSHIP : '';
const membership = m => marker(m) || (m.USED == null ? 'Unknown' : 'Unregistered');
const label = m => m.NAME || m.INSTANCE_ID;
function filePills(m) {
  const tags = requestPills(m);
  return tags.length ? tags : faint('none');
}

function bar(rows) {
  const count = {};
  for (const m of rows) count[stateOf(m).group] = (count[stateOf(m).group] || 0) + 1;
  const parts = Object.keys(GROUPS).filter(g => count[g]);
  return h('span', { class: 'bar', role: 'img', 'aria-label': parts.map(g => count[g] + ' ' + GROUPS[g].toLowerCase()).join(', ') || 'No machines' },
    parts.map(g => h('span', { class: g, style: 'flex:' + count[g], title: count[g] + ' ' + GROUPS[g].toLowerCase() })));
}

/* ---------- the actions on machines ---------- */
// box: the dialog asks first, with a reboot checkbox when the machine runs. reboots: the action is always a reboot.
// confirm: the dialog asks even when the action does not reboot. pickDisk / pickBoot: labelled selects in the dialog.
const TAKES_REBOOT = new Set(['install', 'boot', 'hold', 'clear-hold']);
const VERBS = {
  install: { title: 'Install', pickDisk: 'install', pickBoot: true, box: true, danger: true },
  boot: { title: 'Boot', pickDisk: 'boot', box: true, danger: opts => opts.disk === '0' },
  reboot: { title: 'Reboot', ok: 'Reboot', reboots: true },
  hold: { title: 'Hold', ok: 'Hold', box: true, text: 'The next boot stays in the memory OS, with SSM, and touches no OS disk.' },
  'clear-hold': { title: 'Clear hold on', ok: 'Clear hold', box: true, text: 'The next boot goes on as the other files say.' },
  forget: { title: 'Forget', ok: 'Delete the folder', danger: true, confirm: true,
    text: 'This deletes the folder of the machine in S3. It does not terminate the instance in EC2.' },
};

const BOOT_DISK_OPTS = [
  { value: '0', text: 'Memory OS (cancels hold and any queued install)' },
  { value: '1', text: 'Disk 1 (installed OS 1)' },
  { value: '2', text: 'Disk 2 (installed OS 2)' },
];
const INSTALL_DISK_OPTS = [
  { value: '1', text: 'Disk 1' },
  { value: '2', text: 'Disk 2' },
  { value: '1,2', text: 'Disk 1 and disk 2' },
];
const INSTALL_BOOT_OPTS = [
  { value: '', text: 'Stay in the memory OS after install' },
  { value: '1', text: 'Boot disk 1 after install' },
  { value: '2', text: 'Boot disk 2 after install' },
];

const disksWiped = disk => (disk === '1,2' ? 'disks 1 and 2' : 'disk ' + disk);
const replaceNote = () => h('p', { class: 'soft' }, 'This replaces any hold, install, or nextboot already set for these machines, including a queued install on another disk.');

function installExplain(disk, boot) {
  const kids = [h('p', {}, `The memory OS wipes ${disksWiped(disk)} and installs stage 1 and stage 2 on each selected disk. What is on ${disksWiped(disk)} is lost.`)];
  if (boot === '1') kids.push(h('p', {}, 'After the install it boots disk 1.'));
  else if (boot === '2') kids.push(h('p', {}, 'After the install it boots disk 2.'));
  else kids.push(h('p', {}, 'After the install it stays in the memory OS.'));
  return kids;
}

function bootExplain(disk) {
  if (disk === '0') return h('p', {}, 'The next boot stays in the memory OS and cancels any hold and any queued install on either disk.');
  return h('p', {}, `The next boot starts disk ${disk}. Any hold and any queued install on either disk are removed first.`);
}

function installOkLabel(opts) {
  let s = 'Wipe ' + disksWiped(opts.disk) + ' and install';
  if (opts.boot === '1') s += ', then boot disk 1';
  else if (opts.boot === '2') s += ', then boot disk 2';
  if (opts.reboot) s += ' and reboot';
  return s;
}

function bootOkLabel(opts) {
  const base = opts.disk === '0' ? 'Boot the memory OS' : 'Boot disk ' + opts.disk;
  return opts.reboot ? base + ' and reboot' : base;
}

function actionDanger(verb, opts) {
  const d = VERBS[verb].danger;
  if (typeof d === 'function') return d(opts);
  return !!d;
}

function actionOkLabel(verb, opts) {
  if (verb === 'install') return installOkLabel(opts);
  if (verb === 'boot') return bootOkLabel(opts);
  const ok = VERBS[verb].ok;
  if (typeof ok === 'function') return ok(opts.reboot);
  return verb === 'reboot' || !opts.reboot ? ok : ok + ' and reboot';
}

function whoList(ids, labels) {
  return h('ul', { class: 'who' }, ids.map((id, i) => h('li', {}, labels[i] === id ? code(id) : [labels[i], ' ', code(id)])));
}

// askActionChoices asks for disk and boot before install or boot. Cancel resolves null.
function askActionChoices(verb, who, ids, labels, running, machines) {
  const v = VERBS[verb];
  const names = whoList(ids, labels);
  const diskOpts = v.pickDisk === 'boot'
    ? BOOT_DISK_OPTS.filter(o => machines.every(m => m.BOOT_TARGETS.includes(o.value)))
    : INSTALL_DISK_OPTS.filter(o => o.value !== '1,2' || machines.every(m => allowed(m, 'install-both')));
  const diskSel = h('select', { id: 'action-disk', 'aria-label': 'Disk' }, diskOpts.map(o => h('option', { value: o.value }, o.text)));
  const bootSel = v.pickBoot ? h('select', { id: 'action-boot', 'aria-label': 'After install' },
    INSTALL_BOOT_OPTS.filter(o => !o.value || machines.every(m => allowed(m, 'install-boot'))).map(o => h('option', { value: o.value }, o.text))) : null;
  let okButton = null;
  const explain = h('div', {});
  const rebootInput = running ? h('input', { type: 'checkbox', checked: true }) : null;
  const read = () => ({
    disk: diskSel.value,
    boot: bootSel ? bootSel.value : '',
    reboot: rebootInput ? rebootInput.checked : false,
  });
  const paint = () => {
    const opts = read();
    okButton.textContent = actionOkLabel(verb, opts);
    okButton.className = 'btn ' + (actionDanger(verb, opts) ? 'wipe' : 'pri');
    explain.replaceChildren(...(verb === 'install' ? installExplain(opts.disk, opts.boot) : [bootExplain(opts.disk)]));
  };
  diskSel.addEventListener('change', paint);
  if (bootSel) bootSel.addEventListener('change', paint);
  if (rebootInput) rebootInput.addEventListener('change', paint);
  const rebootBox = rebootInput ? h('label', { class: 'box' }, rebootInput, 'Reboot now') : null;
  const form = h('form', { method: 'dialog' },
    h('h2', { id: 'dlg-t' }, `${v.title} ${who}?`),
    replaceNote(), explain, names,
    h('label', { class: 'field' }, h('span', {}, verb === 'install' ? 'Wipe and install on' : 'Boot target'), diskSel),
    bootSel ? h('label', { class: 'field' }, h('span', {}, 'After install'), bootSel) : null,
    rebootBox,
    h('div', { class: 'foot' }, h('button', { class: 'btn', value: 'cancel' }, 'Cancel'), okButton = h('button', { class: 'btn pri', value: 'ok' }, '')));
  paint();
  const dlg = $('#dlg');
  dlg.replaceChildren(form);
  dlg.returnValue = '';
  return new Promise(resolve => {
    dlg.addEventListener('close', () => resolve(dlg.returnValue === 'ok' ? read() : null), { once: true });
    dlg.showModal();
  });
}

// act does one action on machines, with labels the names to show. The dialog asks first and names the machines with ids.
// It asks the API without yes first. It resolves when the person and the API are done: null when nothing was sent,
// else {done, reboot}.
async function act(verb, machines) {
  const ids = machines.map(m => m.INSTANCE_ID);
  const labels = machines.map(label);
  const running = machines.some(m => m.EC2_STATE === 'running');
  const v = VERBS[verb];
  const who = labels.length === 1 ? labels[0] : plural(ids.length, 'machine');
  let opts = { reboot: !!v.reboots };
  if (v.pickDisk) {
    const go = await askActionChoices(verb, who, ids, labels, running, machines);
    if (!go) return null;
    opts = go;
  } else if (v.confirm || v.box || v.reboots) {
    const names = whoList(ids, labels);
    const parts = [];
    if (v.text) parts.push(h('p', {}, v.text));
    parts.push(names);
    const go = await ask({ title: `${v.title} ${who}?`, parts, ok: v.ok, danger: v.danger, reboot: v.box && running ? true : undefined });
    if (!go) return null;
    if (v.box) ({ reboot: opts.reboot } = go);
  }
  return send(verb, ids, opts, false, who);
}

function actionFailure(e) {
  const parts = sentences(e);
  if (e.status === 412) parts.push(h('p', {}, 'Start the action again to review a new preview.'));
  return parts;
}

async function send(verb, ids, opts, yes, who, confirmation) {
  const v = VERBS[verb];
  const reboot = !!opts.reboot;
  const body = { ids, yes: !!yes, confirmation };
  if (TAKES_REBOOT.has(verb)) body.reboot = reboot;
  if (opts.disk != null && opts.disk !== '') body.disk = String(opts.disk);
  if (opts.boot) body.boot = String(opts.boot);
  try {
    const r = await api('POST', 'instances/' + verb, body);
    toast(r.output);
    return { done: true, reboot, beforeReboot: r.status_before_reboot };
  } catch (e) {
    if (!(e instanceof ApiError)) throw e;
    if (e.status === 409 && e.needYes && !yes) {
      const go = await ask({ title: `${v.title} ${who}?`, parts: sentences(e), ok: actionOkLabel(verb, opts), danger: actionDanger(verb, opts) });
      return go ? send(verb, ids, opts, true, who, e.confirmation) : { done: false, reboot: false };
    }
    await ask({ title: `${v.title} ${who}`, parts: actionFailure(e) });
    return { done: false, reboot: false };
  }
}

// confirmThen asks, then runs the call. An error shows its sentences, and the dialog has no button that goes on.
async function confirmThen(title, parts, ok, call) {
  if (!await ask({ title, parts, ok, danger: true })) return null;
  try {
    return await call();
  } catch (e) {
    if (!(e instanceof ApiError)) throw e;
    await ask({ title: 'Not done', parts: sentences(e) });
    return null;
  }
}

/* ---------- the shell ---------- */
const bucketInfo = api('GET', 'bucket').catch(e => { toast(e.message); return null; });
const counts = {};
const countSeq = {};
let lastRead = '';

// setCount sets a count that a page has just read. A read of the count that started before is dropped.
function setCount(key, value) {
  countSeq[key] = (countSeq[key] || 0) + 1;
  counts[key] = value;
  drawNav();
}

function drawNav() {
  const item = (page, text, ic) => h('li', {}, h('a', { href: '#/' + page, 'data-page': page }, icon(ic), text,
    counts[page] == null ? null : h('span', { class: 'num' + (page === 'check' && counts[page] ? ' on' : '') }, counts[page])));
  $('#nav').replaceChildren(h('h2', {}, 'Fleet'), h('ul', {}, item('machines', 'Machines', 'machines'), item('standby', 'Standby', 'clock')),
    h('h2', {}, 'Bucket'), h('ul', {}, item('definitions', 'Definitions', 'definitions'), item('scripts', 'Scripts', 'scripts'), item('check', 'Check', 'check')));
  markNav();
}

function markNav() {
  const first = location.hash.replace(/^#\/?/, '').split(/[/?]/)[0];
  const page = first.startsWith('new-') ? first.slice(4) + 's' : first;
  for (const a of document.querySelectorAll('.side a[data-page]')) {
    if (a.dataset.page === page) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  }
}

function setCrumbs(parts) {
  $('#crumbs').replaceChildren(...parts.map(([text, href], i) => h('li', {}, href && i < parts.length - 1 ? link(href, text) : h('span', {}, text))));
}

function read() {
  lastRead = new Date().toLocaleTimeString();
  $('#read').textContent = lastRead;
}

// loadCounts reads the lists for the numbers in the navigation. A failure shows in the number.
async function loadCounts() {
  const get = async (key, path, count) => {
    const mine = countSeq[key] = (countSeq[key] || 0) + 1;
    let value;
    try {
      value = count(await api('GET', path));
    } catch (e) {
      value = '!';
      $('.side').title = e.message;
    }
    if (countSeq[key] !== mine) return;
    counts[key] = value;
    drawNav();
  };
  await Promise.all([
    get('machines', 'instances', r => r.length),
    get('definitions', 'definitions', r => r.length),
    get('scripts', 'scripts', r => r.length),
    get('check', 'check', r => r.FINDINGS.length),
  ]);
}

// sectionMenu is the list of the sections of a page. A click goes to the section, and does not change the route.
function sectionMenu(items) {
  const links = items.map(([id, text]) => h('a', { href: location.hash, onclick: e => {
    e.preventDefault();
    $('#' + id).scrollIntoView();
    links.forEach(l => l.removeAttribute('aria-current'));
    e.currentTarget.setAttribute('aria-current', 'true');
  } }, text));
  return h('nav', { class: 'menu2', 'aria-label': 'Sections of this page' }, h('ul', {}, links.map(a => h('li', {}, a))));
}

/* ---------- Machines ---------- */
const GROUP_ORDER = ['needs', 'moving', 'parked', 'up', 'off'];

// Both roles and instances have prefixes at the root of the bucket. The branch
// between them shows a membership reported by Go, not a nested S3 path.
const rolePrefix = m => m.ROLE_ID && m.ROLE ? 'teams/' + m.ROLE + '/' : '';
const definitionPrefix = name => 'definitions/' + name + '/';

function machinePaths(m) {
  const prefix = 'instances/' + m.INSTANCE_ID + '/';
  return {
    prefix,
    membership: marker(m) ? prefix + marker(m) : '',
    claim: m.USED ? 'used/' + m.INSTANCE_ID : '',
    prepare: m.PREPARING ? prefix + 'prepare' : '',
    requests: requestFiles(m).map(file => prefix + file),
  };
}

function mapMachine(m) {
  const paths = machinePaths(m);
  const path = (name, value) => [h('dt', {}, name), h('dd', {}, value)];
  const defs = definitionsOf(m);
  return h('li', {}, h('div', { class: 'map-machine' },
    h('div', {},
      h('div', { class: 'title' }, link('#/machines/' + m.INSTANCE_ID, [icon('machines'), label(m)], 'name'), pill(m)),
      h('div', { class: 'prefix' }, code(paths.prefix), requestPills(m), m.PREPARING && h('span', { class: 'tag' }, 'Preparing'))),
    bootSummary(m),
    h('details', { class: 'paths' },
      h('summary', {}, 'Paths', h('span', { class: 'sr' }, ' for ' + label(m)), icon('down')),
      h('dl', {},
        path('Membership', paths.membership ? code(paths.membership) : 'No single marker reported'),
        path('Claim', paths.claim ? code(paths.claim) : claimed(m)),
        paths.prepare && path('Preparation', code(paths.prepare)),
        paths.requests.map(file => path('Request', code(file))),
        defs.length ? path('Definition references', defs.map(d => link('#/definitions/' + d, code(definitionPrefix(d))))) : null)),
    issueLines(m)));
}

function s3Map(rows) {
  const bucket = h('strong', {}, '…');
  bucketInfo.then(b => { bucket.textContent = b ? 's3://' + b.name : 'Bucket unavailable'; });
  const branches = new Map();
  for (const m of rows) {
    const key = marker(m);
    if (!branches.has(key)) branches.set(key, []);
    branches.get(key).push(m);
  }
  const branch = members => {
    const first = members[0];
    const role = rolePrefix(first);
    const name = role || marker(first) || 'No single marker reported';
    const list = h('ul', { class: 'members' }, members.map(mapMachine));
    const toggle = h('button', { type: 'button', class: 'group', 'aria-expanded': 'true', onclick: () => {
      list.hidden = !list.hidden;
      toggle.setAttribute('aria-expanded', String(!list.hidden));
    } },
      h('span', { class: 'group-head' }, icon(role ? 'folder' : 'map'), role ? 'Role prefix' : 'Membership',
        h('span', { class: 'num' }, members.length), icon('down')),
      code(name), bar(members));
    return h('li', { class: role ? 'branch' : 'branch logical' }, toggle, list);
  };
  return h('section', { class: 's3-map', 'aria-label': 'S3 map' },
    h('div', { class: 'map-head' }, h('div', { class: 'root' }, icon('bucket'), bucket),
      h('div', { class: 'legend' }, h('span', {}, 'S3 prefix'), h('span', {}, 'Membership link'), h('span', {}, 'Boot · now → requested'))),
    h('ul', { class: 'branches' }, [...branches.values()].map(branch)));
}

async function machinesPage(_, params) {
  const rows = await api('GET', 'instances');
  setCount('machines', rows.length);
  if (!rows.length) {
    const node = h('div', {}, h('div', { class: 'head' }, h('h1', { tabindex: -1 }, 'Machines')), h('p', { class: 'none' }, 'No machines'));
    return { title: 'Machines', crumbs: [['Machines']], node };
  }
  const view = {
    layout: params.get('view') === 'map' ? 'map' : 'list', state: params.get('state') || '',
    q: params.get('q') || '', def: params.get('def') || '', pending: params.get('pending') === '1',
  };
  const chosen = new Set();
  const defs = [...new Set(rows.flatMap(m => definitionsOf(m)))].sort();
  const sorted = [...rows].sort((a, b) => GROUP_ORDER.indexOf(stateOf(a).group) - GROUP_ORDER.indexOf(stateOf(b).group) || label(a).localeCompare(label(b)));
  const tools = h('div', { class: 'tools' });
  const count = h('span', { class: 'end', id: 'count', role: 'status' });
  const chips = h('div', { class: 'chips', role: 'group', 'aria-label': 'Show machines by state' });
  const tbody = h('tbody', { id: 'rows' });
  const all = h('input', { type: 'checkbox', id: 'sel-all', 'aria-label': 'Select all machines shown' });
  const results = h('div');
  const table = h('table', { class: 'tbl', id: 'fleet' }, h('caption', { class: 'sr' }, 'Machines'),
    h('thead', {}, h('tr', {}, h('td', { class: 'c-sel' }, h('label', { class: 'box' }, all, h('span', {}, 'Select all'))),
      ['Machine', 'State', 'Boot · now → requested', 'Hold / install', 'Disks'].map(t => h('th', { scope: 'col' }, t)), h('td'),
      h('th', { class: 'sr', scope: 'col' }, 'Problems'))), tbody);
  const layouts = h('div', { class: 'layouts', role: 'group', 'aria-label': 'Machines view' });
  for (const [value, title] of [['list', 'List'], ['map', 'S3 map']]) {
    layouts.append(h('button', { type: 'button', value, onclick: () => {
      if (view.layout === value) return;
      chosen.clear();
      view.layout = value;
      keep();
      draw();
    } }, icon(value), title));
  }

  const shown = () => sorted.filter(m => {
    const s = stateOf(m);
    const text = [label(m), ...Object.values(machinePaths(m)).flat(), rolePrefix(m), m.ROLE_ID,
      ...definitionsOf(m).map(definitionPrefix), s.label, m.STATUS, m.SYNC, m.CURRENT_BOOT, m.REQUESTED_BOOT,
      m.DISK1, m.DISK2, m.NEXTBOOT, ...errorsOf(m), ...warningsOf(m)].join(' ').toLowerCase();
    return (!view.state || s.group === view.state) && (!view.def || definitionsOf(m).includes(view.def)) &&
      (!view.pending || pendingRequest(m)) && text.includes(view.q.toLowerCase().trim());
  });

  const keep = () => {
    const p = new URLSearchParams();
    if (view.layout === 'map') p.set('view', 'map');
    if (view.state) p.set('state', view.state);
    if (view.q) p.set('q', view.q);
    if (view.def) p.set('def', view.def);
    if (view.pending) p.set('pending', '1');
    history.replaceState(null, '', '#/machines' + (p.size ? '?' + p : ''));
  };

  const drawTools = () => {
    const find = h('input', { id: 'q', type: 'search', 'aria-label': 'Find by name, ID, role, definition, image, state or S3 path', placeholder: 'Find by name, ID, role or S3 path', value: view.q,
      oninput: e => { view.q = e.target.value; keep(); draw(false); } });
    const def = h('select', { id: 'def', 'aria-label': 'Definition', onchange: e => { view.def = e.target.value; keep(); draw(false); } },
      h('option', { value: '' }, 'All definitions'), defs.map(d => h('option', { selected: d === view.def }, d)));
    const pending = h('input', { type: 'checkbox', id: 'pending', checked: view.pending, onchange: e => { view.pending = e.target.checked; keep(); draw(false); } });
    if (chosen.size) {
      const machines = [...chosen].map(id => rows.find(m => m.INSTANCE_ID === id));
      const limited = machines.find(m => m.ACTION_LIMIT);
      tools.replaceChildren(h('b', {}, plural(chosen.size, 'machine') + ' selected'),
        ...(limited ? [h('span', { class: 'lines' }, label(limited) + ': ' + actionLimit(limited))] : []),
        h('div', { class: 'btns' }, ['hold', 'boot', 'reboot', 'install'].filter(v => machines.every(m => allowed(m, v)))
          .map(v => actionButton({ class: v === 'install' ? 'btn sm bad' : 'btn sm', onclick: () => actThenRoute(v, machines) }, VERBS[v].title)),
          h('button', { class: 'btn sm bare', type: 'button', onclick: () => { chosen.clear(); draw(); all.focus(); } }, 'Clear the selection')));
    } else {
      tools.replaceChildren(h('div', { class: 'find' }, icon('search'), find), h('label', {}, h('span', { class: 'sr' }, 'Definition'), def),
        h('label', { class: 'box' }, pending, 'Pending requests only'), count);
    }
  };

  // draw fills the active view. With full it also draws the tools again, which a keystroke in the find box must not do.
  const draw = (full = true) => {
    const list = shown();
    // A machine that the filter hides is not chosen any more.
    const hidden = [...chosen].filter(id => !list.some(m => m.INSTANCE_ID === id));
    hidden.forEach(id => chosen.delete(id));
    if (full || hidden.length) drawTools();
    for (const chip of chips.children) chip.setAttribute('aria-pressed', String(view.state === chip.value));
    for (const button of layouts.children) button.setAttribute('aria-pressed', String(view.layout === button.value));
    count.textContent = list.length === rows.length ? plural(list.length, 'machine') : `${list.length} of ${rows.length} shown`;
    if (view.layout === 'map') {
      tbody.replaceChildren();
      results.replaceChildren(list.length ? s3Map(list) : h('p', { class: 'none' }, 'No machine matches.'));
      return;
    }
    if (!table.isConnected) results.replaceChildren(table);
    tbody.replaceChildren(...list.map(m => h('tr', {},
      h('td', { class: 'c-sel' }, h('input', { type: 'checkbox', 'aria-label': 'Select ' + label(m), checked: chosen.has(m.INSTANCE_ID),
        onchange: e => { e.target.checked ? chosen.add(m.INSTANCE_ID) : chosen.delete(m.INSTANCE_ID); drawTools(); updateSelection(list); } })),
      h('td', { 'data-l': 'Machine' }, link('#/machines/' + m.INSTANCE_ID, label(m), 'name'), h('span', { class: 'sub mono' }, m.INSTANCE_ID),
        h('span', { class: 'sub lines' }, m.ROLE || membership(m), m.PREPARING ? ' · Preparing' : '')),
      h('td', { 'data-l': 'State' }, pill(m), h('span', { class: 'sub' }, 'SSM · ', m.SSM_LAST_PING ? agoText(m.SSM_LAST_PING) : m.SSM || 'not read')),
      h('td', { 'data-l': 'Boot' }, bootSummary(m)),
      h('td', { 'data-l': 'Hold / install' }, filePills(m)),
      h('td', { 'data-l': 'Disks' }, diskCell(m)),
      h('td', { class: 'c-act' }, m.EC2_STATE === 'terminated' ? actionButton({ class: 'btn sm', onclick: () => actThenRoute('forget', [m]) }, 'Forget')
        : link('#/machines/' + m.INSTANCE_ID, ['Open', icon('right')], 'open')),
      h('td', { 'data-l': 'Problems' }, issueLines(m)))));
    if (!list.length) tbody.replaceChildren(h('tr', {}, h('td', { colSpan: 8, class: 'none' }, 'No machine matches.')));
    updateSelection(list);
  };
  const updateSelection = list => {
    const on = list.filter(m => chosen.has(m.INSTANCE_ID)).length;
    all.disabled = !list.length;
    all.checked = list.length > 0 && on === list.length;
    all.indeterminate = on > 0 && on < list.length;
  };
  all.addEventListener('change', () => {
    for (const m of shown()) all.checked ? chosen.add(m.INSTANCE_ID) : chosen.delete(m.INSTANCE_ID);
    draw();
  });

  const counted = { '': rows.length };
  for (const m of rows) {
    const group = stateOf(m).group;
    counted[group] = (counted[group] || 0) + 1;
  }
  for (const [g, text] of Object.entries({ '': 'All', ...GROUPS })) {
    chips.append(h('button', { class: 'chip', type: 'button', value: g, onclick: () => { view.state = g; keep(); draw(false); } },
      g && h('span', { class: 'dot ' + g }), text + ' ', h('b', {}, counted[g] || 0)));
  }
  const node = h('div', { class: 'machines' },
    h('div', { class: 'head' }, h('h1', { tabindex: -1 }, 'Machines'), layouts),
    chips, tools, results);
  return { title: 'Machines', crumbs: [['Machines']], node, after: () => draw() };
}

/* ---------- workflows on one machine. Advice and watch read S3 through the API; actions reboot once then watch. ---------- */
let wfWatching = null;

const WORKFLOW_BOOT_OPTS = [
  { value: '', text: 'Boot the newly installed OS' },
  { value: '1', text: 'Boot disk 1 after install' },
  { value: '2', text: 'Boot disk 2 after install' },
];

function stopWorkflowWatch() {
  if (wfWatching) clearTimeout(wfWatching.timer);
  wfWatching = null;
}

function wfWatchAlive(w) {
  return wfWatching === w && generation === w.gen;
}

function supersedeMachineWatches() {
  stopWorkflowWatch();
  stopWatch();
}

function setWorkflowOut(text) {
  const el = $('#workflow-out');
  if (!el) return;
  el.replaceChildren(text ? h('pre', { class: 'lines' }, text) : faint('Nothing yet.'));
}

function setWorkflowWatchNote(kind, ...kids) {
  const el = $('#workflow-watch-note');
  if (!el) return;
  el.replaceChildren(kind ? note(kind, kind === 'bad' ? 'error' : kind === 'ok' ? 'check' : kind === 'warn' ? 'warn' : 'info', ...kids) : null);
}

function workflowExplain(verb, opts) {
  const kids = [];
  if (verb === 'setup') kids.push(h('p', {}, 'The memory OS wipes every attached OS disk and installs stage 1 and stage 2 on each. What is on those disks is lost. It boots disk 1 when the install finishes.'));
  else if (verb === 'deploy') kids.push(h('p', {}, `The memory OS wipes disk ${opts.disk} and installs stage 1 and stage 2 there. What is on disk ${opts.disk} is lost.`));
  else if (verb === 'boot') {
    if (opts.disk === '0') kids.push(h('p', {}, 'Boot the memory OS and install nothing. Any hold and any queued install on either disk are removed first.'));
    else kids.push(h('p', {}, `Boot disk ${opts.disk} and install nothing. Any hold and any queued install on either disk are removed first.`));
  } else if (verb === 'repair') kids.push(h('p', {}, 'Write hold and reboot once. Neither OS disk is wiped.'));
  else if (verb === 'resume') kids.push(h('p', {}, 'Remove hold when it is set and do what the other files in S3 say.'));
  if (opts.definition) {
    kids.push(replaceNote());
    kids.push(h('p', { class: 'soft' }, `Each disk it installs gets definition ${opts.definition} and nothing else in its own definition file.`));
  }
  if (verb === 'deploy' && opts.boot) kids.push(h('p', {}, `After the install it boots disk ${opts.boot}.`));
  return kids;
}

function workflowOkLabel(verb, opts) {
  if (verb === 'setup') return 'Set up and reboot';
  if (verb === 'deploy') {
    let s = 'Wipe disk ' + opts.disk + ' and deploy';
    if (opts.boot) s += ', then boot disk ' + opts.boot;
    return s + ' and reboot';
  }
  if (verb === 'boot') return (opts.disk === '0' ? 'Boot the memory OS' : 'Boot disk ' + opts.disk) + ' and reboot';
  if (verb === 'repair') return 'Repair and reboot';
  if (verb === 'resume') return 'Resume and reboot';
  return verb;
}

function readWorkflowFields(verb, disk2Available) {
  const opts = {};
  if (verb === 'deploy' || verb === 'boot') {
    const disk = $('#workflow-disk')?.value ?? '';
    if (verb === 'deploy' && disk !== '1' && disk !== '2') return { err: 'Choose disk 1 or disk 2 first.' };
    if (verb === 'boot' && !disk) return { err: 'Choose a boot target first.' };
    if (disk === '2' && !disk2Available) return { err: 'Disk 2 is not attached on this machine.' };
    opts.disk = disk;
  }
  if (verb === 'setup' || verb === 'deploy') {
    const definition = $('#workflow-definition')?.value ?? '';
    if (definition) opts.definition = definition;
  }
  if (verb === 'deploy') {
    const boot = $('#workflow-boot')?.value ?? '';
    if (boot) opts.boot = boot;
  }
  return { opts };
}

async function sendWorkflow(verb, id, opts, yes, who, mine, confirmation) {
  try {
    const r = await api('POST', 'workflows/' + id + '/' + verb, { ...opts, yes: !!yes, confirmation });
    if (mine !== generation) return { done: true };
    toast(r.output);
    setWorkflowOut(r.output);
    return { done: true };
  } catch (e) {
    if (!(e instanceof ApiError)) throw e;
    if (mine !== generation) return { done: false };
    if (e.status === 409 && e.needYes && !yes) {
      const go = await ask({ title: `Workflow ${verb} ${who}?`, parts: sentences(e), ok: workflowOkLabel(verb, opts), danger: verb !== 'repair' && verb !== 'resume' });
      return go ? sendWorkflow(verb, id, opts, true, who, mine, e.confirmation) : { done: false };
    }
    setWorkflowOut([e.message, e.output].filter(Boolean).join('\n'));
    await ask({ title: `Workflow ${verb} ${who}`, parts: actionFailure(e) });
    return { done: false };
  }
}

function workflowWatchNote(code, output) {
  if (code === 0) return ['ok', h('span', { class: 'lines' }, 'Workflow done.\n', output || '')];
  if (code === 1) return ['bad', h('span', { class: 'lines' }, 'Workflow failed.\n', output || '')];
  if (code === 2) return ['warn', h('span', { class: 'lines' }, 'Could not read the machine for workflow watch.\n', output || '')];
  return ['info', h('span', { class: 'lines' }, 'Not finished yet.\n', output || '')];
}

function paintWorkflowWatch(data, fresh) {
  if (data.code === 0 && fresh && (fresh.DISK1_INSTALL || fresh.DISK2_INSTALL)) {
    const message = holdActive(fresh) ? 'The memory OS is on hold. An install is still pending.' : 'An install is still pending.';
    setWorkflowWatchNote('warn', message);
    setWorkflowOut(message);
    return;
  }
  const [kind, ...kids] = workflowWatchNote(data.code, data.output);
  setWorkflowWatchNote(kind, ...kids);
  setWorkflowOut(data.output || '');
}

function startWorkflowWatch(page, id) {
  supersedeMachineWatches();
  const w = { id, gen: generation };
  wfWatching = w;
  setWorkflowWatchNote('info', 'Following the workflow. One read every 3 seconds until it is done, failed, or cannot be read.');
  const tick = async () => {
    if (!wfWatchAlive(w)) return;
    let data;
    try {
      data = await api('GET', 'workflows/' + id + '/watch');
    } catch (e) {
      if (!wfWatchAlive(w)) return;
      stopWorkflowWatch();
      setWorkflowWatchNote('warn', h('span', { class: 'lines' }, 'Reading workflow watch failed: ' + e.message + '\n'));
      return;
    }
    if (!wfWatchAlive(w)) return;
    if (data.code === 0 || data.code === 1 || data.code === 2) {
      let fresh;
      try {
        fresh = await refreshMachinePage(page, id, () => wfWatchAlive(w));
      } catch (e) {
        if (!wfWatchAlive(w)) return;
        stale = true;
        lockActions();
        page.node.prepend(note('warn', 'warn', h('span', { class: 'lines' }, 'Reading the current machine status failed: ' + e.message + '\nThis page is old.\n'),
          h('button', { class: 'btn sm', type: 'button', onclick: () => route() }, 'Read it again')));
      }
      if (!wfWatchAlive(w)) return;
      if (fresh || data.code !== 0) paintWorkflowWatch(data, fresh);
      else setWorkflowWatchNote('warn', 'Could not verify the current request.');
      stopWorkflowWatch();
      return;
    }
    paintWorkflowWatch(data);
    w.timer = setTimeout(tick, 3000);
  };
  tick();
}

async function runWorkflow(page, m, verb) {
  return exclusive(async () => {
    const fields = readWorkflowFields(verb, disk2PhysicallyAttached(m));
    if (fields.err) {
      toast(fields.err);
      return;
    }
    const opts = fields.opts;
    const who = label(m);
    const id = m.INSTANCE_ID;
    const running = m.EC2_STATE === 'running';
    const parts = [...workflowExplain(verb, opts), whoList([id], [who])];
    if (running) parts.push(h('p', {}, 'EC2 reboots ', code(id), ' once. Nothing else reboots it from here.'));
    const go = await ask({
      title: `${verb === 'boot' ? 'Boot now' : verb[0].toUpperCase() + verb.slice(1)} ${who}?`,
      parts,
      ok: running ? workflowOkLabel(verb, opts) : workflowOkLabel(verb, opts).replace(' and reboot', ''),
      danger: verb === 'setup' || verb === 'deploy' || (verb === 'boot' && opts.disk !== '0'),
    });
    if (!go) return;
    const mine = generation;
    const r = await sendWorkflow(verb, id, opts, false, who, mine);
    if (!r?.done || mine !== generation) return;
    supersedeMachineWatches();
    try {
      await refreshMachinePage(page, id);
    } catch (e) {
      if (mine !== generation) return;
      stale = true;
      lockActions();
      page.node.prepend(note('warn', 'warn', h('span', { class: 'lines' }, 'The workflow was sent, but reading the machine again failed: ' + e.message + '\nThis page is old.\n'),
        h('button', { class: 'btn sm', type: 'button', onclick: () => route() }, 'Read it again')));
      return;
    }
    if (mine === generation) startWorkflowWatch(page, id);
  });
}

async function runWorkflowAdvice(m) {
  return exclusive(async () => {
    const mine = generation;
    try {
      const r = await api('GET', 'workflows/' + m.INSTANCE_ID);
      if (mine !== generation) return;
      setWorkflowOut(r.output);
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      if (mine !== generation) return;
      setWorkflowOut([e.message, e.output].filter(Boolean).join('\n'));
    }
  });
}

async function runWorkflowWatchManual(m) {
  return exclusive(async () => {
    const mine = generation;
    try {
      const data = await api('GET', 'workflows/' + m.INSTANCE_ID + '/watch');
      if (mine !== generation) return;
      const fresh = data.code === 0 ? await api('GET', 'instances/' + m.INSTANCE_ID) : null;
      if (mine === generation) paintWorkflowWatch(data, fresh);
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      if (mine !== generation) return;
      setWorkflowWatchNote('warn', h('span', { class: 'lines' }, 'Reading workflow watch failed: ' + e.message + '\n', e.output || ''));
    }
  });
}

function workflowSection(m, definitions, page, diskOpts) {
  const wf = (verb, text, cls = '') => allowed(m, verb === 'boot' ? 'workflow-boot' : verb) &&
    actionButton({ class: 'btn sm ' + cls, disabled: !running, onclick: () => runWorkflow(page, m, verb) }, text);
  const gone = isGone(m);
  const running = m.EC2_STATE === 'running';
  const diskSel = h('select', { id: 'workflow-disk', 'aria-label': 'Workflow disk' }, diskOpts.map(o => h('option', { value: o.value }, o.text)));
  const defSel = h('select', { id: 'workflow-definition', 'aria-label': 'Workflow definition' },
    h('option', { value: '' }, 'Use each disk lookup'), definitions.map(n => h('option', { value: n }, n)));
  const bootOpts = WORKFLOW_BOOT_OPTS.filter(o => o.value !== '2' || disk2PhysicallyAttached(m));
  const bootSel = h('select', { id: 'workflow-boot', 'aria-label': 'Boot after deploy' }, bootOpts.map(o => h('option', { value: o.value }, o.text)));
  return h('section', { class: 'sec', id: 's-workflows' }, h('h2', {}, 'Workflows'),
    allowed(m, 'setup') && h('p', { class: 'soft' }, 'One path: write S3, reboot once, then follow until the goal runs. Setup wipes every attached OS disk. Deploy and boot use the disk selector. Definition applies to setup and deploy only.'),
    allowed(m, 'setup') && h('div', { class: 'stack' },
      h('label', { class: 'field' }, h('span', {}, 'Disk'), diskSel),
      h('label', { class: 'field' }, h('span', {}, 'Definition'), defSel),
      h('label', { class: 'field' }, h('span', {}, 'After deploy'), bootSel)),
    h('div', { class: 'btns' },
      actionButton({ class: 'btn sm', disabled: gone, onclick: () => runWorkflowAdvice(m) }, 'Advice'),
      wf('setup', 'Setup', 'bad'),
      wf('deploy', 'Deploy', 'bad'),
      wf('boot', 'Boot now'),
      wf('repair', 'Repair'),
      wf('resume', 'Resume'),
      actionButton({ class: 'btn sm', disabled: gone, onclick: () => runWorkflowWatchManual(m) }, 'Watch')),
    h('div', { id: 'workflow-watch-note' }),
    h('div', { id: 'workflow-out' }, faint('Nothing yet.')));
}

/* ---------- Machine ---------- */
let watching = null;
const moving = m => stateOf(m).group === 'moving';
function statusLogLines(m) {
  const log = m.STATUS_LOG;
  if (!log) return [];
  return Array.isArray(log) ? log.map(String) : [];
}

function statusWatchKey(m) {
  return [m.STATUS, m.STATUS_SINCE, m.STATUS_COMMIT, m.SYNC, m.CURRENT_BOOT, m.REQUESTED_BOOT, m.HOLD, m.DISK1_INSTALL, m.DISK2_INSTALL].join('\n');
}

function nextBootFacts(m) {
  const line = (fact, value) => h('tr', {}, h('th', { scope: 'row' }, fact), h('td', { class: 'wide full', 'data-l': 'Value' }, value));
  const sync = !m.SYNC ? faint('unknown')
    : m.SYNC === 'needs a reboot' ? h('span', {}, m.SYNC, ' ', faint('(reboot to apply S3))'))
    : m.SYNC;
  const install = (n, on) => line(`Disk ${n} install`, on ? h('span', {}, 'queued ', faint(agoText(m[`DISK${n}_INSTALL_SINCE`]))) : faint('not queued'));
  const errs = errorsOf(m);
  return h('table', { class: 'tbl mx' }, h('caption', { class: 'sr' }, 'What S3 asks for on the next boot'),
    h('tbody', {},
      line('Requested boot', h('span', { class: 'mono' }, diskBootName(m.REQUESTED_BOOT || 'disk0'))),
      line('Hold', m.HOLD ? h('span', {}, 'yes ', faint(agoText(m.HOLD_SINCE))) : faint('no')),
      install(1, m.DISK1_INSTALL),
      disk2OnPage(m) ? install(2, m.DISK2_INSTALL) : null,
      line('Next boot after install', m.NEXTBOOT ? h('span', { class: 'mono' }, diskBootName(m.NEXTBOOT)) : faint('none')),
      line('Sync with status', sync),
      errs.length ? line('Bucket errors', h('span', { class: 'lines' }, errs.join('\n'))) : null));
}

// actThenRoute does an action on machines of a list, and reads the page again. An answer that comes after the
// operator has gone to another page does nothing there.
function actThenRoute(verb, machines, to) {
  return exclusive(async () => {
    const mine = generation;
    const r = await act(verb, machines);
    if (r?.done && mine === generation) {
      if (to) location.hash = to;
      else route();
    }
  });
}

function stopWatch() {
  if (watching) {
    clearTimeout(watching.timer);
    clearTimeout(watching.deadline);
  }
  watching = null;
}

// After a reboot, changes to request markers alone cannot prove a fresh boot.
function startWatch(page, m, beforeReboot = null) {
  stopWatch();
  const w = { key: statusWatchKey(m), same: 0, state: 'reading' };
  watching = w;
  const tick = async () => {
    let fresh;
    try {
      fresh = await api('GET', 'instances/' + m.INSTANCE_ID);
    } catch (e) {
      if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
      if (watching !== w) return;
      stopWatch();
      $('#main').prepend(errorNote(e));
      return;
    }
    if (watching !== w) return;
    m = fresh;
    read();
    const key = statusWatchKey(m);
    const updated = beforeReboot === null || (m.STATUS && Date.parse(m.STATUS_SINCE) > (Date.parse(beforeReboot) || 0));
    w.same = updated && key === w.key ? w.same + 1 : 0;
    w.key = key;
    if (!moving(m) && w.same >= 2) stopWatch();
    else w.timer = setTimeout(tick, 3000);
    paintMachine(page, m, watching ? w.state : null);
  };
  w.timer = setTimeout(tick, 3000);
  w.deadline = setTimeout(() => {
    stopWatch();
    paintMachine(page, m, 'gave up');
  }, 5 * 60 * 1000);
  return w;
}

async function machinePage(id) {
  stopWatch();
  stopWorkflowWatch();
  let m;
  try {
    m = await api('GET', 'instances/' + id);
  } catch (e) {
    if (!(e instanceof ApiError) || !e.message.startsWith('EC2 does not know')) throw e;
    return { title: id, crumbs: [['Machines', '#/machines'], [id]], node: h('div', {}, h('h1', {}, id), errorNote(e)) };
  }
  const page = { node: h('div', { id: 'machine' }) };
  page.definitions = await api('GET', 'definitions');
  page.forms = valuesForms(m, page.definitions, page);
  return { title: label(m), crumbs: [['Machines', '#/machines'], [label(m)]], node: page.node, after: () => {
    paintMachine(page, m, moving(m) && !wfWatching ? startWatch(page, m).state : null);
  } };
}

async function refreshMachinePage(page, id, still = null) {
  const mine = generation;
  const fresh = await api('GET', 'instances/' + id);
  if (mine !== generation || (still && !still())) return;
  read();
  paintMachine(page, fresh, watching ? watching.state : null);
  return fresh;
}

// actThenWatch does an action on the machine and reads it again. An answer that comes after the operator has gone to
// another page draws nothing there and starts no watch.
function actThenWatch(page, verb, m) {
  return exclusive(async () => {
    if (verb === 'clear-hold' && !m.HOLD) return;
    const mine = generation;
    const r = await act(verb, [m]);
    if (!r || mine !== generation || (!r.done && wfWatching)) return;
    if (r.done) supersedeMachineWatches();
    let fresh;
    try {
      fresh = await api('GET', 'instances/' + m.INSTANCE_ID);
    } catch (e) {
      if (mine !== generation) return;
      stale = true;
      lockActions();
      page.node.prepend(note('warn', 'warn', h('span', { class: 'lines' }, (r.done ? 'The action was done, but reading the machine again failed: ' : 'Reading the machine again failed: ') + e.message + '\nThis page is old.\n'),
        h('button', { class: 'btn sm', type: 'button', onclick: () => route() }, 'Read it again')));
      return;
    }
    if (mine !== generation) return;
    read();
    const watch = r.done && (r.reboot || moving(fresh));
    paintMachine(page, fresh, watch ? startWatch(page, fresh, r.reboot ? r.beforeReboot || '' : null).state : null);
  });
}

function paintMachine(page, m, watchState) {
  const openOwn = [1, 2].filter(d => $(`#s-own-${d}`)?.open);
  const id = m.INSTANCE_ID;
  if (page.formSync) for (const fn of page.formSync) fn(m);
  const button = (verb, text, cls = '') => allowed(m, verb) && actionButton({ class: 'btn ' + cls, onclick: () => actThenWatch(page, verb, m) }, text);
  const running = m.EC2_STATE === 'running';
  const banner = watchState === 'reading' ? note('info', 'clock', 'Reading again every 3 seconds, until the machine has settled. It stops after 5 minutes.')
    : watchState === 'gave up' ? note('warn', 'warn', 'The machine did not settle in 5 minutes, so the UI stopped reading it. ',
      h('button', { class: 'btn sm', type: 'button', onclick: () => route() }, 'Read it again')) : null;
  const factRow = (fact, value, from) => h('tr', {}, h('td', { 'data-l': 'Fact' }, h('b', {}, fact)), h('td', { class: 'wide full', 'data-l': 'Value' }, value), h('td', { 'data-l': 'Told by' }, from));
  const state = stateOf(m);
  const holdAction = m.HOLD && allowed(m, 'clear-hold') ? 'clear-hold' : 'hold';
  const primary = m.HOLD ? holdAction : state.group === 'needs' || !running ? 'hold' : 'reboot';
  const action = (verb, text) => button(verb, text || (typeof VERBS[verb].ok === 'string' ? VERBS[verb].ok : VERBS[verb].title), verb === primary ? 'pri' : '');

  const settingRow = (disk, key) => {
    const p = `DISK${disk}_`;
    const order = m[p + key + '_ORDER'];
    const val = m[p + key];
    return h('tr', {}, h('th', { scope: 'row' }, key),
      h('td', { 'data-l': 'Value' }, val ? h('span', { class: 'mono' }, val) : faint('not set'),
        order ? h('ol', { class: 'soft', style: 'margin:4px 0 0 18px' }, order.split(',').map(s => h('li', {}, s))) : null),
      h('td', { 'data-l': 'Comes from' }, m[p + key + '_FROM'] ? code(m[p + key + '_FROM']) : faint('no file')));
  };

  const diskSettingsTable = disk => h('table', { class: 'tbl mx' }, h('caption', { class: 'sr' }, `Resolved settings on disk ${disk}`),
    h('thead', {}, h('tr', {}, ['Key', 'Value', 'Comes from'].map(t => h('th', { scope: 'col' }, t)))),
    h('tbody', {},
      h('tr', {}, h('th', { scope: 'row' }, 'DEFINITION'),
        h('td', { 'data-l': 'Value' }, m['DISK' + disk + '_DEFINITION'] ? link('#/definitions/' + m['DISK' + disk + '_DEFINITION'], m['DISK' + disk + '_DEFINITION']) : faint('not set')),
        h('td', { 'data-l': 'Comes from' }, faint('lookup'))),
      ...SETTING_KEYS.map(k => settingRow(disk, k))));

  const requestRow = (file, set, since, about) => h('tr', {}, h('td', { 'data-l': 'File' }, code(file)),
    h('td', { 'data-l': 'Now' }, set ? [h('span', { class: 'tag' }, 'set'), ' ', h('span', { class: 'soft' }, agoText(since))] : faint('not set')),
    h('td', { class: 'wide full', 'data-l': 'What it does' }, about));

  const defMeta = n => {
    const def = m['DISK' + n + '_DEFINITION'];
    return h('span', {}, `disk ${n} `, def ? link('#/definitions/' + def, def) : faint('no definition'));
  };

  const top = [
    h('div', { class: 'head' }, h('div', {}, h('div', { class: 'title' }, h('h1', { tabindex: -1 }, label(m)), pill(m)),
      h('div', { class: 'meta' }, h('span', { class: 'mono' }, id), defMeta(1), disk2SettingsActive(m) ? defMeta(2) : null, h('span', {}, 'EC2: ' + m.EC2_STATE))),
      h('div', { class: 'btns' },
        action(holdAction),
        action('boot', 'Boot'),
        action('reboot', 'Reboot'),
        button('install', 'Install', 'bad'))),
    banner,
    m.ACTION_LIMIT && !errorsOf(m).includes(m.ACTION_LIMIT) && note('warn', 'info', actionLimit(m)),
    errorsOf(m).map(p => note('bad', 'error', h('span', { class: 'lines' }, p))),
    warningsOf(m).map(w => note('warn', 'warn', h('span', { class: 'lines' }, w))),
  ];

  const sections = [
    h('section', { class: 'sec', id: 's-now' }, h('h2', {}, 'Now'),
      report(m, state),
      h('table', { class: 'tbl' }, h('caption', { class: 'sr' }, 'What is known about ' + label(m)),
        h('thead', {}, h('tr', {}, ['Fact', 'Value', 'Told by'].map(t => h('th', { scope: 'col' }, t)))),
        h('tbody', {},
          factRow('Status', m.STATUS ? [h('span', { class: 'mono' }, m.STATUS), m.STATUS_SINCE ? h('span', { class: 'soft' }, ' · ', agoText(m.STATUS_SINCE)) : null] : faint('none'), 'status'),
          factRow('Status commit', m.STATUS_COMMIT ? code(m.STATUS_COMMIT) : 'unknown', 'status'),
          factRow('Running boot', m.CURRENT_BOOT ? h('span', { class: 'mono' }, diskBootName(m.CURRENT_BOOT)) : faint('unknown'), 'status'),
          factRow('Requested boot', h('span', { class: 'mono' }, diskBootName(m.REQUESTED_BOOT || 'disk0')), 'S3'),
          factRow('Sync', m.SYNC || faint('unknown'), 'utility'),
          factRow('Installed disk 1', installedImageLabel(m.DISK1), 'status'),
          factRow('Installed disk 2', disk2OnPage(m) ? h('span', {}, installedImageLabel(m.DISK2), !disk2PhysicallyAttached(m) ? h('span', { class: 'soft' }, ' · detached') : null) : faint('no disk 2'), 'status'),
          factRow('SSM agent', m.SSM_LAST_PING ? `${m.SSM}, last ping ${agoText(m.SSM_LAST_PING)}` : String(m.SSM ?? 'not read'), 'SSM'),
          factRow('Instance', m.EC2_STATE, 'EC2'),
          factRow('Membership', link('#/standby', membership(m)), 'S3'),
          factRow('Application role', m.ROLE || faint('none'), 'S3'),
          factRow('Role ID', m.ROLE_ID || faint('none'), 'S3'),
          factRow('ID claimed', claimed(m), 'S3'),
          factRow('Preparing', m.PREPARING ? 'Yes' : 'No', 'S3')))),
    h('section', { class: 'sec', id: 's-next' }, h('h2', {}, 'Next boot'), nextBootFacts(m)),
    !isGone(m) ? workflowSection(m, page.definitions || [], page, [
      { value: '', text: 'Choose disk' },
      { value: '0', text: 'Memory OS' },
      { value: '1', text: 'Disk 1' },
      ...(disk2PhysicallyAttached(m) ? [{ value: '2', text: 'Disk 2' }] : []),
    ]) : null,
    h('section', { class: 'sec', id: 's-request' }, h('h2', {}, 'Request in S3'),
      h('p', {}, code(`instances/${id}/`), ' Hold wins. Boot and install files must match one of the valid states.'),
      h('table', { class: 'tbl' }, h('caption', { class: 'sr' }, 'Request files of ' + label(m)),
        h('thead', {}, h('tr', {}, ['File', 'Now', 'What it does'].map(t => h('th', { scope: 'col' }, t)))),
        h('tbody', {},
          requestRow('hold', m.HOLD, m.HOLD_SINCE, 'Stay in the memory OS on the next boot. Wins over everything.'),
          requestRow('disk1/install', m.DISK1_INSTALL, m.DISK1_INSTALL_SINCE, 'Wipe disk 1 and install stage 1 and stage 2 there.'),
          disk2OnPage(m) ? requestRow('disk2/install', m.DISK2_INSTALL, m.DISK2_INSTALL_SINCE, 'Wipe disk 2 and install stage 1 and stage 2 there.') : null,
          m.NEXTBOOT ? requestRow(m.NEXTBOOT === 'disk2' ? 'disk2/nextboot' : 'disk1/nextboot', true, null, 'Boot this disk after every selected install finishes.') : null))),
    h('section', { class: 'sec', id: 's-values' }, h('h2', {}, 'Disk settings'),
      h('p', {}, 'For an assigned machine, disk settings and the definition the disk names override role settings. The role overrides its named definition. Common defaults come from ', code('default'), '.'),
      h('h3', {}, 'Disk 1'), diskSettingsTable(1), allowed(m, 'set') && page.forms[0],
      disk2SettingsActive(m) ? h('div', {}, h('h3', {}, 'Disk 2'), diskSettingsTable(2), allowed(m, 'set') && page.forms[1]) : null),
  ];
  const menuItems = [['s-now', 'Now'], ['s-next', 'Next boot']];
  if (!isGone(m)) menuItems.push(['s-workflows', 'Workflows']);
  menuItems.push(['s-request', 'Request'], ['s-values', 'Disk settings']);
  const menu = sectionMenu(menuItems);
  page.node.replaceChildren(...[top, h('div', { class: 'detail' }, menu, h('div', {}, sections))].flat(Infinity).filter(Boolean));
  for (const d of openOwn) {
    const el = $(`#s-own-${d}`, page.node);
    if (el) el.open = true;
  }
}

function report(m, state) {
  const lines = statusLogLines(m);
  const last = lines.at(-1);
  let reason = null;
  if (state.group === 'off') reason = 'EC2: ' + m.EC2_STATE;
  else if (m.STATUS === 'stays' && !m.HOLD && last && /staying in the memory OS|could not/i.test(last)) reason = lines.at(-2) || last;
  else if (lines.length) {
    const hit = lines.find(l => /stage2|stage 2|panic|installed|wipes|pull/i.test(l));
    if (hit && (state.group === 'needs' || osUp(m) || state.group === 'up')) reason = hit;
  }
  const detail = [m.STATUS, m.STATUS_SINCE && agoText(m.STATUS_SINCE)].filter(Boolean).join(' · ');
  return h('div', { class: 'said' + (state.group === 'needs' ? ' is-needs' : '') },
    h('div', { class: 'title' }, h('strong', {}, state.label),
      detail ? h('span', { class: 'soft mono' }, detail) : null),
    reason && h('p', {}, reason),
    lines.length ? h('pre', { class: 'lines raw', 'aria-label': 'Status log from the machine' }, lines.join('\n')) : h('p', {}, 'The machine has written no status yet.'));
}

// Only the PUT decides whether Go acknowledged a save. Never repeat it on a failed read.
async function saveAndRead(result, write, path, onSaved) {
  const mine = generation;
  result.replaceChildren();
  let saved;
  try {
    saved = await write();
  } catch (e) {
    if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
    // Go can report an error checking affected machines after the file changed.
    if (e instanceof ApiError) {
      result.replaceChildren(note('bad', 'error', sentences(e),
        h('button', { class: 'btn sm', type: 'button', onclick: () => route() }, 'Load it again'),
        faint(' Reloading discards unsaved edits.')));
    } else result.replaceChildren(note('warn', 'warn', 'Save outcome unknown. Read the page again before retrying. ' + e.message));
    return;
  }
  if (!saved) return;
  onSaved?.(saved.output);
  if (mine !== generation) return;
  let fresh;
  try {
    fresh = await api('GET', path);
  } catch (e) {
    if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
    result.replaceChildren(note('warn', 'warn', 'Saved, but the page could not be refreshed. Refresh the page before editing again. ' + e.message,
      saved.output && h('pre', { class: 'lines' }, saved.output)));
    return;
  }
  if (mine === generation) return { fresh, output: saved.output };
}

// valuesForms builds one editable form per OS disk. PUT sends only keys that changed for that disk.
function valuesForms(m, definitions, page) {
  page.formSync = [];
  return [1, 2].filter(d => d === 1 || disk2SettingsActive(m)).map(d => valuesForm(m, definitions, d, page));
}

function valuesForm(m, definitions, disk, page) {
  const own = `instances/${m.INSTANCE_ID}/disk${disk}/definition.env`;
  const prefix = `DISK${disk}_`;
  const keys = SETTING_KEYS;
  const first = {};
  const inputs = {};
  const idOf = k => `own-${disk}-${k}`;
  const resolved = k => m[prefix + k];
  const field = k => {
    first[k] = m[prefix + k + '_FROM'] === own ? (m[prefix + k] || '') : '';
    const input = k === 'TRANSITION'
      ? h('select', { id: idOf(k) }, ['', 'switchroot', 'kexec'].map(v => h('option', { value: v, selected: v === first[k] }, v || 'as the definition says')))
      : h('input', { id: idOf(k), class: 'mono', value: first[k], placeholder: resolved(k) || 'not set', autocomplete: 'off' });
    inputs[k] = input;
    return h('div', { class: 'field' }, h('label', { for: idOf(k) }, k), input);
  };
  const def = h('select', { id: idOf('DEFINITION') });
  const noChangeDefLabel = cur => (cur ? `no change (now ${cur})` : 'no change');
  const paintDefOpts = fresh => {
    const cur = fresh[prefix + 'DEFINITION'];
    def.replaceChildren(
      h('option', { value: '' }, noChangeDefLabel(cur)),
      h('option', { value: '-' }, 'remove DEFINITION override'),
      ...definitions.map(n => h('option', { value: n }, n)));
    def.value = '';
  };
  paintDefOpts(m);
  const result = h('div');
  const syncFromMachine = (fresh, saved) => {
    for (const k of keys) {
      const resolved = fresh[prefix + k] || '';
      const baseline = fresh[prefix + k + '_FROM'] === own ? (fresh[prefix + k] || '') : '';
      const dirty = !saved && inputs[k].value.trim() !== first[k];
      if (saved || !dirty) {
        first[k] = baseline;
        inputs[k].value = baseline;
      }
      inputs[k].placeholder = resolved || 'not set';
    }
    if (saved) paintDefOpts(fresh);
    else {
      const opt = def.options[0];
      if (opt && opt.value === '') opt.textContent = noChangeDefLabel(fresh[prefix + 'DEFINITION']);
    }
  };
  page.formSync.push(syncFromMachine);
  const save = async () => {
    const changed = {};
    for (const k of keys) if (inputs[k].value.trim() !== first[k]) changed[k] = inputs[k].value.trim();
    const defVal = def.value;
    if (defVal) changed.DEFINITION = defVal === '-' ? '' : defVal;
    if (!Object.keys(changed).length) return result.replaceChildren(note('info', 'info', 'Nothing changed.'));
    const form = result.closest('form');
    if (form.inert) return;
    form.inert = true;
    try {
      const saved = await saveAndRead(result,
        () => api('PUT', 'instances', { ids: [m.INSTANCE_ID], disk: String(disk), keys: changed }), 'instances/' + m.INSTANCE_ID, toast);
      if (!saved) return;
      syncFromMachine(saved.fresh, true);
      read();
      paintMachine(page, saved.fresh, watching ? watching.state : null);
    } finally {
      form.inert = false;
    }
  };
  return h('details', { id: 's-own-' + disk }, h('summary', { class: 'btn' }, 'Change disk ' + disk + ' settings'),
    h('form', { class: 'stack', onsubmit: e => { e.preventDefault(); save(); } },
      h('p', { class: 'soft' }, 'Values here override the looked-up definition. Leave a field empty to drop your override. Images and TRANSITION apply at the next install. The memory OS writes stage 1 to disk 0 then and refreshes KERNEL_OPTIONS on disk 0 when it selects that disk. File: ', code(own), '.'),
      h('div', { class: 'field' }, h('label', { for: idOf('DEFINITION') }, 'DEFINITION'), def), keys.map(field),
      h('div', { class: 'btns' }, h('button', { class: 'btn pri', type: 'submit' }, 'Save disk ' + disk + ' settings')), result));
}

/* ---------- Standby ---------- */

const preparation = 'Preparing for first boot. Install one disk and choose “Stay in the memory OS after install”. Verify the installed image and wait for pending requests to clear. Then use Boot to select the installed disk.';

// Only the utility decides whether the launch, reservation or assignment is valid.
// Keep the same instance and destination when the operator confirms.
async function standbyAction(path, body, action) {
  const target = body.id || body.role;
  for (;;) {
    try {
      const result = await api('POST', path, body);
      toast(result.output || action + ' succeeded');
      await route();
      document.getElementById('standby-' + target)?.focus();
      return;
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      if (e.status === 412 && path.startsWith('standby/')) {
        await ask({ title: 'Standby preview expired', parts: actionFailure(e) });
        return;
      }
      if (!e.needYes || body.yes) {
        await ask({ title: 'Not done', parts: sentences(e) });
        return;
      }
      const parts = sentences(e);
      if (path === 'standby/enroll') parts.push(h('p', {}, 'By enrolling, you confirm a new, clean, trusted launch. Verify the account, region, bucket and instance ID.'));
      if (!await ask({ title: action + ' ' + target + '?', parts, ok: action, danger: true })) return;
      body = { ...body, yes: true };
      if (e.confirmation) body.confirmation = e.confirmation;
    }
  }
}

async function standbyPage() {
  const errors = [];
  const catalog = async (path, name) => {
    try {
      return await api('GET', path);
    } catch (e) {
      errors.push(note('bad', 'error', name + ' unavailable. Standby changes are disabled.', sentences(e)));
      return [];
    }
  };
  const [machines, roles, definitions] = await Promise.all([
    api('GET', 'standby'), catalog('roles', 'Role catalog'), catalog('definitions', 'Definitions'),
  ]);
  const canChange = errors.length === 0;
  const field = (name, control) => h('label', { class: 'field' }, name, control);
  const choose = (items, current) => h('select', {},
    h('option', { value: '' }, 'Choose…'),
    items.map(value => h('option', { value, selected: value === current }, value)));
  const button = (text, path, values, cls = 'btn sm') => actionButton({
    class: cls, onclick: () => exclusive(() => standbyAction(path, values(), text)),
  }, text);
  const problem = text => text && note('bad', 'error', h('span', { class: 'lines' }, text));
  const roleCard = r => {
    const name = r ? null : h('input', { placeholder: 'team/application/role' });
    const definition = choose(definitions, r?.DEFINITION);
    return h('li', { class: 'card', id: r && 'standby-' + r.ROLE, tabindex: -1 },
      h('h3', {}, r ? r.ROLE : 'New role'),
      r ? h('p', {}, 'Role ID ', code(r.ROLE_ID || 'missing')) : field('Role path', name),
      r && problem(r.PROBLEM),
      r && h('p', {}, 'Current definition ', code(r.DEFINITION || 'missing')),
      field('Shared definition', definition),
      h('div', { class: 'btns' },
        r ? button('Set definition', 'roles/set', () => ({ role: r.ROLE, definition: definition.value }))
          : button('Create role', 'roles/create', () => ({ role: name.value, definition: definition.value }), 'btn sm pri'),
        r && button('Delete role', 'roles/delete', () => ({ role: r.ROLE, yes: false }), 'btn sm bad')));
  };

  const machineCard = m => {
    const id = m.INSTANCE_ID;
    const member = membership(m);
    const status = m.PROBLEM ? 'Blocked' : m.PREPARING ? 'Assigned · Preparing' : m.READY ? 'Unassigned · Ready'
      : m.ROLE ? 'Assigned' : member === 'Unregistered' ? member : 'Unavailable';
    const pool = h('input', { value: m.MEMBERSHIP, placeholder: 'unassigned/team/application' });
    const role = choose(roles.map(r => r.ROLE));
    const fact = (title, value) => value && [h('dt', {}, title), h('dd', {}, code(value))];
    return h('li', { class: 'card', id: 'standby-' + id, tabindex: -1 },
      h('h3', {}, link('#/machines/' + encodeURIComponent(id), label(m))),
      h('p', { class: 'soft' }, m.NAME && [code(id), ' · '], m.EC2_STATE),
      h('div', {}, h('span', { class: 'tag' + (m.PROBLEM ? ' warn' : '') }, status)),
      h('dl', { class: 'kv' },
        fact('Membership', member),
        fact('Role', m.ROLE), fact('Role ID', m.ROLE_ID), fact('ID claimed', claimed(m)),
        fact('Launch pool', m.POOL_TAG), fact('Launch role ID', m.ROLE_TAG)),
      problem(m.PROBLEM),
      m.PREPARING && !m.PROBLEM && h('p', {}, preparation),
      canChange && m.ENROLLABLE === true && h('div', { class: 'btns' },
        button('Enroll from tags', 'standby/enroll', () => ({ id, yes: false }))),
      canChange && m.READY && !m.PROBLEM && [
        field('Reservation pool', pool),
        h('div', { class: 'btns' }, button('Reserve', 'standby/reserve', () => ({ id, pool: pool.value, yes: false }))),
        field('Application role', role),
        h('div', { class: 'btns' }, button('Assign role', 'standby/assign', () => ({ id, role: role.value, yes: false }), 'btn sm pri'))]);
  };

  const node = h('div', { class: 'stack standby' },
    h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'Standby'),
      h('p', {}, 'Enroll new machines from their EC2 launch tags. You can move an available machine to another pool. Assigning a role permanently claims the instance ID.')),
      h('button', { type: 'button', class: 'btn', onclick: () => $('#roles').focus() }, 'Application roles')),
    errors,
    h('h2', {}, 'Machines'),
    machines.length ? h('ul', { class: 'cards' }, machines.map(machineCard)) : h('p', {}, 'No machines in the bucket.'),
    h('h2', { id: 'roles', tabindex: -1 }, 'Application roles'),
    canChange && h('p', { class: 'soft' }, 'Use lowercase team/application/role names. Select a shared definition from ', link('#/definitions', 'Definitions'), '.'),
    canChange && h('ul', { class: 'cards' }, roleCard(null), roles.map(roleCard)));
  return { title: 'Standby', crumbs: [['Standby']], node };
}

/* ---------- Definitions ---------- */
async function definitionsPage() {
  const [names, rows] = await Promise.all([api('GET', 'definitions'), api('GET', 'instances')]);
  const docs = await Promise.all(names.map(n => api('GET', 'definitions/' + n)));
  setCount('definitions', names.length);
  const card = (name, doc) => {
    const users = rows.filter(m => definitionsOf(m).includes(name));
    const scripts = k => (doc[k + '_ORDER'] || '').split(',').filter(Boolean);
    const kv = (t, v) => [h('dt', {}, t), h('dd', {}, v)];
    return h('li', { class: 'card' }, h('h2', {}, link('#/definitions/' + name, name), h('small', {}, (name === 'default' ? 'the fallback, ' : '') + plural(users.length, 'machine'))),
      bar(users),
      h('dl', { class: 'kv' }, kv('Stage 1', doc.STAGE1_IMAGE ? h('span', { class: 'mono', title: doc.STAGE1_IMAGE }, shortImage(doc.STAGE1_IMAGE)) : faint('none')),
        kv('Stage 2', doc.STAGE2_IMAGE ? h('span', { class: 'mono', title: doc.STAGE2_IMAGE }, shortImage(doc.STAGE2_IMAGE)) : faint('none')),
        kv('Transition', doc.TRANSITION || faint('switchroot')),
        kv('Stage 0 runs', scripts('STAGE0_SCRIPTS').join(', ') || faint('no script')),
        kv('Stage 2 gets', scripts('STAGE2_SCRIPTS').join(', ') || faint('no script')),
        kv('Kernel options', doc.KERNEL_OPTIONS ? h('span', { class: 'mono' }, doc.KERNEL_OPTIONS) : faint('none'))),
      definitionProblems(doc).map(p => h('span', { class: 'tag warn lines' }, p)),
      h('div', { class: 'btns' }, link('#/definitions/' + name, 'Open', 'btn sm')));
  };
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'Definitions'),
    h('p', {}, 'A definition says which two images a kind of machine gets. Assigned machines use the definition named by the role or disk, with ', code('default'), ' for every key that is not set there.')),
    h('div', { class: 'btns' }, link('#/new-definition', 'New definition', 'btn pri'))),
    names.length ? h('ul', { class: 'cards' }, names.map((n, i) => card(n, docs[i]))) : h('p', { class: 'none' }, 'No definitions'));
  return { title: 'Definitions', crumbs: [['Definitions']], node };
}

// definitionForm is the form of a definition: the two images, the transition and the two lists of scripts.
// It gives the node and the keys that the operator changed. A changed key that is empty is removed.
function definitionForm(doc, file, scripts) {
  const mine = k => (doc && doc[k + '_FROM'] === file ? doc[k] : '');
  const inherited = k => (doc && doc[k] && doc[k + '_FROM'] !== file ? `${doc[k]} (from ${doc[k + '_FROM']})` : 'not set');
  const text = {};
  const image = (k, title) => {
    text[k] = h('input', { id: 'f-' + k, class: 'mono', value: mine(k), placeholder: inherited(k), autocomplete: 'off' });
    return h('div', { class: 'field' }, h('label', { for: 'f-' + k }, title), text[k]);
  };
  const radios = ['', 'switchroot', 'kexec'].map(v => h('label', {}, h('input', { type: 'radio', name: 'TRANSITION', value: v, checked: v === mine('TRANSITION') }),
    h('span', {}, v || 'Not set', h('span', { class: 'sub' },
      { '': 'The machine uses what default says, and switchroot when nothing does.', switchroot: 'Stage 2 runs on the kernel of stage 1.', kexec: 'Stage 1 starts the kernel of stage 2.' }[v]))));
  const picks = {};
  const start = Object.fromEntries(SETTING_KEYS.map(k => [k, k === 'STAGE0_SCRIPTS' || k === 'STAGE2_SCRIPTS' ? '' : mine(k)]));
  const picker = (k, title) => {
    const named = mine(k).split(',').filter(Boolean);
    const all = [...new Set([...scripts, ...named])].sort();
    const boxes = all.map(s => h('input', { type: 'checkbox', value: s, checked: named.includes(s), onchange: () => number() }));
    const badges = all.map(s => h('span', { class: 'used' }));
    const number = () => {
      let n = 0;
      boxes.forEach((b, i) => { badges[i].textContent = b.checked ? 'runs ' + ++n : ''; badges[i].hidden = !b.checked; });
    };
    picks[k] = boxes;
    start[k] = boxes.filter(b => b.checked).map(b => b.value).join(',');
    number();
    return h('div', { class: 'field' }, h('div', { class: 'lab' }, title),
      all.length ? h('div', { class: 'picks', role: 'group', 'aria-label': title }, all.map((s, i) => h('label', {}, boxes[i], h('span', { class: 'mono' }, s),
        scripts.includes(s) ? null : h('span', { class: 'tag warn' }, 'missing'), badges[i]))) : h('p', { class: 'soft' }, 'The bucket has no script yet.'),
      inherited(k) !== 'not set' ? h('span', { class: 'sub' }, 'Without a choice here: ' + inherited(k)) : null);
  };
  const node = h('div', { class: 'form' },
    h('section', { class: 'sec', id: 's-images' }, h('h2', {}, 'Images and kernel options'), h('p', {}, 'Saving writes one file and reboots nothing. A machine gets new images at its next install. The memory OS writes stage 1 files to disk 0 at install. It writes KERNEL_OPTIONS to disk 0 at install and refreshes them when it selects that disk.'),
      h('div', { class: 'stack' }, image('STAGE1_IMAGE', 'Stage 1 image'), image('STAGE2_IMAGE', 'Stage 2 image'), image('KERNEL_OPTIONS', 'Kernel options'))),
    h('section', { class: 'sec', id: 's-transition' }, h('h2', {}, 'Transition'), h('p', {}, 'How stage 1 enters stage 2. A change counts at the next install of every machine here.'),
      h('fieldset', { class: 'radio' }, h('legend', { class: 'sr' }, 'Transition'), radios)),
    h('section', { class: 'sec', id: 's-scripts' }, h('h2', {}, 'Scripts'),
      h('p', {}, 'They run as root, in the order of their names. Stage 0 runs the first list at the next install, in place of its built-in steps. Stage 2 gets the second list at its next install.'),
      h('div', { class: 'stack' }, picker('STAGE0_SCRIPTS', 'Stage 0 scripts'), picker('STAGE2_SCRIPTS', 'Stage 2 scripts'))));
  const keys = () => {
    const out = {};
    for (const k of ['STAGE1_IMAGE', 'STAGE2_IMAGE', 'KERNEL_OPTIONS']) out[k] = text[k].value.trim();
    out.TRANSITION = $('input[name=TRANSITION]:checked', node).value;
    for (const k of ['STAGE0_SCRIPTS', 'STAGE2_SCRIPTS']) out[k] = picks[k].filter(b => b.checked).map(b => b.value).join(',');
    return Object.fromEntries(Object.entries(out).filter(([k, v]) => v !== start[k]));
  };
  return { node, keys };
}

async function definitionPage(name) {
  const [first, scripts, rows] = await Promise.all([api('GET', 'definitions/' + name), api('GET', 'scripts'), api('GET', 'instances')]);
  const users = rows.filter(m => definitionsOf(m).includes(name));
  const file = `definitions/${name}/definition.env`;
  let doc;
  let form;
  const notes = h('div');
  const result = h('div');
  const formBox = h('form', { onsubmit: e => { e.preventDefault(); save(); } });
  // draw shows a document that was read, with its version: the notes, the form and the placeholders come from it.
  const draw = fresh => {
    doc = fresh;
    form = definitionForm(doc, file, scripts);
    notes.replaceChildren(...definitionProblems(doc).map(p => note('bad', 'error', h('span', { class: 'lines' }, p))), ...(doc.WARNING ? [note('warn', 'warn', h('span', { class: 'lines' }, doc.WARNING))] : []));
    formBox.replaceChildren(form.node,
      h('div', { class: 'save' }, h('span', { class: 'soft' }, 'The file is written over the version that you read.'), h('button', { class: 'btn pri', type: 'submit' }, 'Save the definition')), result);
  };
  const save = async () => {
    const keys = form.keys();
    if (!Object.keys(keys).length) return result.replaceChildren(note('info', 'info', 'Nothing changed.'));
    if (formBox.inert) return;
    formBox.inert = true;
    try {
      const path = 'definitions/' + name;
      const saved = await saveAndRead(result, () => api('PUT', path, { keys }, { 'If-Match': doc.ETAG }), path);
      if (!saved) return;
      draw(saved.fresh);
      result.replaceChildren(note('ok', 'check', h('span', { class: 'lines' }, saved.output)));
    } finally {
      formBox.inert = false;
    }
  };
  const del = () => confirmThen(`Delete ${name}?`, [h('p', {}, 'This deletes ', code(file), '.')], 'Delete ' + name, async () => {
    toast((await api('DELETE', 'definitions/' + name)).output);
    location.hash = '#/definitions';
  });
  draw(first);
  const node = h('div', {},
    h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, name), h('div', { class: 'meta' }, h('span', {}, plural(users.length, 'machine') + ' use it'), code(file)))),
    notes,
    h('div', { class: 'detail' }, sectionMenu([['s-images', 'Images'], ['s-transition', 'Transition'], ['s-scripts', 'Scripts'], ['s-machines', 'Machines that use it'], ['s-delete', 'Delete']]), h('div', {},
    formBox,
    h('section', { class: 'sec', id: 's-machines' }, h('h2', {}, 'Machines that use it'),
      users.length ? h('table', { class: 'tbl' }, h('caption', { class: 'sr' }, 'Machines that use ' + name),
        h('thead', {}, h('tr', {}, ['Machine', 'State', 'Pending file'].map(t => h('th', { scope: 'col' }, t)))),
        h('tbody', {}, users.map(m => h('tr', {}, h('td', { 'data-l': 'Machine' }, link('#/machines/' + m.INSTANCE_ID, label(m), 'name')), h('td', { 'data-l': 'State' }, pill(m)),
          h('td', { 'data-l': 'Pending file' }, filePills(m)))))) : h('p', {}, 'No machine uses this definition.')),
    h('section', { class: 'sec', id: 's-delete' }, h('h2', {}, 'Delete'),
      h('div', { class: 'btns' }, h('button', { class: 'btn bad', type: 'button', onclick: del }, 'Delete ' + name))))));
  return { title: name, crumbs: [['Definitions', '#/definitions'], [name]], node };
}

async function newDefinitionPage() {
  const scripts = await api('GET', 'scripts');
  const form = definitionForm(null, '', scripts);
  const nameInput = h('input', { id: 'dn', required: true, pattern: '[A-Za-z0-9][A-Za-z0-9._\\-]*', autocomplete: 'off' });
  const result = h('div');
  const create = async () => {
    try {
      const r = await api('POST', 'definitions/' + nameInput.value.trim(), { keys: form.keys() });
      toast(r.output);
      location.hash = '#/definitions/' + nameInput.value.trim();
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      result.replaceChildren(errorNote(e));
    }
  };
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'New definition'),
    h('p', {}, 'Choose the definition by name on a role or disk.'))),
  h('form', { onsubmit: e => { e.preventDefault(); create(); } },
    h('div', { class: 'form' }, h('div', { class: 'field' }, h('label', { for: 'dn' }, 'Name'), nameInput,
      h('span', { class: 'sub' }, 'Letters, digits, dot, dash and underscore.'))),
    form.node, h('div', { class: 'save' }, h('span', { class: 'soft' }, 'Set at least one value.'), h('button', { class: 'btn pri', type: 'submit' }, 'Create the definition')), result));
  return { title: 'New definition', crumbs: [['Definitions', '#/definitions'], ['New definition']], node };
}

/* ---------- Scripts ---------- */
// namedBy shortens the line of scriptUsers: "definitions/web/definition.env (STAGE2_SCRIPTS)" is "web (STAGE2_SCRIPTS)".
const namedBy = u => u.replace(/^(?:definitions|instances)\/([^/]+)\/definition\.env/, '$1');

async function scriptsPage() {
  const names = await api('GET', 'scripts');
  const used = await Promise.all(names.map(n => api('GET', 'scripts/' + n)));
  setCount('scripts', names.length);
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'Scripts'),
    h('p', {}, 'Scripts in ', code('scripts/'), ' run as root. Stage 0 runs the ones that STAGE0_SCRIPTS names at the next install, in place of its built-in steps. Stage 2 gets the ones that STAGE2_SCRIPTS names at its next install.')),
  h('div', { class: 'btns' }, link('#/new-script', 'Upload a script', 'btn pri'))),
  names.length ? h('table', { class: 'tbl' }, h('caption', { class: 'sr' }, 'Scripts of the bucket'),
    h('thead', {}, h('tr', {}, h('th', { scope: 'col' }, 'Script'), h('th', { scope: 'col' }, 'Named by'), h('td'))),
    h('tbody', {}, names.map((n, i) => h('tr', {}, h('td', { 'data-l': 'Script' }, link('#/scripts/' + n, n, 'name')),
      h('td', { 'data-l': 'Named by' }, used[i].used_by.length ? used[i].used_by.map(u => h('span', { class: 'tag file' }, namedBy(u))).flatMap(t => [t, ' ']) : faint('no file')),
      h('td', { class: 'c-act' }, link('#/scripts/' + n, 'Open', 'btn sm')))))) :
    h('p', { class: 'none' }, 'There are no scripts yet. Most definitions need none.'));
  return { title: 'Scripts', crumbs: [['Scripts']], node };
}

// scriptEditor is a text area with a file picker. It gives the node and the text.
function scriptEditor(body) {
  const area = h('textarea', { id: 'script-body', class: 'editor', rows: 16, 'aria-label': 'The script' }, body);
  const pick = h('input', { type: 'file', id: 'script-file', 'aria-label': 'Load a script from a file',
    onchange: async e => { if (e.target.files[0]) area.value = await e.target.files[0].text(); } });
  return { area, pick, node: h('div', { class: 'stack' }, h('div', { class: 'field' }, h('label', { for: 'script-body' }, 'Content'), area), h('div', { class: 'field' }, h('label', { for: 'script-file' }, 'Or load it from a file'), pick)) };
}

// putScript writes the script. A script that has other content needs "yes": the person sees the CLI's sentences first.
async function putScript(name, body, etag) {
  const headers = etag ? { 'If-Match': etag } : {};
  try {
    return await api('PUT', 'scripts/' + name, body, headers);
  } catch (e) {
    if (!(e instanceof ApiError) || e.status !== 409 || !e.needYes) throw e;
    const go = await ask({ title: `Replace ${name}?`, parts: sentences(e), ok: 'Replace the script', danger: true });
    return go ? api('PUT', `scripts/${name}?yes=true`, body, headers) : null;
  }
}

async function scriptPage(name) {
  const s = await api('GET', 'scripts/' + name);
  const editor = scriptEditor(s.body);
  const result = h('div');
  const save = async () => {
    const sent = editor.area.value;
    const saved = await saveAndRead(result, () => putScript(name, sent, s.etag), 'scripts/' + name);
    if (!saved) return;
    // Keep edits made while the script was being saved.
    s.etag = saved.fresh.etag;
    if (editor.area.value === sent) editor.area.value = saved.fresh.body;
    result.replaceChildren(note('ok', 'check', h('span', { class: 'lines' }, saved.output)));
  };
  const del = () => confirmThen(`Delete ${name}?`, [h('p', {}, 'This deletes ', code('scripts/' + name), '.')], 'Delete ' + name, async () => {
    toast((await api('DELETE', 'scripts/' + name)).output);
    location.hash = '#/scripts';
  });
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, name),
    h('p', {}, 'It runs as root on the machines. Stage 0 runs a changed script at the next install of each disk that names it. Stage 2 gets it at the next install of a machine.')),
  h('div', { class: 'btns' }, actionButton({ class: 'btn bad', onclick: () => exclusive(del) }, 'Delete'))),
  h('section', { class: 'sec' }, h('h2', {}, 'Named by'),
    s.used_by.length ? h('ul', { class: 'soft', style: 'margin-left:20px' }, s.used_by.map(u => h('li', {}, code(u)))) : h('p', {}, 'No file names this script, so it can be deleted.'),
    s.broken ? note('warn', 'warn', h('span', { class: 'lines' }, 'These files cannot be read, and may name it too: ' + s.broken)) : null),
  h('form', { onsubmit: e => { e.preventDefault(); exclusive(save); } }, h('section', { class: 'sec' }, editor.node),
    h('div', { class: 'save' }, h('span', { class: 'soft' }, 'The file is written over the version that you read.'), actionButton({ class: 'btn pri', type: 'submit' }, 'Save the script')), result));
  return { title: name, crumbs: [['Scripts', '#/scripts'], [name]], node };
}

async function newScriptPage() {
  const editor = scriptEditor('#!/bin/bash\nset -euo pipefail\n');
  const name = h('input', { id: 'sn', required: true, pattern: '[A-Za-z0-9][A-Za-z0-9._\\-]*', autocomplete: 'off', placeholder: '10-mount-raid.sh' });
  editor.pick.addEventListener('change', () => { if (!name.value && editor.pick.files[0]) name.value = editor.pick.files[0].name; });
  const result = h('div');
  const upload = async () => {
    try {
      const r = await putScript(name.value.trim(), editor.area.value);
      if (!r) return;
      toast(r.output);
      location.hash = '#/scripts/' + name.value.trim();
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      result.replaceChildren(errorNote(e));
    }
  };
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'Upload a script'),
    h('p', {}, 'It runs as root on the machines whose definition names it.'))),
  h('form', { onsubmit: e => { e.preventDefault(); upload(); } }, h('div', { class: 'form' },
    h('div', { class: 'field' }, h('label', { for: 'sn' }, 'Name'), name), editor.node),
  h('div', { class: 'save' }, h('span', { class: 'soft' }), h('button', { class: 'btn pri', type: 'submit' }, 'Upload the script')), result));
  return { title: 'Upload a script', crumbs: [['Scripts', '#/scripts'], ['Upload a script']], node };
}

/* ---------- Check ---------- */
async function checkPage() {
  const r = await api('GET', 'check');
  setCount('check', r.FINDINGS.length);
  const errors = r.FINDINGS.filter(f => f.LEVEL === 'ERROR').length;
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'Bucket check'),
    h('p', {}, `${plural(errors, 'error')}, ${plural(r.FINDINGS.length - errors, 'warning')}. Checked ${plural(r.INSTANCES ?? 0, 'machine')} just now.`)),
  h('div', { class: 'btns' }, h('button', { class: 'btn pri', type: 'button', onclick: () => route() }, 'Check again'))),
  r.FINDINGS.length ? h('ul', { class: 'finds' }, r.FINDINGS.map(f => h('li', { class: f.LEVEL === 'ERROR' ? 'e' : 'w' }, icon(f.LEVEL === 'ERROR' ? 'error' : 'warn'),
    h('div', {}, h('h2', {}, h('span', { class: 'sr' }, f.LEVEL === 'ERROR' ? 'Error: ' : 'Warning: '), f.OBJECT), h('p', { class: 'lines' }, f.PROBLEM))))) :
    note('ok', 'check', 'No errors and no warnings.'));
  return { title: 'Check', crumbs: [['Check']], node };
}

/* ---------- routes ---------- */
const ROUTES = {
  machines: (id, p) => (id ? machinePage(id) : machinesPage(id, p)),
  standby: standbyPage,
  definitions: name => (name ? definitionPage(name) : definitionsPage()),
  scripts: name => (name ? scriptPage(name) : scriptsPage()),
  'new-definition': newDefinitionPage,
  'new-script': newScriptPage,
  check: checkPage,
};

let generation = 0;

async function route() {
  stopWatch();
  stopWorkflowWatch();
  stale = false;
  lockActions();
  const mine = ++generation;
  const [path, query] = (location.hash.replace(/^#\/?/, '') || 'machines').split('?');
  const [page, name] = path.split('/').map(decodeURIComponent);
  markNav();
  closeMenu();
  const main = $('#main');
  try {
    if (!ROUTES[page]) throw new Error(`There is no page ${path}.`);
    const p = await ROUTES[page](name, new URLSearchParams(query || ''));
    if (mine !== generation) return;
    read();
    document.title = p.title + ' - ec2-install-boot';
    setCrumbs(p.crumbs);
    main.replaceChildren(p.node);
    if (p.after) p.after();
    window.scrollTo(0, 0);
  } catch (e) {
    if (mine !== generation) return;
    setCrumbs([['Error']]);
    main.replaceChildren(h('h1', {}, 'This page did not load'), errorNote(e), h('p', {}, h('button', { class: 'btn', type: 'button', onclick: () => route() }, 'Try again')));
  }
}

function closeMenu() {
  $('#side').removeAttribute('data-open');
  $('#menu').setAttribute('aria-expanded', 'false');
}

function start() {
  const setTheme = t => {
    document.documentElement.dataset.theme = t;
    const dark = t !== 'light';
    $('#theme').replaceChildren(icon(dark ? 'sun' : 'moon'), h('span', { class: 'sr' }, dark ? 'Use the light theme' : 'Use the dark theme'));
  };
  setTheme(document.documentElement.dataset.theme);
  $('#theme').addEventListener('click', () => {
    const t = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light';
    setTheme(t);
    try { localStorage.setItem('ec2-install-boot-theme', t); } catch { /* storage is off: the choice stays for this page */ }
  });
  const menu = $('#menu');
  const side = $('#side');
  menu.addEventListener('click', () => {
    side.setAttribute('data-open', '');
    menu.setAttribute('aria-expanded', 'true');
    $('.brand').focus();
  });
  side.addEventListener('click', e => {
    if (e.target.closest('a')) closeMenu();
  });
  side.addEventListener('keydown', e => {
    if (e.key === 'Escape' && side.hasAttribute('data-open')) {
      closeMenu();
      menu.focus();
    }
  });
  side.addEventListener('focusout', e => {
    if (!side.contains(e.relatedTarget)) closeMenu();
  });
  $('#skip').addEventListener('click', () => $('#main').focus());
  window.addEventListener('hashchange', route);
  bucketInfo.then(b => {
    $('#bucket-name').textContent = b ? b.name : 'Bucket unavailable';
    $('#bucket-region').textContent = b ? b.region : '';
  });
  drawNav();
  route();
  loadCounts();
}

start();
