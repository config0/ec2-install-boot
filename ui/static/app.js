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

// Only the repository name and its tag can identify the OS. Ignore registry ports and digests.
function imageOS(image) {
  const [name, tag = ''] = (image || '').split('@')[0].split('/').pop().split(':');
  const ubuntu = name === 'ubuntu' || name === 'ec2-boot-image-ubuntu';
  if (!ubuntu && !['rocky', 'rockylinux', 'ec2-boot-image-rocky'].includes(name)) return null;
  const release = tag.replace(/-stage2$/, '');
  const version = ubuntu ? release.match(/^\d{2}\.\d{2}$/)?.[0]
    : release.match(/^(?:[a-f0-9]{7,40}-)?([1-9]\d?(?:\.\d{1,2})?)$/i)?.[1];
  return h('span', { class: 'image-os' }, icon(ubuntu ? 'ubuntu' : 'rockylinux'),
    h('span', {}, (ubuntu ? 'Ubuntu' : 'Rocky Linux') + (version ? ' ' + version : '')));
}

// ago says how long ago a time was: 40s, 12m, 3h, 5d.
function ago(iso) {
  if (!iso) return '';
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (s < 120) return Math.floor(s) + 's';
  if (s < 7200) return Math.floor(s / 60) + 'm';
  if (s < 172800) return Math.floor(s / 3600) + 'h';
  return Math.floor(s / 86400) + 'd';
}
function age(iso) {
  return iso && h('time', { dateTime: iso, title: iso }, ago(iso) + ' ago');
}

function ssm(m) {
  return h('span', { class: 'ssm' }, 'SSM ', m.SSM ?? 'not read',
    m.SSM_LAST_PING && [' · ', age(m.SSM_LAST_PING)]);
}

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
  if (!r.ok) throw Object.assign(new ApiError(data.error), { status: r.status, output: data.output, needYes: data.need_yes === true, confirmation: data.confirmation, preview: data.preview });
  if (method !== 'GET' && !path.endsWith('/verify')) loadCounts();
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
let activeAction = null;
let stale = false;

// A successful reread cannot revive a confirmation from before a failed poll.
const canSubmit = () => activeAction?.generation === generation && !activeAction.cancelled && !stale;

function lockActions() {
  for (const b of document.querySelectorAll('button[data-act]')) b.disabled = !!activeAction || stale || b.dataset.off === 'yes';
}

// actionButton is a button that starts an action. off: the machine cannot do it.
const actionButton = (props, ...kids) => h('button', { type: 'button', ...props, 'data-act': 'yes', 'data-off': props.disabled ? 'yes' : null, disabled: props.disabled || !!activeAction || stale }, ...kids);

// exclusive runs fn when no other action is on. A failure that is not an answer of the API is shown, and the action is not tried again.
async function exclusive(fn) {
  if (activeAction || stale) return null;
  activeAction = { generation };
  lockActions();
  try {
    return await fn();
  } catch (e) {
    await ask({ title: 'Not done', parts: h('p', {}, `The request failed: ${e.message}. Read the page again to see what was done.`) });
    return null;
  } finally {
    activeAction = null;
    lockActions();
  }
}

/* ---------- the dialog. ask resolves to true for the button ok, and to false for the rest. ready says whether the form is complete. ---------- */
function ask({ title, parts = [], ok, danger, ready }) {
  if (ok && !canSubmit()) return false;
  const dlg = $('#dlg');
  const okButton = ok && h('button', { class: 'btn ' + (danger ? 'wipe' : 'pri'), value: 'ok', disabled: !!ready && !ready() }, ok);
  // The browser presses the first button for Enter, so Cancel is not a submit button.
  const cancel = h('button', { class: 'btn', type: 'button', value: 'cancel', onclick: () => dlg.close('cancel') }, ok ? 'Cancel' : 'Close');
  const form = h('form', { method: 'dialog', oninput: () => { if (ready) okButton.disabled = !ready(); } },
    h('h2', { id: 'dlg-t' }, title), parts, h('div', { class: 'foot' }, cancel, okButton));
  dlg.replaceChildren(form);
  dlg.returnValue = '';
  return new Promise(resolve => {
    dlg.addEventListener('close', () => resolve(dlg.returnValue === 'ok'), { once: true });
    dlg.showModal();
  });
}

/* ---------- the states of a machine, from what the API says ---------- */
const GROUPS = { up: 'Boot attempts', moving: 'Moving', parked: 'Waiting', needs: 'Need you', off: 'Off or unknown' };
const OS = { disk1: 'OS 1', disk2: 'OS 2' };

const errorsOf = m => [].concat(m.ERRORS || []).filter(Boolean);
const warningsOf = m => [].concat(m.WARNINGS || []).filter(Boolean);
const definitionProblems = doc => (doc.PROBLEM || '').split('; ').filter(Boolean);

const definitionsOf = m => m.DEFINITION_NAMES || [];
const actionLimit = m => (m.PREPARING && m.INSTALL_CHOICES?.some(c => !c.refusal) ? preparation : m.ACTION_LIMIT);
const IMAGE_KEYS = ['STAGE1_IMAGE', 'STAGE2_IMAGE'];
const SETTING_KEYS = [...IMAGE_KEYS, 'TRANSITION', 'STAGE0_SCRIPTS', 'STAGE2_SCRIPTS', 'KERNEL_OPTIONS'];
// Physical OS 2 volume on EC2 (section 4). The API sets DISK2_ATTACHED from DescribeInstances.
const disk2PhysicallyAttached = m => !!m.DISK2_ATTACHED;
// disk2Counts in the utility: attached volume or instances/<id>/disk2/definition.env in S3.
const disk2SettingsActive = m => !!m.DISK2_SETTINGS_ACTIVE;
const disk2OnPage = m => disk2SettingsActive(m) || m.DISK2_INSTALL || (m.DISK2 && m.DISK2 !== 'unknown');
const diskLabel = (n, word = 'Disk') => h('span', { class: 'disk' + n }, word + ' ' + n);
const memoryBoot = '0 · Memory OS';
function diskBootName(b) {
  if (b === 'disk1') return diskLabel(1, 'disk');
  if (b === 'disk2') return diskLabel(2, 'disk');
  return b === 'disk0' ? h('span', { class: 'disk0' }, memoryBoot) : 'unknown';
}

function installedImageLabel(img) {
  if (img === 'unknown') return faint('unknown');
  if (!img) return faint('none');
  return h('span', { class: 'mono', title: img }, shortImage(img));
}

// Stage 1 reports before it hands off. Stage 2 sends no boot report.
const attemptedOS = m => m.STATUS === 'starts' && OS[m.CURRENT_BOOT];

const pendingRequest = m => !!(m.HOLD || m.DISK1_INSTALL || m.DISK2_INSTALL || m.SYNC === 'needs a reboot');

function afterInstall(m) {
  if (m.HOLD) return 'Hold blocks install';
  return m.NEXTBOOT ? diskBootName(m.NEXTBOOT) : 'stay in memory';
}

// The memory OS can leave its last report behind as it hands off to an installed OS.
const bootUnconfirmed = m => m.STATUS === 'runs' && OS[m.REQUESTED_BOOT];

// Only the latest report can light a slot. A request can outline a different one.
function bootSummary(m) {
  const disks = disk2PhysicallyAttached(m) ? ['disk0', 'disk1', 'disk2'] : ['disk0', 'disk1'];
  const reported = m.STATUS && m.CURRENT_BOOT;
  const target = m.REQUESTED_BOOT;
  const same = reported === target;
  const last = m.EC2_STATE !== 'running' || bootUnconfirmed(m);
  const slot = (disk, n) => {
    const state = disk === reported ? (last ? 'last' : 'now') : disk === target ? 'next' : '';
    const prefix = state === 'next' ? 'Next ' : state ? 'Last ' : '';
    const text = prefix + (n === 0 && state ? memoryBoot : n);
    const cls = state === 'last' ? state : state + ' ' + disk;
    return diskSlot(m, n, text, cls);
  };
  const notes = [];
  if (!reported || reported === 'unknown') notes.push('Boot unknown');
  if (!disks.includes('disk2')) {
    if (reported === 'disk2') notes.push('Last 2 · detached');
    else if (target === 'disk2') notes.push('Requested 2 · detached');
    else if (disk2OnPage(m)) notes.push('Disk 2 detached');
  }
  if (m.DISK1_INSTALL || m.DISK2_INSTALL) notes.push(h('span', { class: 'after' }, !m.HOLD && 'After install · ', afterInstall(m)));
  else if (m.HOLD) notes.push('Hold in S3');
  if (m.SYNC === 'needs a reboot') {
    notes.push(h('span', { class: 'reboot' }, same && !notes.length ? 'Same disk · ' : '', m.SYNC));
  } else if (same && !notes.length) {
    if (last) notes.push('Same boot requested');
    else if (m.SYNC !== 'in sync') notes.push('Sync unknown');
  }
  return h('div', { class: 'boot' },
    h('div', { class: 'rail', role: 'group', 'aria-label': 'Boot disks' }, disks.map(slot)),
    notes.map(note => h('span', { class: 'sub' }, note)));
}

function diskSlot(m, n, text, cls) {
  const img = m['DISK' + n];
  const def = m['DISK' + n + '_DEFINITION'];
  const os = imageOS(img);
  const title = n ? ['Disk ' + n + ' · ' + (def || 'No definition'), os && os.textContent,
    img ? 'Reported image: ' + img : 'No image reported'].filter(Boolean).join('\n') : 'Disk 0 · Memory OS';
  return h('span', { class: cls, title },
    h('span', {}, text), n ? [os, h('span', { class: 'disk-def' }, def || 'No definition')] : icon('ram'));
}

// Show which machines a shared change reaches. The Go utility resolves inheritance and overrides.
async function confirmChange({ role, creating, definition, keys }) {
  const mine = generation;
  const parts = [];
  const title = role ? 'Change role ' + role + '?' : (creating ? 'Create' : 'Change') + ' shared definition ' + definition + '?';
  try {
    const rows = await api('GET', 'instances');
    const fallback = definition === 'default';
    const matches = m => role ? m.ROLE === role : fallback || definitionsOf(m).includes(definition);
    const users = rows.filter(matches);
    const unresolved = rows.filter(m => !matches(m) && errorsOf(m).length);
    parts.push(h('div', {}, h('h3', {}, plural(users.length, 'machine') + ' in scope'),
      fallback && h('p', {}, 'The default supplies missing settings across the fleet.'),
      h('div', { class: 'scope-list' }, users.map(machineIdentity))),
      unresolved.length > 0 && note('warn', 'warn', 'Other machines have errors. The list above may be incomplete.',
        h('div', { class: 'scope-list' }, unresolved.map(m => [machineIdentity(m), h('p', { class: 'lines' }, errorsOf(m).join('\n'))]))),
      note('warn', 'warn', 'Shared settings affect future installs. An install that already waits in S3 keeps its images. Disk overrides still apply.'));
    const labels = { DEFINITION: 'New definition', STAGE1_IMAGE: 'Stage 1 image', STAGE2_IMAGE: 'Stage 2 image' };
    parts.push(h('div', {}, Object.entries(keys).map(([key, value]) =>
      h('p', {}, labels[key] || key, ' ', value ? code(value) : faint('Remove override')))));
    if (keys.DEFINITION) {
      const doc = await api('GET', 'definitions/' + keys.DEFINITION);
      const file = definitionPrefix(keys.DEFINITION) + 'definition.env';
      parts.push(h('div', { class: 'image-ref' }, h('h3', {}, 'Images in ', code(keys.DEFINITION)),
        IMAGE_KEYS.map(k => h('p', {}, labels[k], ' ', doc[k + '_FROM'] === file ? code(doc[k]) : faint('Inherited on the machine')))));
    }
  } catch (e) {
    if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
    if (mine === generation) await ask({ title: 'Cannot review changes', parts: [errorNote(e), 'Nothing was saved.'] });
    return false;
  }
  if (mine !== generation) return false;
  parts.push(h('p', {}, 'Saving does not start an install or reboot.'));
  const go = await ask({ title, parts, ok: 'Confirm shared change' });
  return go && mine === generation;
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
  if (m.EC2_STATE !== 'running') s = [isGone(m) ? 'Gone' : m.EC2_STATE === 'stopped' ? 'Stopped' : 'EC2 ' + (m.EC2_STATE || 'unknown'), 'off', 'stop'];
  else if (m.HOLD) s = holdActive(m) ? ['Holding', 'parked', 'hold'] : ['Queued', 'parked', 'clock'];
  else if (errs.length || m.STATE === 0) s = ['Need you', 'needs', 'error'];
  else if (attemptedOS(m) && m.SYNC === 'in sync') s = ['Stage 1 tried ' + attemptedOS(m), 'up', m.CURRENT_BOOT];
  else if (attemptedOS(m)) {
    s = m.SYNC === 'needs a reboot' ? ['Queued', 'parked', 'clock'] : ['Boot unconfirmed', 'moving', 'boot'];
  } else if (bootUnconfirmed(m)) s = ['Boot unconfirmed', 'moving', 'boot'];
  else if (m.STATUS === 'runs' && m.SYNC === 'needs a reboot') s = ['Queued', 'parked', 'clock'];
  else if (m.STATUS === 'runs') {
    s = m.SYNC === 'in sync' && (m.DISK1_INSTALL || m.DISK2_INSTALL) ? ['Install pending', 'moving', 'install'] : ['Memory OS work', 'moving', 'ram'];
  } else if (m.STATUS === 'stays' && (m.DISK1_INSTALL || m.DISK2_INSTALL) && m.SYNC === 'needs a reboot') s = ['Queued', 'parked', 'clock'];
  else if (m.STATUS === 'stays' && m.REQUESTED_BOOT === 'disk0' && !m.DISK1_INSTALL && !m.DISK2_INSTALL) s = ['Memory OS stayed', 'parked', 'ram'];
  else if (m.STATUS === 'stays') s = ['Memory OS stayed', 'needs', 'warn'];
  else if (pendingRequest(m)) s = ['Queued', 'parked', 'clock'];
  else s = ['No status', 'parked', 'unknown'];
  if (s[1] !== 'off' && errs.length) s = [s[0], 'needs', 'error'];
  const [label, group, glyph] = s;
  return { label, group, glyph, tone: group === 'up' ? m.CURRENT_BOOT : group };
}

function pill(m) {
  const s = stateOf(m);
  return h('span', { class: 'pill ' + s.tone + ' phase-' + s.glyph,
    title: s.group === 'up' ? 'Stage 1 reported a boot attempt matching S3. Stage 2 is unverified.' : null },
    icon(s.glyph), s.label);
}

const claimed = m => m.USED == null ? 'Unknown' : m.USED ? 'Yes' : 'No';
const marker = m => m.MEMBERSHIP && m.MEMBERSHIP !== 'unregistered' ? m.MEMBERSHIP : '';
const membership = m => marker(m) || (m.USED == null ? 'Unknown' : 'Unregistered');
const label = m => m.NAME || m.INSTANCE_ID;
function filePills(m) {
  const tags = requestPills(m);
  return tags.length ? tags : faint('none');
}

// Count the Stage 1 attempts matching the request, split by disk.
function stateCounts(rows) {
  const count = { '': rows.length, disk1: 0, disk2: 0 };
  for (const m of rows) {
    const { tone } = stateOf(m);
    count[tone] = (count[tone] || 0) + 1;
  }
  count.up = count.disk1 + count.disk2;
  return count;
}

function bar(count, disksOnly = false) {
  const kinds = disksOnly ? Object.keys(OS) : Object.keys(GROUPS).flatMap(g => g === 'up' ? Object.keys(OS) : g);
  const parts = kinds.filter(g => count[g]);
  const describe = g => count[g] + ' ' + (OS[g] ? 'tried ' + OS[g] : GROUPS[g].toLowerCase());
  const summary = parts.map(describe).join(', ') || 'No machines';
  return h('span', disksOnly ? { class: 'dot up', title: summary, 'aria-hidden': 'true' }
    : { class: 'bar', role: 'img', 'aria-label': summary },
    parts.map(g => h('span', { class: g, style: 'flex:' + count[g], title: describe(g) })));
}

/* ---------- Install and Boot, the two actions on one machine. Go says which disks they may use, and why not. ---------- */
const COLORS = ['', 'Blue', 'Green'];
// The OS of an image in words, for a sentence or a button.
const osText = image => imageOS(image)?.textContent || shortImage(image.split('@')[0]);

// What the last completed install put on a disk. A disk that was installed without an identity has
// only the image that the memory OS reported. A wipe that has started leaves the disk unknown.
function installedOn(m, n) {
  if (m[`DISK${n}_INSTALLED_ID`]) return m[`DISK${n}_INSTALLED_STAGE2`];
  if (m[`DISK${n}_INSTALL`] || !m.STATUS) return 'unknown';
  return m['DISK' + n] || '';
}

const imageOnDisk = (image, n) => (!n ? 'Memory OS' : !image ? 'Nothing installed' : image === 'unknown' ? 'Unknown' : osText(image));
const diskOS = (m, n) => imageOnDisk(installedOn(m, n), n);

const sentence = text => text[0].toUpperCase() + text.slice(1) + '.';

function machineIdentity(m) {
  return h('p', { class: 'who' }, m.NAME && [m.NAME, ' '], code(m.INSTANCE_ID));
}

function actionFailure(e) {
  const parts = sentences(e);
  if (e.status === 412) parts.push(h('p', {}, 'Start the action again to review a new preview.'));
  return parts;
}

// Nothing is selected when the dialog opens, also when only one disk is possible.
async function askTarget(m, action, definitions) {
  const choices = m[action === 'install' ? 'INSTALL_CHOICES' : 'BOOT_CHOICES'];
  const disks = choices.map(c => h('input', { type: 'radio', name: 'disk', value: c.disk, disabled: !!c.refusal }));
  const picked = () => disks.find(d => d.checked)?.value;
  const os = action === 'install' && h('select', { id: 'install-definition' },
    h('option', { value: '' }, 'Choose…'),
    definitions.map(d => h('option', { value: d.name }, d.name + (d.os === d.name ? '' : ' · ' + d.os))));
  const hold = action === 'boot' && h('label', { class: 'box', id: 'boot-hold', hidden: true },
    h('input', { type: 'checkbox', checked: true, disabled: true }), 'Hold. The machine stays in the memory OS until you boot an installed OS.');
  const parts = [machineIdentity(m),
    h('fieldset', { class: 'radio', onchange: () => { if (hold) hold.hidden = picked() !== '0'; } },
      h('legend', {}, action === 'install' ? 'Erase and install' : 'Boot'),
      choices.map((c, i) => h('label', {}, disks[i],
        h('span', {}, diskLabel(c.disk), ' · ', diskOS(m, c.disk), m.ACTIVE === 'disk' + c.disk && ' · Active',
          (c.refusal || c.warning) && h('span', { class: 'sub' }, c.refusal || c.warning))))),
    hold, os && h('label', { class: 'field' }, 'Operating system', os)];
  const go = await ask({ title: (action === 'install' ? 'Install on ' : 'Boot ') + label(m), parts,
    ok: 'Continue', ready: () => !!picked() && (!os || !!os.value) });
  return go ? { disk: picked(), ...(os && { definition: os.value }) } : null;
}

// What the operator agrees to. Every fact comes from the preview of Go, never from the page behind the dialog, because the
// machine or the definition can have changed since the page read them. The confirmation holds only for these facts.
function askConfirm(answer) {
  const p = answer.preview;
  const n = p.disk;
  const m = { INSTANCE_ID: p.instance_id, NAME: p.name };
  const change = to => h('p', { class: 'change' }, diskLabel(n), ' ', imageOnDisk(p.installed, n), to && [' → ', h('strong', {}, to)]);
  if (p.replacement) {
    const os = osText(p.replacement);
    return ask({ title: `Erase disk ${n} on ${label(m)}?`, danger: true, ok: `Erase disk ${n}, install ${os} and reboot`,
      parts: [machineIdentity(m), change(os),
        note('bad', 'warn', p.active && h('p', {}, h('strong', {}, `Disk ${n} is the running OS.`)),
          h('p', {}, `All data on disk ${n} will be permanently erased.`),
          h('p', {}, `After installation the machine will boot disk ${n}.`),
          h('p', {}, 'You cannot cancel after confirmation.')),
        sentences(answer)] });
  }
  return ask({ title: `Boot ${label(m)} from disk ${n}?`, ok: n ? `Reboot into disk ${n}` : 'Hold and reboot into the memory OS',
    parts: [machineIdentity(m), change(), p.warning && note('bad', 'warn', h('span', { class: 'lines' }, sentence(p.warning))), sentences(answer)] });
}

async function readDefinitions() {
  const names = await api('GET', 'definitions');
  return Promise.all(names.map(async name => {
    const doc = await api('GET', 'definitions/' + name);
    // An image that the definition inherits can differ on this machine.
    const own = doc.STAGE2_IMAGE_FROM === definitionPrefix(name) + 'definition.env';
    return { name, os: own ? osText(doc.STAGE2_IMAGE) : name };
  }));
}

function startAction(page, action) {
  return exclusive(async () => {
    const mine = generation;
    const m = page.machine;
    const title = (action === 'install' ? 'Install on ' : 'Boot ') + label(m);
    const path = 'machines/' + m.INSTANCE_ID + '/' + action;
    const definitions = action === 'install' ? await readDefinitions() : [];
    if (mine !== generation) return;
    const target = await askTarget(m, action, definitions);
    if (!target || !canSubmit()) return;
    // The first request writes nothing. Go always answers it with the preview and its confirmation.
    const preview = await api('POST', path, target).catch(e => e);
    if (!(preview instanceof ApiError)) throw preview;
    if (mine !== generation) return;
    if (!preview.needYes) {
      await ask({ title, parts: actionFailure(preview) });
      return readMachine(page);
    }
    if (!await askConfirm(preview) || !canSubmit()) return;
    try {
      toast((await api('POST', path, { ...target, yes: true, confirmation: preview.confirmation })).output);
      page.problem = null;
    } catch (e) {
      if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
      if (mine !== generation) {
        await ask({ title, parts: [code(m.INSTANCE_ID), ...actionFailure(e)] });
        if (listOpen) route();
        return;
      }
      // The request can be in S3 already, so the page keeps the answer next to what S3 says.
      const failure = e instanceof ApiError ? e : new Error('The answer was lost. The request may be in S3. ' + e.message);
      page.problem = e.status < 500 ? null : failure;
      await Promise.all([readMachine(page), ask({ title, parts: actionFailure(failure) })]);
      return;
    }
    if (mine === generation) await readMachine(page);
    else if (listOpen) route();
  });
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
let currentPage = '';
let listOpen = false;
let fleet;
let firstFleetRead;

// Teams can be opened before the initial machine list has arrived.
function readFleet() {
  if (fleet) return fetchFleet();
  return firstFleetRead ??= fetchFleet().finally(() => { firstFleetRead = null; });
}

// The machines are shown also when the teams cannot be read. Then nobody can change the teams.
async function fetchFleet() {
  const catalog = ['teams', 'applications', 'roles'].map(path => api('GET', path));
  const [rows, parents] = await Promise.all([api('GET', 'instances'), Promise.all(catalog).catch(e => {
    if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
    return e;
  })]);
  return { rows, parents };
}

// Only a missing scope means the whole fleet. A broken link must never select it.
const scopeOf = params => params.getAll('scope').length > 1 ? '' : params.get('scope');
const scopeHref = scope => '#/machines?' + new URLSearchParams({ scope });

// The list and the menu share one read. Each path owns its machines and its
// immediate children, so siblings with similar names never share a selection.
function setFleet({ rows, parents }) {
  const scopes = new Map();
  const place = path => {
    if (!scopes.has(path)) {
      scopes.set(path, { rows: [], children: [] });
      if (path !== 'teams') place(path.slice(0, path.lastIndexOf('/'))).children.push(path);
    }
    return scopes.get(path);
  };
  place('teams');
  const problem = parents instanceof Error ? parents : null;
  // An empty team or application is in the menu too.
  if (!problem) for (const r of parents.flat()) place('teams/' + (r.TEAM || r.APPLICATION || r.ROLE)).record = r;
  for (const m of rows) for (const path of machineScopes(m)) place(path).rows.push(m);
  for (const node of scopes.values()) node.children.sort();
  fleet = { rows, scopes, problem };
  setCount('machines', rows.length);
}

// setCount sets a count that a page has just read. A read of the count that started before is dropped.
function setCount(key, value) {
  countSeq[key] = (countSeq[key] || 0) + 1;
  counts[key] = value;
  drawNav();
}

function drawNav() {
  const nav = $('#nav');
  const focused = $('a:focus', nav)?.dataset.page;
  const item = (page, text, ic, node) => {
    const current = page === currentPage;
    const open = current || currentPage.startsWith(page + '/');
    const branch = node?.children.length > 0;
    const count = node ? node.rows.length : counts[page];
    const arrow = branch && icon(open ? 'down' : 'right');
    return h('li', {}, h('a', {
      href: node || page === 'teams' ? scopeHref(page) : '#/' + page, 'data-page': page,
      'aria-current': current ? 'page' : null, 'aria-expanded': branch ? String(open) : null,
      'aria-label': node ? text : null, 'aria-description': node ? plural(count, 'machine') : null,
    }, ic ? icon(ic) : arrow, h('span', {}, text), ic && arrow,
    count == null ? null : h('span', { class: 'num' + (page === 'check' && count ? ' on' : '') }, count)),
    branch && open && h('ul', {}, node.children.map(path => item(path, path.split('/').at(-1), null, fleet.scopes.get(path)))));
  };
  nav.replaceChildren(h('h2', {}, 'Fleet'), h('ul', {}, item('machines', 'Machines', 'machines'),
    item('teams', 'Teams', 'teams', fleet?.scopes.get('teams')), item('standby', 'Standby', 'clock')),
    h('h2', {}, 'Bucket'), h('ul', {}, item('definitions', 'Definitions', 'definitions'), item('scripts', 'Scripts', 'scripts'), item('check', 'Check', 'check')));
  if (focused) [...nav.querySelectorAll('a')].find(a => a.dataset.page === focused)?.focus();
}

function setCrumbs(parts) {
  $('#crumbs').replaceChildren(...parts.map(([text, href], i) => h('li', {}, href && i < parts.length - 1 ? link(href, text) : h('span', {}, text))));
}

function read() {
  const now = new Date();
  $('#read').textContent = now.toLocaleTimeString();
  $('#read-age').replaceChildren(age(now.toISOString()));
}

// loadCounts reads the lists for the numbers in the navigation. A failure shows in the number.
async function loadCounts() {
  const get = async (key, path, count) => {
    const mine = countSeq[key] = (countSeq[key] || 0) + 1;
    let data;
    try {
      data = key === 'machines' ? await readFleet() : await api('GET', path);
    } catch (e) {
      if (countSeq[key] !== mine) return;
      $('.side').title = e.message;
      setCount(key, '!');
      return;
    }
    if (countSeq[key] !== mine) return;
    if (key === 'machines') setFleet(data);
    else setCount(key, count(data));
  };
  await Promise.all([
    !listOpen && get('machines'),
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

/* ---------- Teams, applications and roles. The page of the parent adds one child at a time. ---------- */
const KINDS = ['team', 'application', 'role'];

// writeParent sends one change and goes to the page that shows its result.
async function writeParent(path, body, scope) {
  try {
    toast((await api('POST', path, body)).output);
  } catch (e) {
    if (!(e instanceof ApiError)) throw e;
    await ask({ title: 'Not done', parts: sentences(e) });
    return;
  }
  setFleet(await readFleet());
  if (location.hash === scopeHref(scope)) await route();
  else location.hash = scopeHref(scope);
}

async function definitionSelect(current) {
  const names = await api('GET', 'definitions');
  return h('select', {}, h('option', { value: '' }, 'Choose…'), names.map(n => h('option', { value: n, selected: n === current }, n)));
}

// Without name this adds a child to parent. With name it finishes a role that an interrupted write left incomplete.
async function addChild(parent, kind, name = '') {
  const input = h('input', { autocomplete: 'off', pattern: '[a-z0-9][a-z0-9._\\-]*', required: true, value: name, readOnly: !!name });
  const definition = kind === 'role' && await definitionSelect();
  const go = await ask({ title: `Add ${kind}${parent && ' to ' + parent}`, ok: `Create the ${kind}`,
    ready: () => input.validity.valid && (!definition || !!definition.value),
    parts: [h('label', { class: 'field' }, 'Name', input, h('span', { class: 'sub' }, 'Lowercase letters, digits, dot, dash and underscore.')),
      definition && h('label', { class: 'field' }, 'Shared definition', definition),
      definition && h('p', { class: 'soft' }, 'Machines with this role get this definition at an install, unless the operator chooses another one.')] });
  if (!go) return;
  const path = (parent && parent + '/') + input.value;
  await writeParent(kind + 's/create', { [kind]: path, ...(definition && { definition: definition.value }) }, 'teams/' + path);
}

async function changeRole(role, current) {
  const definition = await definitionSelect(current);
  const go = await ask({ title: 'Default definition of ' + role, ok: 'Review the change',
    ready: () => !!definition.value && definition.value !== current,
    parts: h('label', { class: 'field' }, 'Shared definition', definition) });
  if (!go || !await confirmChange({ role, keys: { DEFINITION: definition.value } })) return;
  await writeParent('roles/set', { role, definition: definition.value }, 'teams/' + role);
}

// teamAdmin is the part of a team, application or role page that changes the teams.
function teamAdmin(scope) {
  if (fleet.problem) return note('bad', 'error', 'The teams cannot be read, so nobody can change them here.', sentences(fleet.problem));
  const node = fleet.scopes.get(scope);
  if (!node) return null;
  const path = scope.slice('teams/'.length);
  const depth = path ? path.split('/').length : 0;
  const [kind, child] = [KINDS[depth - 1], KINDS[depth]];
  const r = node.record || {};
  const button = (text, run, cls = '') => actionButton({ class: 'btn sm ' + cls, onclick: () => exclusive(run) }, text);
  const remove = () => confirmThen(`Delete ${kind} ${path}?`,
    [h('p', {}, kind === 'role' ? 'This deletes the role ID and its settings.' : `This deletes the empty ${kind}.`)], `Delete ${kind}`,
    () => writeParent(kind + 's/delete', { [kind]: path, yes: true }, scope.slice(0, scope.lastIndexOf('/'))));
  const parent = kind === 'team' || kind === 'application';
  const unfinished = r.PROBLEM?.startsWith('incomplete role');
  return h('section', { id: 'team-admin', class: 'admin', 'aria-label': kind ? `${kind} ${path}` : 'Teams' },
    kind === 'role' && h('p', {}, 'Default definition ', r.DEFINITION ? link('#/definitions/' + r.DEFINITION, r.DEFINITION) : faint('none'),
      ' · Role ID ', code(r.ROLE_ID || 'none')),
    parent && r.EXISTS && h('p', {}, 'Created ', age(r.CREATED_AT) || faint('at an unknown time')),
    parent && !r.EXISTS && note('warn', 'warn', `Roles use this path, but the ${kind} was never created. Create it before you add to it.`),
    r.PROBLEM && note('bad', 'error', h('span', { class: 'lines' }, r.PROBLEM)),
    h('div', { class: 'btns' },
      parent && !r.EXISTS && button(`Create ${kind} ${path.split('/').at(-1)}`, () => writeParent(kind + 's/create', { [kind]: path }, scope), 'pri'),
      child && (!parent || r.EXISTS) && button('Add ' + child, () => addChild(path, child), 'pri'),
      kind === 'role' && !unfinished && button('Change the default definition', () => changeRole(path, r.DEFINITION)),
      kind === 'role' && !unfinished && link('#/standby', 'Assign a machine', 'btn sm'),
      unfinished && button('Finish creating the role', () => addChild(path.slice(0, path.lastIndexOf('/')), 'role', path.split('/').at(-1)), 'pri'),
      kind && (kind === 'role' || r.EXISTS) && button('Delete ' + kind, remove, 'bad')));
}

/* ---------- Machines ---------- */
const GROUP_ORDER = ['needs', 'moving', 'parked', 'up', 'off'];

// Both roles and instances have prefixes at the root of the bucket. The branch
// between them shows a membership reported by Go, not a nested S3 path.
const rolePrefix = m => m.ROLE_ID && m.ROLE ? 'teams/' + m.ROLE + '/' : '';
const definitionPrefix = name => 'definitions/' + name + '/';

function machineScopes(m) {
  if (!rolePrefix(m)) return [];
  const parts = m.ROLE.split('/');
  if (parts.length !== 3 || parts.includes('')) return [];
  const [team, app] = parts;
  return ['teams', 'teams/' + team, 'teams/' + team + '/' + app, 'teams/' + m.ROLE];
}

function machineCrumbs(params) {
  const scope = scopeOf(params);
  const back = '#/machines' + (params.size ? '?' + params : '');
  if (scope === null) return [['Machines', back]];
  const parts = scope.split('/');
  if (parts[0] !== 'teams' || parts.length > 4 || parts.includes('')) return [['Invalid scope', back]];
  return parts.map((part, i) => [i ? part : 'Teams',
    i === parts.length - 1 ? back : scopeHref(parts.slice(0, i + 1).join('/'))]);
}

function machineHref(m) {
  const query = location.hash.indexOf('?');
  return '#/machines/' + m.INSTANCE_ID + (query < 0 ? '' : location.hash.slice(query));
}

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
      h('div', { class: 'title' }, link(machineHref(m), [icon('machines'), label(m)], 'name'), pill(m)),
      ssm(m),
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
      code(name), bar(stateCounts(members)));
    return h('li', { class: role ? 'branch' : 'branch logical' }, toggle, list);
  };
  return h('section', { class: 's3-map', 'aria-label': 'S3 map' },
    h('div', { class: 'map-head' }, h('div', { class: 'root' }, icon('bucket'), bucket),
      h('div', { class: 'legend' }, h('span', {}, 'S3 prefix'), h('span', {}, 'Membership link'), h('span', {}, 'Last report · Next request in S3'))),
    h('ul', { class: 'branches' }, [...branches.values()].map(branch)));
}

async function machinesPage(params, reuse) {
  if (!reuse) {
    const mine = generation;
    const data = await readFleet();
    if (mine !== generation) return;
    setFleet(data);
  }
  const scope = scopeOf(params);
  const rows = scope === null ? fleet.rows : fleet.scopes.get(scope)?.rows || [];
  const crumbs = machineCrumbs(params);
  const title = scope === null ? 'Machines' : crumbs.at(-1)[0] + ' · Machines';
  const admin = scope !== null && teamAdmin(scope);
  if (!rows.length) {
    const message = scope === null ? 'No machines' : scope === 'teams' ? 'No machines are assigned to a team.'
      : ['No machines are assigned to this path. ', link(scopeHref('teams'), 'Choose another team')];
    const node = h('div', { class: 'machines' }, h('div', { class: 'head' }, h('h1', { tabindex: -1 }, 'Machines')), admin, h('p', { class: 'none' }, message));
    return { title, crumbs, node };
  }
  const view = {
    layout: params.get('view') === 'map' ? 'map' : 'list', state: params.get('state') || '',
    q: params.get('q') || '', def: params.get('def') || '', pending: params.get('pending') === '1',
  };
  const defs = [...new Set(rows.flatMap(m => definitionsOf(m)))].sort();
  const sorted = [...rows].sort((a, b) => GROUP_ORDER.indexOf(stateOf(a).group) - GROUP_ORDER.indexOf(stateOf(b).group) || label(a).localeCompare(label(b)));
  const tools = h('div', { class: 'tools' });
  const count = h('span', { class: 'end', id: 'count', role: 'status' });
  const chips = h('div', { class: 'chips', role: 'group', 'aria-label': 'Show machines by state' });
  const tbody = h('tbody', { id: 'rows' });
  const results = h('div');
  const table = h('table', { class: 'tbl', id: 'fleet' }, h('caption', { class: 'sr' }, 'Machines'),
    h('thead', {}, h('tr', {},
      ['Machine', 'State', 'Disks', 'Hold / install'].map(t => h('th', { scope: 'col' }, t)), h('td'),
      h('th', { class: 'sr', scope: 'col' }, 'Problems'))), tbody);
  const layouts = h('div', { class: 'layouts', role: 'group', 'aria-label': 'Machines view' });
  for (const [value, title] of [['list', 'List'], ['map', 'S3 map']]) {
    layouts.append(h('button', { type: 'button', value, onclick: () => {
      if (view.layout === value) return;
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
    if (scope !== null) p.set('scope', scope);
    if (view.layout === 'map') p.set('view', 'map');
    if (view.state) p.set('state', view.state);
    if (view.q) p.set('q', view.q);
    if (view.def) p.set('def', view.def);
    if (view.pending) p.set('pending', '1');
    history.replaceState(null, '', '#/machines' + (p.size ? '?' + p : ''));
  };

  const find = h('input', { id: 'q', type: 'search', 'aria-label': 'Find by name, ID, role, definition, image, state or S3 path', placeholder: 'Find by name, ID, role or S3 path', value: view.q,
    oninput: e => { view.q = e.target.value; keep(); draw(); } });
  const def = h('select', { id: 'def', 'aria-label': 'Definition', onchange: e => { view.def = e.target.value; keep(); draw(); } },
    h('option', { value: '' }, 'All definitions'),
    view.def && !defs.includes(view.def) && h('option', { selected: true, disabled: true }, 'Definition unavailable'),
    defs.map(d => h('option', { selected: d === view.def }, d)));
  const pending = h('input', { type: 'checkbox', id: 'pending', checked: view.pending, onchange: e => { view.pending = e.target.checked; keep(); draw(); } });
  tools.replaceChildren(h('div', { class: 'find' }, icon('search'), find), h('label', {}, h('span', { class: 'sr' }, 'Definition'), def),
    h('label', { class: 'box' }, pending, 'Pending requests only'), count);

  const draw = () => {
    const list = shown();
    for (const chip of chips.children) chip.setAttribute('aria-pressed', String(view.state === chip.value));
    for (const button of layouts.children) button.setAttribute('aria-pressed', String(view.layout === button.value));
    count.textContent = list.length === rows.length ? plural(list.length, 'machine') : `${list.length} of ${rows.length} shown`;
    if (view.layout === 'map') {
      tbody.replaceChildren();
      results.replaceChildren(list.length ? s3Map(list) : h('p', { class: 'none' }, 'No machine matches.'));
      return;
    }
    if (!table.isConnected) results.replaceChildren(table);
    tbody.replaceChildren(...list.map(m => h('tr', { onclick: openRow },
      h('td', { 'data-l': 'Machine' }, link(machineHref(m), label(m), 'name'), h('span', { class: 'sub mono', title: m.INSTANCE_ID }, m.INSTANCE_ID),
        scope !== 'teams/' + m.ROLE && h('span', { class: 'sub role', title: m.ROLE || membership(m) }, m.ROLE || membership(m)),
        m.PREPARING && h('span', { class: 'tag' }, 'Preparing')),
      h('td', { 'data-l': 'State' }, pill(m), ssm(m)),
      h('td', { 'data-l': 'Disks' }, bootSummary(m)),
      h('td', { 'data-l': 'Hold / install' }, filePills(m)),
      h('td', { class: 'c-act' }, m.EC2_STATE === 'terminated' ? actionButton({ class: 'btn sm', onclick: () => forgetMachine(m) }, 'Forget')
        : icon('right')),
      h('td', { 'data-l': 'Problems' }, issueLines(m)))));
    if (!list.length) tbody.replaceChildren(h('tr', {}, h('td', { colSpan: 6, class: 'none' }, 'No machine matches.')));
  };
  const openRow = event => {
    if (event.target.closest('a, button') || !window.getSelection().isCollapsed) return;
    $('.name', event.currentTarget).click();
  };
  const counted = stateCounts(rows);
  for (const [g, text] of Object.entries({ '': 'All', ...GROUPS })) {
    chips.append(h('button', { class: 'chip', type: 'button', value: g, onclick: () => { view.state = g; keep(); draw(); } },
      g === 'up' ? bar(counted, true) : g && h('span', { class: 'dot ' + g }), text + ' ', h('b', {}, counted[g] || 0)));
  }
  const node = h('div', { class: 'machines' },
    h('div', { class: 'head' }, h('h1', { tabindex: -1 }, 'Machines'), layouts),
    admin, chips, tools, results);
  return { title, crumbs, node, after: () => draw() };
}

/* ---------- Machine ---------- */
let following = null;
function statusLogLines(m) {
  const log = m.STATUS_LOG;
  if (!log) return [];
  return Array.isArray(log) ? log.map(String) : [];
}

function nextBootFacts(m) {
  const installs = [1, 2].filter(n => m['DISK' + n + '_INSTALL']);
  return h('div', { id: 's-next' },
    h('div', { class: 'title' }, h('strong', {}, 'S3 requests ', diskBootName(m.REQUESTED_BOOT)),
      m.HOLD && h('span', { class: 'parked' }, 'Hold set ', age(m.HOLD_SINCE)),
      h('span', { class: m.SYNC === 'needs a reboot' ? 'parked' : 'soft' }, m.SYNC || 'Sync unknown')),
    installs.length > 0 && h('div', { class: 'title phase-install' },
      h('strong', {}, m.HOLD ? 'Hold blocks the wipe' : 'Wipe requested'),
      installs.map(n => h('span', {}, diskLabel(n), ' ', age(m['DISK' + n + '_INSTALL_SINCE']))),
      !m.HOLD && h('span', {}, 'After install · ', afterInstall(m))));
}

function forgetMachine(m) {
  return exclusive(async () => {
    const mine = generation;
    await confirmThen(`Forget ${label(m)}?`,
      [h('p', {}, 'This deletes the folder of the machine in S3. It does not terminate the instance in EC2.'), machineIdentity(m)],
      'Delete the folder', async () => {
        toast((await api('POST', 'instances/forget', { ids: [m.INSTANCE_ID] })).output);
        if (mine === generation || listOpen) route();
      });
  });
}

function stopFollowing() {
  clearTimeout(following);
  following = null;
}

// The page reads the machine again by itself, so there is no button for it. Go says when the last request is complete.
function follow(page) {
  stopFollowing();
  following = setTimeout(() => readMachine(page), stale || page.machine.PROGRESS === 'pending' ? 3000 : 30000);
}

// readMachine reads S3, EC2 and SSM and paints the page. When two reads overlap, only the later one counts.
async function readMachine(page) {
  stopFollowing();
  const mine = generation;
  const turn = page.turn = {};
  let fresh;
  try {
    fresh = await api('GET', 'instances/' + page.machine.INSTANCE_ID);
  } catch (e) {
    if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
    if (mine !== generation || page.turn !== turn) return;
    machineReadFailed(page, e);
    follow(page);
    return;
  }
  if (mine !== generation || page.turn !== turn) return;
  read();
  stale = false;
  paintMachine(page, fresh);
  lockActions();
  follow(page);
  verifyMachine(page);
}

// verifyKey names one boot of one installation. It is empty when no installed OS is known to run.
const verifyKey = m => (!m.PROGRESS && OS[m.ACTIVE] ? [m.ACTIVE, m.STATUS_SINCE, m[m.ACTIVE.toUpperCase() + '_INSTALLED_ID']].join(' ') : '');

// The Go utility runs one read-only command in the OS over SSM. The page asks once for each boot, never on a timer.
async function verifyMachine(page) {
  const key = verifyKey(page.machine);
  if (!key || page.verification?.key === key) return;
  const disk = page.machine.ACTIVE;
  const id = page.machine[disk.toUpperCase() + '_INSTALLED_ID'];
  const mine = page.verification = { key };
  paintMachine(page, page.machine);
  try {
    Object.assign(mine, await api('POST', 'machines/' + page.machine.INSTANCE_ID + '/verify', {}));
  } catch (e) {
    if (!(e instanceof ApiError || e instanceof UnreadableResponse)) throw e;
    Object.assign(mine, { VERIFICATION: 'unverified', REASON: e.message });
  }
  // The machine can boot another disk before Go asks it. That answer says nothing about the disk on the page.
  if (mine.VERIFICATION !== 'unverified' && (mine.DISK !== disk || !id || mine.INSTALLED_ID !== id
    || (mine.VERIFICATION === 'verified' && mine.RUNNING_ID !== id))) {
    Object.assign(mine, { VERIFICATION: 'unverified', REASON: 'The answer is about another disk or installation than this page shows.' });
  }
  if (page.verification === mine && page.node.isConnected) paintMachine(page, page.machine);
}

function verificationNote(page) {
  const v = page.verification;
  if (!v || v.key !== verifyKey(page.machine)) return null;
  const n = page.machine.ACTIVE.slice(-1);
  if (!v.VERIFICATION) return note('info', 'clock', h('strong', {}, 'Verifying. '), 'The Go utility asks the running OS over SSM which installation it is.');
  if (v.VERIFICATION === 'verified') {
    return note('ok', 'check', h('strong', {}, 'Verified. '), `The running OS is the installation on disk ${n}: `, code(v.RUNNING_ID),
      h('p', { class: 'soft' }, 'The health of the services on it needs its own check.'));
  }
  const mismatch = v.VERIFICATION === 'mismatch';
  return note(mismatch ? 'bad' : 'warn', mismatch ? 'error' : 'warn', h('strong', {}, mismatch ? 'Mismatch. ' : 'Unverified. '),
    h('span', { class: 'lines' }, v.REASON));
}

async function machinePage(id, params) {
  const crumbs = machineCrumbs(params);
  let m;
  try {
    m = await api('GET', 'instances/' + id);
    const scope = scopeOf(params);
    if (scope !== null && !machineScopes(m).includes(scope)) {
      return { title: id, crumbs: [...crumbs, [id]], node: h('div', {}, h('h1', {}, id),
        note('warn', 'warn', 'This machine is outside the selected path. ', link(crumbs.at(-1)[1], 'Return to the list'))) };
    }
  } catch (e) {
    if (!(e instanceof ApiError) || !e.message.startsWith('EC2 does not know')) throw e;
    return { title: id, crumbs: [...crumbs, [id]], node: h('div', {}, h('h1', {}, id), errorNote(e)) };
  }
  const page = { node: h('div', { id: 'machine' }), machine: m };
  return { title: label(m), crumbs: [...crumbs, [label(m)]], node: page.node, after: () => {
    paintMachine(page, m);
    follow(page);
    verifyMachine(page);
  } };
}

// An answer of an earlier read is no ground for a new action, so the buttons stay off until a read succeeds.
function machineReadFailed(page, e) {
  stale = true;
  if (activeAction) activeAction.cancelled = true;
  if ($('#dlg[open] button[value=ok]')) $('#dlg').close('cancel');
  paintMachine(page, page.machine);
  lockActions();
  page.node.prepend(note('warn', 'warn', h('span', { class: 'lines' }, 'Reading the machine failed. ', e.message,
    '\nThis page is old. The next read follows in 3 seconds.')));
}

// The progress of the last request, from S3 and SSM. It is the same after the page was closed and opened again.
function progressNote(m) {
  const known = m.PROGRESS_GOAL !== 'unknown';
  const goal = m.PROGRESS_GOAL === 'disk0' ? 'the memory OS' : 'disk ' + (m.PROGRESS_GOAL || '').slice(-1);
  const request = known ? 'The request to boot ' + goal : 'The last request';
  const [kind, glyph, title, more] = {
    pending: ['info', 'clock', known ? 'In progress, to boot ' + goal : 'In progress', 'It cannot be cancelled here. The page follows it by itself.'],
    failed: ['bad', 'error', request + ' failed'],
    timeout: ['warn', 'warn', request + ' took too long'],
  }[m.PROGRESS] || [];
  return kind && h('div', { id: 's-progress' }, note(kind, glyph, h('strong', {}, title + '. '), h('span', { class: 'lines' }, m.PROGRESS_REASON + '.'),
    !known && h('p', {}, 'S3 no longer says which disk was requested. The boot destination is unknown.'),
    more && h('p', { class: 'soft' }, more)));
}

// The disks as they are. Nothing here can be changed, and a waiting request is a line of its own.
function diskRows(m) {
  const row = (n, facts) => {
    const active = m.ACTIVE === 'disk' + n;
    const image = n ? installedOn(m, n) : '';
    const state = active ? 'Active' : !n ? '' : image === 'unknown' ? 'Unknown' : image ? 'Installed' : 'Empty';
    return h('li', { id: 'disk-' + n, class: 'disk' + n + (active ? ' active' : '') },
      h('span', { class: 'which' }, h('strong', {}, 'Disk ' + n), COLORS[n] && h('span', { class: 'sub' }, COLORS[n])),
      h('div', { class: 'what' }, h('div', { class: 'os' }, n ? (image && image !== 'unknown' && imageOS(image)) || diskOS(m, n) : [icon('ram'), ' Memory OS']), facts),
      h('span', { class: 'state' }, state));
  };
  const facts = n => {
    const id = m[`DISK${n}_INSTALLED_ID`];
    const image = installedOn(m, n);
    const next = m[`DISK${n}_REQUESTED_STAGE2`];
    return [
      image && image !== 'unknown' && h('span', { class: 'sub mono' }, image),
      id ? h('span', { class: 'sub' }, 'Installation ', code(id)) : image && image !== 'unknown' && h('span', { class: 'sub' }, 'No installation identity. This is what the memory OS last reported.'),
      m[`DISK${n}_INSTALL`] && h('span', { class: 'request phase-install' }, 'Install requested', next && [' · ', osText(next)], ' ', age(m[`DISK${n}_INSTALL_SINCE`])),
      n === 2 && !disk2PhysicallyAttached(m) && h('span', { class: 'sub' }, 'Not attached')];
  };
  return h('section', { id: 's-disks', 'aria-label': 'Disks' },
    h('ul', {}, row(0), row(1, facts(1)), disk2OnPage(m) && row(2, facts(2))),
    m.ACTIVE === 'unknown' && !m.PROGRESS && h('p', { class: 'soft' }, 'Nobody can tell which OS runs: ' + m.ACTIVE_UNKNOWN + '.'));
}

function paintMachine(page, m) {
  // Follow the latest report until the operator chooses a stage. Restore the focus and the open sections by their IDs.
  const y = window.scrollY;
  const panels = new Map([...page.node.querySelectorAll('details')].map(d => [d.id, d.open]));
  const focused = $(':focus', page.node);
  const linkIndex = focused?.matches('a') && [...page.node.querySelectorAll('a')].indexOf(focused);
  page.machine = m;
  const id = m.INSTANCE_ID;
  const button = (action, text, cls = '') => actionButton({ id: 'machine-' + action, class: 'btn ' + cls, disabled: m.PROGRESS === 'pending',
    onclick: () => startAction(page, action) }, text);
  const running = m.EC2_STATE === 'running';
  const state = stateOf(m);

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
    h('td', { 'data-l': 'Now' }, set ? [h('span', { class: 'tag' }, 'set'), ' ', age(since)] : faint('not set')),
    h('td', { class: 'wide full', 'data-l': 'What it does' }, about));

  const waiting = running && (stale || m.PROGRESS === 'pending' || m.PROGRESS === 'timeout');
  const phase = running && m.PROGRESS === 'pending' ? h('span', { class: 'pill moving phase-boot' }, icon('boot'), 'In progress')
    : m.PROGRESS || state.glyph === 'warn' ? h('span', { class: 'pill needs' }, icon('warn'), 'Check the report')
    : state.group !== 'up' && state.group !== 'off' && state.glyph !== 'ram' && pill(m);
  const top = [
    h('div', { class: 'head' }, h('div', {},
      h('div', { class: 'title' }, h('h1', { tabindex: -1 }, label(m)), phase),
      h('div', { class: 'meta' }, m.NAME && code(id), 'EC2 ' + (m.EC2_STATE || 'unknown'), ssm(m))),
      !isGone(m) && h('div', { class: 'btns' }, button('install', 'Install', 'bad'), button('boot', 'Boot'))),
    diskRows(m), nextBootFacts(m), progressNote(m), page.problem && errorNote(page.problem), verificationNote(page),
    m.ACTION_LIMIT && !errorsOf(m).includes(m.ACTION_LIMIT) && note('warn', 'info', actionLimit(m)),
    errorsOf(m).map(p => note('bad', 'error', h('span', { class: 'lines' }, p))),
    warningsOf(m).map(w => note('warn', 'warn', h('span', { class: 'lines' }, w))),
  ];

  const sections = [
    report(page, m, !waiting && state.group === 'up'),
    h('details', { class: 'fold', id: 's-request' }, h('summary', {}, 'Request files and membership'),
      h('p', {}, code(`instances/${id}/`), ' Hold wins. Boot and install files must match one of the valid states.'),
      h('dl', { class: 'kv' },
        h('dt', {}, 'Membership'), h('dd', {}, link('#/standby', membership(m))),
        h('dt', {}, 'Role'), h('dd', {}, m.ROLE || faint('none')),
        h('dt', {}, 'Role ID'), h('dd', {}, m.ROLE_ID || faint('none')),
        h('dt', {}, 'ID claimed'), h('dd', {}, claimed(m)),
        h('dt', {}, 'Preparing'), h('dd', {}, m.PREPARING ? 'Yes' : 'No')),
      h('table', { class: 'tbl' }, h('caption', { class: 'sr' }, 'Request files of ' + label(m)),
        h('thead', {}, h('tr', {}, ['File', 'Now', 'What it does'].map(t => h('th', { scope: 'col' }, t)))),
        h('tbody', {},
          requestRow('hold', m.HOLD, m.HOLD_SINCE, 'Stay in the memory OS on the next boot. Wins over everything.'),
          requestRow('disk1/install', m.DISK1_INSTALL, m.DISK1_INSTALL_SINCE, 'Wipe disk 1 and install stage 1 and stage 2 there.'),
          disk2OnPage(m) ? requestRow('disk2/install', m.DISK2_INSTALL, m.DISK2_INSTALL_SINCE, 'Wipe disk 2 and install stage 1 and stage 2 there.') : null,
          m.NEXTBOOT ? requestRow(m.NEXTBOOT === 'disk2' ? 'disk2/nextboot' : 'disk1/nextboot', true, null,
            m.HOLD ? 'Hold blocks the install and the boot request.' : 'Boot this disk after every selected install finishes.') : null))),
    h('details', { class: 'fold', id: 's-values' }, h('summary', {}, 'Disk settings and sources'),
      h('p', {}, 'For an assigned machine, disk settings and the definition the disk names override role settings. The role overrides its named definition. Common defaults come from ', code('default'), '. These settings apply at the next install and say nothing about the OS that is installed now. ',
        code('ec2-install-boot instance set'), ' changes them.'),
      h('h3', {}, diskLabel(1)), diskSettingsTable(1),
      disk2SettingsActive(m) ? h('div', {}, h('h3', {}, diskLabel(2)), diskSettingsTable(2)) : null),
  ];
  page.node.replaceChildren(...[top, sections].flat(Infinity).filter(Boolean));
  for (const panel of page.node.querySelectorAll('details')) {
    if (panel.classList.contains('stage') && !page.choseStage) continue;
    if (panels.has(panel.id)) panel.open = panels.get(panel.id);
  }
  if (focused) {
    const field = focused.matches('summary') ? $('#' + focused.parentElement.id + ' > summary')
      : focused.matches('a') ? page.node.querySelectorAll('a')[linkIndex] : document.getElementById(focused.id);
    field?.focus({ preventScroll: true });
  }
  window.scrollTo(0, y);
}

function report(page, m, matched) {
  const latest = attemptedOS(m) ? 1 : m.STATUS === 'runs' || m.STATUS === 'stays' ? 0 : null;
  const lines = statusLogLines(m);
  const disks = disk2OnPage(m) ? [1, 2] : [1];
  const log = latest != null && [
    !lines.length ? faint('No log lines in the report.') : latest === 0 &&
      h('p', { class: 'lines tail' }, lines.filter(line => line.trim()).slice(-2).join('\n')),
    h('details', { id: 's-log' }, h('summary', {}, 'Status log and build'),
      h('p', { class: 'soft' }, 'Status ', code(m.STATUS), ' · Build ', code(m.STATUS_COMMIT || 'unknown'), m.STATUS_SINCE && [' · Uploaded ', code(m.STATUS_SINCE)]),
      lines.length > 0 && h('pre', { class: 'lines raw', 'aria-label': 'Status log from the machine' }, lines.join('\n'))),
  ];
  const stage = (n, title, ...body) => {
    const active = latest === n;
    return h('details', { id: 's-stage' + n, class: 'stage', open: active },
      h('summary', { class: 'title', onclick: () => { page.choseStage = true; } },
        h('strong', {}, 'Stage ' + n), title,
        active && h('span', { class: 'upload' }, 'Last report ', age(m.STATUS_SINCE))),
      h('div', { class: 'stage-body' }, active && log, body));
  };
  const scripts = (n, stage) => {
    const order = m['DISK' + n + '_STAGE' + stage + '_SCRIPTS_ORDER'];
    return order == null ? faint('Unknown') : order ? code(order.split(',').join(' → ')) : faint(stage ? 'None' : 'Built in');
  };
  const diskFacts = rows => h('div', { class: 'stage-disks' }, disks.map(n =>
    h('div', {}, h('h3', {}, diskLabel(n), n === 2 && !disk2PhysicallyAttached(m) && ' · detached'),
      h('dl', { class: 'kv' }, rows(n).map(([key, value]) => [h('dt', {}, key), h('dd', {}, value)])))));
  const configured = (n, key) => {
    const value = m['DISK' + n + '_' + key];
    return value ? code(value) : faint(value == null ? 'Unknown' : 'None');
  };
  return h('section', { id: 's-now', 'aria-label': 'Boot stages' },
    stage(0, m.STATUS === 'stays' ? 'Memory OS stayed' : bootUnconfirmed(m) ? 'Memory OS · Boot unconfirmed' : 'Memory OS',
      h('details', { id: 's-install-scripts' }, h('summary', {}, 'Configured install scripts'),
        diskFacts(n => [['Install order', scripts(n, 0)]]))),
    stage(1, latest === 1 ? h('span', { class: (matched ? 'pill ' : '') + 'phase-boot' },
      icon('boot'), ' Tried to start ' + attemptedOS(m)) : 'Start an OS disk',
      h('p', { class: 'soft' }, 'The memory OS can also answer SSM. Verify the OS and services separately.'),
      diskFacts(n => [['Configured', configured(n, 'STAGE1_IMAGE')], ['Transition', configured(n, 'TRANSITION')], ['Kernel options', configured(n, 'KERNEL_OPTIONS')]])),
    stage(2, 'Installed OS · ' + (page.verification?.key === verifyKey(m) && page.verification.VERIFICATION === 'verified' ? 'Verified' : 'Boot unverified'),
      h('p', { class: 'soft' }, 'Stage 2 sends no boot report. The Go utility asks it over SSM which installation it is. The configured scripts are copied at install, and nothing here says how they ended.'),
      m.HOLD && h('p', { class: 'parked' }, 'Under hold the memory OS carries forward previous images without checking the disks.'),
      diskFacts(n => [['Last reported', installedImageLabel(m['DISK' + n])], ['Configured', installedImageLabel(m['DISK' + n + '_STAGE2_IMAGE'] ?? 'unknown')], ['Boot scripts', scripts(n, 2)]])));
}

// Only the PUT decides whether Go acknowledged a save. Never repeat it on a failed read.
async function saveAndRead(result, write, path) {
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

/* ---------- Standby ---------- */

const preparation = 'Preparing for the first boot. The machine stays in the memory OS until its first install. Open the machine and choose Install.';

// Only the utility decides whether the launch, reservation or assignment is valid.
// Keep the same instance and destination when the operator confirms.
async function standbyAction(path, body, action) {
  const target = body.id;
  for (;;) {
    try {
      const result = await api('POST', path, body);
      toast(result.output || action + ' succeeded');
      await route();
      document.getElementById('standby-' + target)?.focus();
      return;
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      if (e.status === 412) {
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
  let unavailable = null;
  const [machines, roles] = await Promise.all([api('GET', 'standby'), api('GET', 'roles').catch(e => {
    unavailable = note('bad', 'error', 'Role catalog unavailable. Standby changes are disabled.', sentences(e));
    return [];
  })]);
  const canChange = !unavailable;
  const field = (name, control) => h('label', { class: 'field' }, name, control);
  const choose = items => h('select', {},
    h('option', { value: '' }, 'Choose…'), items.map(value => h('option', { value }, value)));
  const button = (text, path, values, cls = 'btn sm') => actionButton({
    class: cls, onclick: () => exclusive(() => standbyAction(path, values(), text)),
  }, text);
  const problem = text => text && note('bad', 'error', h('span', { class: 'lines' }, text));
  const machineCard = m => {
    const id = m.INSTANCE_ID;
    const member = membership(m);
    const status = m.PROBLEM ? 'Blocked' : m.PREPARING ? 'Assigned · Preparing' : m.READY ? 'Unassigned · Ready'
      : m.ROLE ? 'Assigned' : member === 'Unregistered' ? member : 'Unavailable';
    const pool = h('input', { value: m.MEMBERSHIP, placeholder: 'unassigned/team/application' });
    const role = choose(roles.filter(r => !r.PROBLEM).map(r => r.ROLE));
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
      link(scopeHref('teams'), 'Teams and roles', 'btn')),
    unavailable,
    machines.length ? h('ul', { class: 'cards' }, machines.map(machineCard)) : h('p', {}, 'No machines in the bucket.'));
  return { title: 'Standby', crumbs: [['Standby']], node };
}

/* ---------- Definitions ---------- */
function baseOS(doc) {
  const os = imageOS(doc.STAGE2_IMAGE);
  return os && h('div', { class: 'base-os', title: 'Inferred from the configured Stage 2 image' },
    'Base OS', os, h('span', { class: 'sub' }, 'inferred from image'));
}

async function definitionsPage() {
  const [names, rows] = await Promise.all([api('GET', 'definitions'), api('GET', 'instances')]);
  const docs = await Promise.all(names.map(n => api('GET', 'definitions/' + n)));
  setCount('definitions', names.length);
  const card = (name, doc) => {
    const users = rows.filter(m => definitionsOf(m).includes(name));
    const scripts = k => (doc[k + '_ORDER'] || '').split(',').filter(Boolean);
    const kv = (t, v) => [h('dt', {}, t), h('dd', {}, v)];
    return h('li', { class: 'card' }, h('h2', {}, link('#/definitions/' + name, name), h('small', {}, (name === 'default' ? 'the fallback, ' : '') + plural(users.length, 'machine'))),
      bar(stateCounts(users)),
      baseOS(doc),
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
      h('div', { class: 'stack' }, doc && baseOS(doc), image('STAGE1_IMAGE', 'Stage 1 image'), image('STAGE2_IMAGE', 'Stage 2 image'), image('KERNEL_OPTIONS', 'Kernel options'))),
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
  const formBox = h('form', { onsubmit: e => { e.preventDefault(); exclusive(save); } });
  // draw shows a document that was read, with its version: the notes, the form and the placeholders come from it.
  const draw = fresh => {
    doc = fresh;
    form = definitionForm(doc, file, scripts);
    notes.replaceChildren(...definitionProblems(doc).map(p => note('bad', 'error', h('span', { class: 'lines' }, p))), ...(doc.WARNING ? [note('warn', 'warn', h('span', { class: 'lines' }, doc.WARNING))] : []));
    formBox.replaceChildren(form.node,
      h('div', { class: 'save' }, h('span', { class: 'soft' }, 'The file is written over the version that you read.'), actionButton({ class: 'btn pri', type: 'submit' }, 'Save the definition')), result);
  };
  const save = async () => {
    const keys = form.keys();
    if (!Object.keys(keys).length) return result.replaceChildren(note('info', 'info', 'Nothing changed.'));
    if (formBox.inert) return;
    formBox.inert = true;
    try {
      if (!await confirmChange({ definition: name, keys })) return;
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
      h('div', { class: 'btns' }, actionButton({ class: 'btn bad', onclick: () => exclusive(del) }, 'Delete ' + name))))));
  return { title: name, crumbs: [['Definitions', '#/definitions'], [name]], node };
}

async function newDefinitionPage() {
  const scripts = await api('GET', 'scripts');
  const form = definitionForm(null, '', scripts);
  const nameInput = h('input', { id: 'dn', required: true, pattern: '[A-Za-z0-9][A-Za-z0-9._\\-]*', autocomplete: 'off' });
  const result = h('div');
  const create = async () => {
    const mine = generation;
    const name = nameInput.value.trim();
    const keys = form.keys();
    if (name === 'default' && !await confirmChange({ definition: name, keys, creating: true })) return;
    try {
      const r = await api('POST', 'definitions/' + name, { keys });
      toast(r.output);
      if (mine === generation) location.hash = '#/definitions/' + name;
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      result.replaceChildren(errorNote(e));
    }
  };
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'New definition'),
    h('p', {}, 'Choose the definition by name on a role or disk.'))),
  h('form', { onsubmit: e => { e.preventDefault(); exclusive(create); } },
    h('div', { class: 'form' }, h('div', { class: 'field' }, h('label', { for: 'dn' }, 'Name'), nameInput,
      h('span', { class: 'sub' }, 'Letters, digits, dot, dash and underscore.'))),
    form.node, h('div', { class: 'save' }, h('span', { class: 'soft' }, 'Set at least one value.'), actionButton({ class: 'btn pri', type: 'submit' }, 'Create the definition')), result));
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
  const mine = generation;
  const headers = etag ? { 'If-Match': etag } : {};
  try {
    return await api('PUT', 'scripts/' + name, body, headers);
  } catch (e) {
    if (!(e instanceof ApiError) || e.status !== 409 || !e.needYes) throw e;
    if (mine !== generation) return null;
    const go = await ask({ title: `Replace ${name}?`, parts: sentences(e), ok: 'Replace the script', danger: true });
    return go && mine === generation ? api('PUT', `scripts/${name}?yes=true`, body, headers) : null;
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
    const mine = generation;
    const script = name.value.trim();
    try {
      const r = await putScript(script, editor.area.value);
      if (!r) return;
      toast(r.output);
      if (mine === generation) location.hash = '#/scripts/' + script;
    } catch (e) {
      if (!(e instanceof ApiError)) throw e;
      result.replaceChildren(errorNote(e));
    }
  };
  const node = h('div', {}, h('div', { class: 'head' }, h('div', {}, h('h1', { tabindex: -1 }, 'Upload a script'),
    h('p', {}, 'It runs as root on the machines whose definition names it.'))),
  h('form', { onsubmit: e => { e.preventDefault(); exclusive(upload); } }, h('div', { class: 'form' },
    h('div', { class: 'field' }, h('label', { for: 'sn' }, 'Name'), name), editor.node),
  h('div', { class: 'save' }, h('span', { class: 'soft' }), actionButton({ class: 'btn pri', type: 'submit' }, 'Upload the script')), result));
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
  machines: (id, p, reuse) => (id ? machinePage(id, p) : machinesPage(p, reuse)),
  standby: standbyPage,
  definitions: name => (name ? definitionPage(name) : definitionsPage()),
  scripts: name => (name ? scriptPage(name) : scriptsPage()),
  'new-definition': newDefinitionPage,
  'new-script': newScriptPage,
  check: checkPage,
};

let generation = 0;

async function route(event) {
  // Back cancels any dialog belonging to the previous page.
  if ($('#dlg').open) $('#dlg').close('cancel');
  stopFollowing();
  const main = $('#main');
  if (stale) main.replaceChildren();
  stale = false;
  lockActions();
  const mine = ++generation;
  const [path, ...query] = (location.hash.replace(/^#\/?/, '') || 'machines').split('?');
  const params = new URLSearchParams(query.join('?'));
  const [page, name] = path.split('/').map(decodeURIComponent);
  const scope = page === 'machines' ? scopeOf(params) : null;
  currentPage = page.startsWith('new-') ? page.slice(4) + 's' : page;
  if (scope !== null) currentPage = scope === 'teams' || scope.startsWith('teams/') ? scope : '';
  closeMenu();
  const hadList = !!$('.machines', main);
  listOpen = page === 'machines' && !name;
  // Drill into the current list locally. Returning from another page or
  // finishing an action reads the fleet again, including membership changes.
  const reuse = event?.type === 'hashchange' && listOpen && hadList;
  if (!reuse && (hadList || listOpen)) main.replaceChildren();
  drawNav();
  try {
    if (!ROUTES[page]) throw new Error(`There is no page ${path}.`);
    const p = await ROUTES[page](name, params, reuse);
    if (mine !== generation) return;
    if (!reuse) read();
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
  // Age the snapshot locally. Only a successful page read changes its timestamp.
  setInterval(() => {
    for (const time of document.querySelectorAll('time[datetime]')) {
      const text = ago(time.dateTime) + ' ago';
      if (time.textContent !== text) time.textContent = text;
    }
  }, 1000);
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
  route();
  loadCounts();
}

start();
