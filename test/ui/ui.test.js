// Clicks through the UI in Chromium against `task ui-demo`, and writes the pictures to /shots.
// It fails on an error in the log of the browser. Used by: task ui-test
'use strict';
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8484/';
const WEB1 = 'i-0a1b2c3d4e5f60718';
const WEB2 = 'i-0b7e41c9a2d835f06';
const WEB4 = 'i-0e52f1a6b9c3d7480';
const DB1 = 'i-0c18e5f3d7a9b4262';
const API1 = 'i-09d3a7c5e1f8b2640';
const API2 = 'i-03f6b8d2a4e917c5d';
const SLOW = 60000;

let page0;
const problems = [];
// The refusals of the API are answers with status 409 and 412, and the test makes one 502. The browser logs them as errors, and the test asks for them.
const expected = /Failed to load resource: the server responded with a status of (409|412|502)/;

function watch(page, name) {
  page.on('response', async r => {
    if (r.status() !== 400) return;
    const body = await r.text().catch(e => e.message);
    problems.push(`${name}: ${r.request().method()} ${r.url()} returned 400: ${body}`);
  });
  page.on('console', m => {
    if ((m.type() === 'error' || m.type() === 'warning') && !expected.test(m.text())) problems.push(`${name}: console ${m.type()}: ${m.text()}`);
  });
  page.on('pageerror', e => problems.push(`${name}: page error: ${e.message}`));
  page.on('requestfailed', r => problems.push(`${name}: request failed: ${r.url()} ${r.failure()?.errorText}`));
}

// onlyOff says whether there is a button for the selector and every one of them is off.
const onlyOff = sel => page0.evaluate(s => { const l = [...document.querySelectorAll(s)]; return l.length > 0 && l.every(b => b.disabled); }, sel);

function same(got, want, what) {
  if (got !== want) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}

async function instanceApi(id) {
  const r = await fetch(BASE + 'api/instances/' + encodeURIComponent(id));
  if (!r.ok) throw new Error(`instance ${id}: ${r.status}`);
  return r.json();
}

function samePostBodies(got, want, what) {
  same(got.length, want.length, what + ' length');
  for (let i = 0; i < want.length; i++) {
    const g = got[i];
    const w = want[i];
    same(JSON.stringify(g.ids), JSON.stringify(w.ids), what);
    for (const k of Object.keys(w)) {
      if (k === 'ids') continue;
      same(g[k], w[k], `${what}[${i}].${k}`);
    }
  }
}

async function waitForServer() {
  for (let i = 0; i < 180; i++) {
    try {
      if ((await fetch(BASE + 'api/bucket')).ok) return;
    } catch { /* not up yet */ }
    await new Promise(r => setTimeout(r, 1000));
  }
  throw new Error('the UI did not start in 3 minutes');
}

(async () => {
  await waitForServer();
  const browser = await chromium.launch();
  const context = await browser.newContext({ viewport: { width: 1400, height: 900 } });
  const page = await context.newPage();
  page0 = page;
  watch(page, 'page');
  // The pictures have no toast of an earlier step, and the bar of the form is in the page, not over it.
  const shot = async (name, fullPage = true) => {
    await page.evaluate(() => { document.querySelectorAll('.toast').forEach(t => t.remove()); window.scrollTo(0, 0); });
    const style = await page.addStyleTag({ content: '.save { position: static !important; }' });
    await page.screenshot({ path: `/shots/${name}.png`, fullPage });
    await style.evaluate(e => e.remove());
  };
  // open goes to a page and waits for its heading: a change of the hash alone does not reload the page.
  const open = async (hash, heading) => {
    await page.goto(BASE + hash);
    await page.locator('main h1', { hasText: heading }).first().waitFor();
  };
  const dialog = page.locator('#dlg');
  const machinePill = text => page.locator('#machine .title .pill').filter({ hasText: text });
  const statusLog = () => page.locator('#machine pre.lines.raw');
  const settled = async (state, what) => {
    await machinePill(state).waitFor({ timeout: SLOW });
    await page.locator('.note', { hasText: 'Reading again' }).waitFor({ state: 'detached', timeout: SLOW });
    console.log('ok:', what);
  };

  // A failed save or refresh must never trigger a second write.
  async function saveOutcomes(path, readPath, field, button) {
    const save = page.getByRole('button', { name: button });
    const input = page.locator(field);
    await input.fill('keep my edit');
    let writes = 0;
    const target = BASE + 'api/' + path;
    const read = BASE + 'api/' + readPath;
    await page.route(read, route => route.fulfill({ status: 502, json: { error: 'read failed' } }));
    await page.route(target, route => {
      if (route.request().method() !== 'PUT') return route.fallback();
      writes++;
      if (writes === 1 && path === 'instances') return route.fulfill({ status: 412, json: { error: 'the change is already written, but disk settings changed' } });
      if (writes === 1) return route.fulfill({ status: 409, json: { error: 'write refused' } });
      if (writes === 2) return route.fulfill({ status: 200, body: '{' });
      if (writes === 3) return route.fulfill({ status: 502, json: { error: 'the change is already written, but the fleet could not be read back', output: 'file saved' } });
      return route.fulfill({ json: { output: 'Next boot: the memory OS stays' } });
    });
    const conflict = path === 'instances' ? 'already written' : 'write refused';
    for (const message of [conflict, 'Save outcome unknown', 'fleet could not be read back', 'Saved, but']) {
      await save.click();
      if (path === 'definitions/web') await dialog.getByText('Confirm shared change').click();
      const notice = page.locator('main .note', { hasText: message });
      await notice.waitFor({ timeout: 5000 });
      if (message === 'already written') same(await page.getByText('Nothing was written', { exact: false }).count(), 0, 'no contradictory save message');
      if (message === 'fleet could not be read back') {
        same(await notice.getByText('file saved').count(), 1, button + ' keeps the write result');
        if (!await notice.getByRole('button', { name: 'Load it again' }).isVisible()) problems.push(button + ' offers no reload after a failed fleet check');
      }
      if (message === 'Saved, but' && path === 'instances') {
        if (!(await notice.innerText()).includes('Next boot:')) problems.push('failed refresh hides the next boot');
        if (!await page.locator('.toast', { hasText: 'Next boot:' }).isVisible()) problems.push('disk save waited for refresh to show the result');
      }
      same(await input.inputValue(), 'keep my edit', button + ' keeps edits');
      same(await save.isEnabled(), true, button + ' unlocks');
    }
    same(writes, 4, button + ' never retries');
    await page.unroute(target);
    if (read !== target) await page.unroute(read);
  }

  async function teamFleet() {
    const desktop = page.viewportSize();
    const base = await instanceApi(WEB1);
    const keeper = 'data/clickhouse/keeper';
    const assigned = (id, name, role, roleID, def = 'db') => ({
      ...base, INSTANCE_ID: id, NAME: name, ROLE: role, ROLE_ID: roleID, MEMBERSHIP: 'assigned/' + role,
      DEFINITION_NAMES: [def], DISK1_DEFINITION: def, DISK2_DEFINITION: def,
    });
    const rows = [
      assigned(WEB1, 'keeper-01', keeper, 'role-a1', 'keeper'),
      { ...assigned(WEB2, 'keeper-02', keeper, 'role-a1', 'keeper'), CURRENT_BOOT: 'disk2', REQUESTED_BOOT: 'disk2' },
      assigned(DB1, 'extra', keeper + '-extra', 'role-a2'),
      { ...assigned(WEB4, 'server', 'data/clickhouse/server', 'role-a3'), SYNC: 'needs a reboot' },
      assigned(API1, 'lab', 'data/clickhouse-lab/keeper', 'role-b1'),
      assigned(API2, 'replica', 'data/postgres/replica', 'role-b2'),
      assigned('i-0a6d239f58cb7410e', 'ops', 'dataops/clickhouse/keeper', 'role-c1'),
      assigned('i-0a6d239f58cb7410f', 'missing-id', keeper, ''),
      { ...base, INSTANCE_ID: 'i-0f2a4b816de9035c7', NAME: 'spare', MEMBERSHIP: 'unassigned/' + keeper,
        ROLE: '', ROLE_ID: '', USED: false, DEFINITION_NAMES: [] },
    ];
    const list = '**/api/instances';
    const detail = list + '/' + WEB1;
    let reads = 0;
    const changes = [];
    await page.route(list, route => {
      if (route.request().method() === 'PUT') {
        changes.push(route.request().postDataJSON());
        rows[0].DISK2_DEFINITION = changes.at(-1).keys.DEFINITION;
        return route.fulfill({ json: { output: 'Saved' } });
      }
      reads++;
      return route.fulfill({ json: rows });
    });
    const ownImage = 'docker.io/config0/ec2-boot-image-rocky:8-stage2';
    await page.route(detail, route => route.fulfill({ json: {
      ...rows[0], DISK2_STAGE2_IMAGE: ownImage, DISK2_STAGE2_IMAGE_FROM: `instances/${WEB1}/disk2/definition.env`,
    } }));
    const nav = page.locator('#nav');
    const item = name => nav.getByRole('link', { name, exact: true });
    const machines = nav.locator('[data-page="machines"]');
    const pair = 'keeper-01,keeper-02';
    const check = async (name, names) => {
      await page.locator('#crumbs li:last-child').getByText(name, { exact: true }).waitFor();
      same((await page.locator('#rows .name').allInnerTexts()).sort().join(), names, name + ' machines');
      same(await nav.locator('[aria-current=page]').getAttribute('aria-label'), name, name + ' selected');
    };
    try {
      await open('#/machines', 'Machines');
      same(await page.locator('#rows .name').count(), 9, 'full fleet includes the pool and missing role ID');
      await item('Teams').click();
      await check('Teams', 'extra,' + pair + ',lab,ops,replica,server');
      same(await page.locator('#fleet input, .tools [data-act]').count(), 0, 'Teams has no group actions');
      same(await item('clickhouse').count(), 0, 'applications start closed');
      await item('data').press('Enter');
      await check('data', 'extra,' + pair + ',lab,replica,server');
      same(await item('keeper').count(), 0, 'roles start closed');
      await page.keyboard.press('Tab');
      same(await item('clickhouse').evaluate(a => a === document.activeElement), true, 'Tab enters the expanded team');
      await page.keyboard.press('Enter');
      await check('clickhouse', 'extra,' + pair + ',server');
      await item('keeper').click();
      await check('keeper', pair);
      same(reads, 1, 'navigation reuses the list');
      same((await nav.locator('[aria-expanded=true] .num').allInnerTexts()).join(), '7,6,4', 'assigned, team and application totals');
      same(await item('keeper').locator('.num').innerText(), '2', 'role total');
      same((await page.locator('.chip b').allInnerTexts()).join(), '2,2,0,0,0,0', 'state totals are local to the role');
      same((await page.locator('#def option').allTextContents()).join(), 'All definitions,keeper', 'only role definitions');
      same(await page.locator('.dot.up').getAttribute('title'), '1 tried OS 1, 1 tried OS 2', 'both attempted disks');
      await page.mouse.move(0, 0);
      await shot('teams');
      const slots = page.locator('#rows tr', { hasText: 'keeper-01' }).locator('.rail button');
      await slots.first().press('Enter');
      await dialog.getByText('Memory OS', { exact: true }).waitFor();
      same(await dialog.locator('select').count(), 0, 'disk 0 has no definition');
      await dialog.getByText('Close').click();
      await slots.nth(1).click();
      await dialog.locator('select').selectOption('default');
      await dialog.getByText('Cancel').click();
      same(changes.length, 0, 'inspection and cancel do not write');
      await slots.nth(2).click();
      const saveDef = dialog.getByRole('button', { name: 'Review change' });
      await saveDef.waitFor();
      same(await saveDef.isDisabled(), true, 'opening a disk does not enable a write');
      await dialog.locator('select').selectOption('default');
      await shot('disk-dialog', false);
      await saveDef.click();
      await dialog.getByText('Change disk 2 on keeper-01?').waitFor();
      await dialog.getByText(WEB1).waitFor();
      await dialog.locator('.image-ref', { hasText: 'stage2' }).waitFor();
      await dialog.locator('.note').getByText(ownImage, { exact: true }).waitFor();
      same(changes.length, 0, 'review does not write');
      await dialog.getByText('Cancel').click();
      same(changes.length, 0, 'cancel at confirmation does not write');
      await slots.nth(2).click();
      await dialog.locator('select').selectOption('default');
      await saveDef.click();
      await dialog.getByText('Confirm disk change').click();
      await slots.nth(2).getByText('default').waitFor();
      same(JSON.stringify(changes), JSON.stringify([{ ids: [WEB1], disk: '2', keys: { DEFINITION: 'default' } }]), 'one disk changes');
      await check('keeper', pair);
      same(await slots.nth(2).evaluate(el => el === document.activeElement), true, 'save returns focus to disk 2');
      await page.locator('#theme').click();
      await shot('teams-light');
      await page.locator('#theme').click();

      await slots.nth(1).click();
      await dialog.locator('select').selectOption('-');
      await saveDef.click();
      await dialog.getByText('Use the role default').waitFor();
      await page.goBack();
      await check('clickhouse', 'extra,' + pair + ',server');
      same(await dialog.isVisible(), false, 'Back cancels the confirmation for the old scope');
      same(changes.length, 1, 'Back does not write again');
      await page.check('#pending');
      same(await page.locator('#rows .name').innerText(), 'server', 'pending filter within the application');
      await item('keeper').click();
      await check('keeper', pair);
      await page.fill('#q', '01');
      // Let background bucket checks finish before reloading aborts their requests.
      await page.waitForLoadState('networkidle');
      await page.reload();
      await check('keeper', 'keeper-01');
      same(await page.locator('#count').innerText(), '1 of 2 shown', 'refresh keeps search and scope');
      same(await page.locator('#rows .open').count(), 0, 'no duplicate Open link');
      await page.locator('#rows [data-l="State"]').click();
      await page.locator('#machine h1', { hasText: 'keeper-01' }).waitFor();
      same(await item('keeper').getAttribute('aria-current'), 'page', 'detail keeps the selected role');
      // Open the role while the machine settings write is still in flight.
      await page.locator('#machine .rail button').nth(2).click();
      await page.selectOption('#own-2-DEFINITION', 'api');
      await page.fill('#own-2-STAGE2_IMAGE', '');
      await page.getByRole('button', { name: 'Save disk 2 settings' }).click();
      await dialog.getByText('Remove override').waitFor();
      same((await dialog.innerText()).includes(ownImage), false, 'a removed override will not stay in effect');
      let sendDisk;
      const saving = new Promise(resolve => { sendDisk = resolve; });
      await page.route(list, sendDisk, { times: 1 });
      await dialog.getByText('Confirm disk change').click();
      const write = await saving;
      await page.locator('#crumbs').getByRole('link', { name: 'keeper' }).click();
      await check('keeper', 'keeper-01');
      await slots.nth(2).getByText('default').waitFor();
      await write.fallback();
      await slots.nth(2).getByText('api').waitFor();
      await page.fill('#q', '');
      await page.getByRole('button', { name: 'S3 map' }).click();
      same((await page.locator('.map-machine .name').allInnerTexts()).join(), pair, 'map keeps the selected role');
      await item('dataops').click();
      await check('dataops', 'ops');
      same(await item('data').getAttribute('aria-expanded'), 'false', 'only the current team is open');
      await machines.click();
      await page.locator('#rows .name', { hasText: 'spare' }).waitFor();
      await page.setViewportSize({ width: 390, height: 844 });
      for (const name of ['Teams', 'data', 'clickhouse', 'keeper']) {
        await page.locator('#menu').click();
        await item(name).click();
        await page.locator('#side').waitFor({ state: 'hidden' });
        await page.locator('#crumbs li:last-child').getByText(name, { exact: true }).waitFor();
      }
      await check('keeper', pair);
      same((await page.locator('#crumbs li:visible').allInnerTexts()).join(), keeper.split('/').join(), 'phone shows the selected path');
      same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'team list fits the phone');
      await page.locator('#rows .mono.sub').first().click();
      await page.locator('#machine h1', { hasText: 'keeper-01' }).waitFor();
      await page.goBack();
      await check('keeper', pair);
      await page.locator('#menu').click();
      await item('keeper').waitFor();
      await page.locator('#side').evaluate(el => Promise.all(el.getAnimations().map(a => a.finished)));
      await shot('teams-phone', false);
      await page.keyboard.press('Escape');
      await page.setViewportSize(desktop);

      for (const scope of ['teams/data/clickhouse/gone', 'teams/data//keeper', '']) {
        await page.goto(BASE + '#/machines?scope=' + scope);
        await page.locator('#crumbs li:last-child').getByText(scope.endsWith('gone') ? 'gone' : 'Invalid scope').waitFor();
        await page.getByText('No machines are assigned to this path.', { exact: false }).waitFor();
        same(await page.locator('#nav [aria-current], #rows .name, .tools [data-act]').count(), 0, 'invalid path never selects the fleet');
      }

      // Opening Teams while the initial fleet is loading shares that read.
      let release;
      const loading = new Promise(resolve => { release = resolve; });
      await page.route(list, release, { times: 1 });
      const before = reads;
      await page.waitForLoadState('networkidle');
      await page.reload();
      const first = await loading;
      await nav.locator('[data-page="teams"]').click();
      await nav.locator('[data-page="teams"][aria-current]').waitFor();
      await first.fulfill({ json: rows });
      await check('Teams', 'extra,' + pair + ',lab,ops,replica,server');
      same(reads, before, 'no duplicate fleet read while loading');
      await item('data').click();
      await item('clickhouse').click();

      // A slow list read from a previous page must not replace newer membership.
      await open('#/check', 'Bucket check');
      let hold;
      const delayed = new Promise(resolve => { hold = resolve; });
      await page.route(list, hold, { times: 1 });
      await item('Teams').click();
      const earlier = await delayed;
      await page.goto(BASE + '#/machines?scope=teams/' + keeper);
      await check('keeper', pair);
      await earlier.fulfill({ json: [] });
      await (await earlier.request().response()).finished();
      await check('keeper', pair);
      same(await machines.locator('.num').innerText(), '9', 'late read cannot overwrite the menu');

      // A script preview from a previous page must never share a disk confirmation.
      await open('#/new-script', 'Upload a script');
      await page.fill('#sn', '10-hostname.sh');
      let preview;
      const uploading = new Promise(resolve => { preview = resolve; });
      await page.route('**/api/scripts/10-hostname.sh', preview, { times: 1 });
      await page.getByRole('button', { name: 'Upload the script' }).click();
      const upload = await uploading;
      await machines.click();
      await slots.nth(1).click();
      await page.locator('#rows .name', { hasText: 'keeper-01' }).click();
      await page.locator('#s-own-1 button:disabled').waitFor({ state: 'attached' });
      await upload.fulfill({ status: 409, json: { error: 'different script', need_yes: true } });
      await page.locator('#s-own-1 button:enabled').waitFor({ state: 'attached' });
      same(await dialog.isVisible(), false, 'late script preview discarded');
      same(changes.length, 2, 'upload cannot submit a disk change');

      // Open the same machine before the list's confirmed disk change reaches S3.
      await machines.click();
      await slots.nth(2).click();
      await dialog.locator('select').selectOption('web');
      await saveDef.click();
      let sendQuick;
      const quickSave = new Promise(resolve => { sendQuick = resolve; });
      await page.route(list, sendQuick, { times: 1 });
      await dialog.getByText('Confirm disk change').click();
      const quickWrite = await quickSave;
      await page.locator('#rows tr', { hasText: 'keeper-01' }).locator('[data-l="State"]').click();
      await page.locator('#rows').waitFor({ state: 'detached' });
      await quickWrite.fallback();
      await page.locator('#machine .head button:enabled', { hasText: 'Install' }).waitFor();
      same(await page.locator('#machine .head .meta a').nth(1).innerText(), 'web', 'Install sees the confirmed disk 2 definition');
      same(await page.locator('#own-2-DEFINITION option').first().textContent(), 'no change (now web)', 'disk settings use the saved definition');
      await open('#/check', 'Bucket check');
    } finally {
      await page.unroute(list);
      await page.unroute(detail);
      await page.setViewportSize(desktop);
    }
    console.log('ok: Teams, exact assignments, scoped actions, history and phone navigation');
  }

  // The same fleet includes an unapplied switch and an install targeting a different boot disk.
  async function phaseFleet() {
    const desktop = page.viewportSize();
    const path = '**/api/instances';
    await page.route(path, async route => {
      const response = await route.fetch();
      const rows = await response.json();
      const find = id => rows.find(m => m.INSTANCE_ID === id);
      const switchToTwo = { ...find(WEB1), STATE: 4, REQUESTED_BOOT: 'disk2' };
      Object.assign(find(WEB2), switchToTwo, { INSTANCE_ID: WEB2, NAME: 'web-02', CURRENT_BOOT: 'disk2' });
      Object.assign(find(WEB4), {
        STATE: 7, NEXTBOOT: 'disk2', DISK2_ATTACHED: true, DISK2_SETTINGS_ACTIVE: true,
        DISK2: switchToTwo.DISK2, DISK2_DEFINITION: switchToTwo.DISK2_DEFINITION,
      });
      Object.assign(rows.find(m => m.NAME === 'web-03'), { DISK1_INSTALL: true, NEXTBOOT: 'disk1' });
      rows.push(
        { ...switchToTwo, INSTANCE_ID: 'i-0f2a4b816de9035c7', NAME: 'web-05', SYNC: 'needs a reboot' },
        { ...find(API1), INSTANCE_ID: 'i-0a6d239f58cb7410e', NAME: 'api-03', STATE: 2, STATUS: 'runs', REQUESTED_BOOT: 'disk0', SYNC: 'in sync' },
        { ...find(API1), INSTANCE_ID: 'i-0a6d239f58cb7410f', NAME: 'api-04', STATE: 3, STATUS: 'runs', REQUESTED_BOOT: 'disk1', SYNC: 'needs a reboot' });
      await route.fulfill({ response, json: rows });
    });
    const row = name => page.locator('.map-machine, #rows tr', { hasText: name });
    const boot = name => row(name).locator('.boot');
    const checkBoot = async () => {
      const visible = async (name, text) => same(await boot(name).getByText(text, { exact: true }).isVisible(), true, name + ' shows ' + text);
      for (const name of ['api-01', 'api-03', 'web-03', 'web-04']) await visible(name, 'Last 0 · Memory OS');
      for (const name of ['db-01', 'web-01', 'web-02']) {
        await visible(name, name === 'web-02' ? 'Last 2' : 'Last 1');
        same(await row(name).locator('.pill').innerText(), name === 'web-02' ? 'Stage 1 tried OS 2' : 'Stage 1 tried OS 1', 'stage 1 attempts');
        same(await boot(name).getByText(/^Next /).count(), 0, name + ' shows a single matched disk');
      }
      same(await boot('db-01').getByText('2', { exact: true }).count(), 0, 'single disk has no second slot');
      await visible('web-01', '2');
      await visible('web-02', '1');
      await visible('web-05', 'Last 1');
      await visible('web-05', 'Next 2');
      await visible('web-05', 'needs a reboot');
      same(await row('web-05').locator('.pill').innerText(), 'Queued', 'requested OS 2 is not running');
      await visible('api-02', 'Last 1');
      same(await boot('api-02').getByText(/^Now /).count(), 0, 'stopped machine has no active disk');
      await visible('api-04', 'Last 0 · Memory OS');
      await visible('api-04', 'Next 1');
      same(await row('api-04').locator('.pill').innerText(), 'Boot unconfirmed', 'old memory report during handoff');
      await visible('web-03', 'Hold blocks install');
      same(await boot('web-03').getByText(/After install|Next /).count(), 0, 'hold overrides nextboot');
      same(await row('web-04').getByText('disk1/install', { exact: true }).isVisible(), true, 'install targets disk 1');
      same(await row('web-04').locator('.pill').innerText(), 'Install pending', 'the install disk differs from nextboot');
      same((await boot('web-04').innerText()).includes('After install · disk 2'), true, 'nextboot targets disk 2');
      same(await boot('web-04').getByText(/Boot matches|Next /).count(), 0, 'install is still pending');

      const tint = name => row(name).evaluate(el => getComputedStyle(el).backgroundColor);
      same(await tint('web-05'), await tint('web-01'), 'queued switch keeps the reported disk tint');
      same(await tint('db-01'), await tint('web-01'), 'single disk keeps the disk 1 tint');
      same(await tint('web-04'), await tint('web-03'), 'hold and install both report memory');
      same(new Set(await Promise.all(['web-01', 'web-02', 'web-04', 'api-02'].map(tint))).size, 4, 'three disk tints and stopped');
    };
    try {
      await open('#/machines?view=map', 'Machines');
      await row('web-05').waitFor();
      for (const [name, glyph] of Object.entries({
        'db-01': 'disk1', 'web-01': 'disk1', 'web-02': 'disk2', 'web-03': 'hold', 'web-04': 'install',
        'web-05': 'clock', 'api-01': 'warn', 'api-02': 'stop', 'api-03': 'ram',
      })) same(await row(name).locator('.pill use').getAttribute('href'), '#i-' + glyph, name + ' phase');
      same(await page.locator('.dot.up').getAttribute('title'), '2 tried OS 1, 1 tried OS 2', 'matching attempts exclude queued requests');
      const web = page.locator('.branch', { hasText: 'teams/demo/app/web/' });
      same(await web.locator('.bar').getAttribute('aria-label'), '1 tried OS 1, 1 tried OS 2, 1 moving, 2 waiting', 'web summary');
      await checkBoot();
      await shot('phases-map');
      await page.setViewportSize({ width: 360, height: 800 });
      same(await page.evaluate(() => document.documentElement.scrollWidth), 360, 'phase map fits the phone');
      same(await page.locator('.map-machine .pill svg:visible').count(), 10, 'all phase icons stay on the phone');
      await checkBoot();
      await shot('phases-phone');
      await page.locator('#theme').click();
      await shot('phases-phone-light');
      await page.locator('#theme').click();
      await page.setViewportSize(desktop);
      await page.getByRole('button', { name: 'List', exact: true }).click();
      await boot('web-04').locator('button').nth(1).click();
      await dialog.getByText('Disk 1 already has an install request.', { exact: false }).waitFor();
      await dialog.getByText('Cancel').click();
      await shot('phases-list');
      await page.locator('#theme').click();
      await checkBoot();
      same(await row('db-01').locator('.rail button').count(), 2, 'memory and one OS disk');
      same(await row('web-02').locator('.rail button').count(), 3, 'memory and two OS disks');
      await shot('phases-list-light');
      await page.setViewportSize({ width: 360, height: 800 });
      same(await page.evaluate(() => document.documentElement.scrollWidth), 360, 'phase list fits the phone');
      await checkBoot();
      await shot('phases-list-phone-light');
      await page.setViewportSize(desktop);
      await page.getByRole('button', { name: 'S3 map', exact: true }).click();
      await shot('phases-map-light');
      await open('#/definitions', 'Definitions');
      same(await page.locator('.card', { hasText: 'web' }).locator('.bar').getAttribute('aria-label'),
        '1 tried OS 1, 1 tried OS 2, 1 moving, 2 waiting', 'definition summary');
    } finally {
      await page.unroute(path);
      await page.setViewportSize(desktop);
      if (await page.locator('html').getAttribute('data-theme') === 'light') await page.locator('#theme').click();
    }
    console.log('ok: boot phases, disk colors and attempt totals');
  }

  async function reportEvidence() {
    const path = '**/api/instances/' + API1;
    const base = await instanceApi(API1);
    const failure = 'stage 1 could not start its OS: missing init. Staying in the memory OS once';
    const snapshot = patch => page.route(path, route => route.fulfill({ json: { ...base, ...patch } }), { times: 1 });
    const refresh = async patch => {
      await snapshot(patch);
      const old = await page.locator('#read-age time').getAttribute('datetime');
      await page.getByRole('button', { name: 'Refresh' }).click();
      await page.locator('#read-age time[datetime="' + old + '"]').waitFor({ state: 'detached' });
    };
    const stage = n => page.locator('#s-stage' + n);
    const openStages = () => page.locator('.stage[open]').evaluateAll(nodes => nodes.map(n => n.id).join());
    const writes = [];
    const record = req => { if (req.method() !== 'GET') writes.push(req.url()); };
    page.on('request', record);
    await snapshot({ STATUS_LOG: ['disk 0 mounted', failure], SSM: 'ConnectionLost', SSM_LAST_PING: base.STATUS_SINCE,
      DISK1_STAGE0_SCRIPTS: '50-install.sh,10-prepare.sh', DISK1_STAGE0_SCRIPTS_ORDER: '10-prepare.sh,50-install.sh' });
    await open('#/machines', 'Machines');
    await page.locator('#rows tr', { hasText: 'api-01' }).locator('[data-l=State]').click();
    await stage(0).locator('.tail').waitFor();
    same(await openStages(), 's-stage0', 'only the memory OS report opens');
    same((await stage(0).locator('.tail').innerText()).includes(failure), true, 'last line keeps the complete failure reason');
    same(await page.locator('.ssm', { hasText: 'ConnectionLost' }).locator('time').getAttribute('datetime'), base.STATUS_SINCE, 'ping age and state together');
    same(await statusLog().isVisible(), false, 'full log starts folded');
    await shot('machine-failure');
    await stage(0).locator('#s-install-scripts > summary').click();
    await stage(0).getByText('10-prepare.sh → 50-install.sh').waitFor();
    await stage(0).locator('#s-install-scripts > summary').click();
    await refresh({ STATUS_LOG: [], SSM: 'Unknown', SSM_LAST_PING: null,
      ERRORS: ['Missing image pair'], WARNINGS: ['Check kernel options'] });
    await page.locator('#machine .note', { hasText: 'Missing image pair' }).waitFor();
    await page.locator('#machine .note', { hasText: 'Check kernel options' }).waitFor();
    await stage(0).getByText('No log lines in the report.').waitFor();
    same(await page.locator('.ssm').innerText(), 'SSM Unknown', 'missing ping time');
    await refresh({ STATUS: '', STATUS_SINCE: '', CURRENT_BOOT: 'unknown', SYNC: '', SSM: null, SSM_LAST_PING: null });
    same(await openStages(), '', 'no stage assumed without a report');
    same(await page.locator('.ssm').innerText(), 'SSM not read', 'SSM read unavailable');
    const attempt = { STATUS: 'starts', CURRENT_BOOT: 'disk1', SYNC: 'in sync', STATUS_SINCE: '2020-01-01T00:00:00Z',
      SSM: 'Online', SSM_LAST_PING: new Date().toISOString(), STATUS_LOG: [] };
    await refresh(attempt);
    same(await openStages(), 's-stage1', 'refresh follows the latest report');
    await stage(1).getByText('Tried to start OS 1').waitFor();
    same(await stage(1).locator('time').getAttribute('title'), attempt.STATUS_SINCE, 'report age uses the upload');
    await stage(2).getByText(/Boot unverified/).waitFor();
    same(await stage(2).locator('.kv').first().isVisible(), false, 'a recent ping cannot select stage 2');
    await page.route('**/api/workflows/' + API1 + '/watch', route =>
      route.fulfill({ json: { code: 0, output: 'disk1 done' } }), { times: 1 });
    await snapshot(attempt);
    await page.locator('#wf-watch').click();
    await page.locator('#workflow-watch-note .note', { hasText: 'disk1 done' }).waitFor();
    await page.setViewportSize({ width: 360, height: 800 });
    await stage(1).locator('summary').first().click();
    await stage(2).locator('summary').press('Enter');
    await stage(2).getByText('20-ssh-keys.sh').waitFor();
    same(await openStages(), 's-stage2', 'keyboard selects the installed image details');
    same(await page.evaluate(() => document.documentElement.scrollWidth), 360, 'stages fit the phone');
    await shot('machine-stage2-phone', false);
    await refresh({ ...attempt, EC2_STATE: 'stopped', SSM: 'Stale' });
    same(await page.locator('#workflow-watch-note').innerText(), '', 'a changed SSM result retires the old watch verdict');
    same(await openStages(), 's-stage2', 'refresh retains explicit stage selection');
    same(await page.locator('.ssm').innerText().then(s => s.includes('Stale')), true, 'SSM state comes from Go');
    same(await page.locator('.rail .now').count(), 0, 'stopped machine has only history');
    await page.setViewportSize({ width: 1400, height: 900 });
    await open('#/machines', 'Machines');
    await snapshot({ STATUS: 'runs', SYNC: 'in sync', REQUESTED_BOOT: 'disk0', DISK1_INSTALL: true, NEXTBOOT: 'disk1',
      DISK1_INSTALL_SINCE: base.STATUS_SINCE, STATUS_LOG: ['pulling the image', 'registry connection refused'] });
    await open('#/machines/' + API1, 'api-01');
    let holdPoll;
    const poll = new Promise(resolve => { holdPoll = resolve; });
    await page.route(path, holdPoll, { times: 1 });
    await stage(0).locator('.tail', { hasText: 'registry connection refused' }).waitFor();
    await page.locator('#s-request > summary').click();
    const next = page.locator('#s-request tr', { hasText: 'nextboot' });
    same((await next.innerText()).includes('never'), false, 'nextboot has no reported time');
    await page.locator('#machine .rail button').nth(1).click();
    await page.fill('#own-1-STAGE2_IMAGE', 'rocky:9');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await dialog.getByText('Confirm disk change').waitFor();
    await (await poll).fulfill({ status: 502, json: { error: 'Polling failed' } });
    await page.locator('main .note', { hasText: 'Polling failed' }).waitFor();
    same(await dialog.isVisible(), false, 'failed poll cancels the disk confirmation');
    same(await onlyOff('button[data-act]'), true, 'failed automatic read locks actions');
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'failed read stops polling notice');
    await page.getByRole('button', { name: 'Read it again' }).click();
    await page.locator('#machine-install:enabled').waitFor();
    same(await next.count(), 0, 'retry reads the actual request');
    same(await page.inputValue('#own-1-STAGE2_IMAGE'), 'rocky:9', 'retry keeps the unconfirmed draft');

    // The memory OS can report a failed first install while Advice is still in flight.
    const installing = { PREPARING: true, STATUS: 'runs', CURRENT_BOOT: 'disk0', REQUESTED_BOOT: 'disk0',
      SYNC: 'in sync', DISK1_INSTALL: true };
    await refresh(installing);
    const advice = '**/api/workflows/' + API1;
    const waiting = { output: 'Wait for the memory OS to finish the first install.' };
    await snapshot({ ...installing, STATUS: 'stays', STATUS_LOG: ['first install failed'] });
    await page.route(advice, route => route.fulfill({ json: waiting }), { times: 1 });
    await page.locator('#wf-advice').click();
    await page.locator('#workflow-out pre', { hasText: waiting.output }).waitFor();
    let releaseAdvice;
    const gate = new Promise(resolve => { releaseAdvice = resolve; });
    await page.route(advice, async route => {
      await gate;
      await route.fulfill({ json: waiting });
    });
    const pending = page.waitForRequest(advice);
    await page.locator('#wf-advice').click();
    await pending;
    await stage(0).locator('.tail', { hasText: 'first install failed' }).waitFor();
    same(await page.locator('#workflow-out').innerText(), '', 'stays retires advice for runs');
    releaseAdvice();
    await page.locator('#wf-advice:enabled').waitFor();
    await page.unroute(advice);
    same(await page.locator('#workflow-out').innerText(), '', 'late advice for runs is discarded');
    same(writes.length, 0, 'stage inspection and refresh make no changes');
    page.off('request', record);
    console.log('ok: report, phone stage inspection, ages and failed polling');
  }

  async function followInstall() {
    const tab = await browser.newPage({ viewport: { width: 1280, height: 800 } });
    watch(tab, 'install');
    const m = await instanceApi(WEB1);
    const now = Date.now();
    const ago = seconds => new Date(now - seconds * 1000).toISOString();
    await tab.clock.install({ time: ago(60) });
    await tab.clock.pauseAt(new Date(now));
    let reads = 0;
    await tab.route('**/api/instances/' + WEB1, route => {
      reads++;
      return route.fulfill({ json: { ...m, STATUS: 'runs', CURRENT_BOOT: 'disk0', REQUESTED_BOOT: 'disk0',
        SSM: 'Online', SSM_LAST_PING: ago(599), STATUS_SINCE: ago(10), DISK1_INSTALL: reads === 1, DISK2_INSTALL: true,
        DISK1_INSTALL_SINCE: ago(150), DISK2_INSTALL_SINCE: ago(150), NEXTBOOT: 'disk2',
        STATUS_LOG: reads === 1 ? ['looking up the images', 'writing the stage 1 files to disk 0'] : ['installed disk 1', 'preparing disk 2'] } });
    });
    await tab.goto(BASE + '#/machines/' + WEB1);
    await tab.locator('#s-stage0[open] .tail', { hasText: 'writing the stage 1 files' }).waitFor();
    same(await tab.locator('#s-next time').count(), 2, 'each pending wipe has a request age');
    same(await tab.locator('#s-stage0 time').innerText(), '10s ago', 'report upload age is separate');
    await tab.screenshot({ path: '/shots/machine-install.png' });
    await tab.clock.fastForward(2000);
    same(await tab.locator('#read-age').innerText(), '2s ago', 'snapshot ages between reads');
    same(await tab.locator('#s-stage0 time').innerText(), '12s ago', 'report ages locally');
    same(await tab.locator('.ssm').innerText(), 'SSM Online · 10m ago', 'age changes without reclassifying SSM');
    same(reads, 1, 'age changes do not fetch the machine');
    await tab.locator('#s-stage2 > summary').click();
    await tab.locator('#s-deploy > summary').click();
    await tab.selectOption('#workflow-disk', '2');
    await tab.selectOption('#workflow-definition', 'api');
    await tab.selectOption('#workflow-boot', '1');
    await tab.locator('.rail button').nth(2).press('Enter');
    const draft = tab.locator('#own-2-KERNEL_OPTIONS');
    await draft.fill('quiet splash');
    await draft.press('Shift+Home');
    const editing = () => draft.evaluate(el => [el === document.activeElement, el.value, el.selectionStart, el.selectionEnd, scrollY].join());
    const before = await editing();
    await tab.clock.fastForward(1000);
    await tab.locator('.tail', { hasText: 'preparing disk 2' }).waitFor();
    same(await editing(), before, 'poll preserves focus, draft, selection and scroll');
    same(await tab.locator('#s-next time').count(), 1, 'only disk 2 remains pending');
    same(await tab.locator('#s-stage2 .kv').first().isVisible(), true, 'poll keeps chosen stage open');
    same((await tab.locator('#s-deploy select').evaluateAll(fields => fields.map(s => s.value))).join(), '2,api,1', 'poll keeps workflow choices');
    // Even after a successful retry, a preview from before the failed poll has expired.
    await tab.route('**/api/instances/' + WEB1, route => route.fulfill({ status: 502, json: { error: 'Poll failed' } }), { times: 1 });
    let releasePreview;
    const gate = new Promise(resolve => { releasePreview = resolve; });
    await tab.route('**/api/instances/install', async route => {
      await gate;
      await route.fulfill({ status: 409, json: { error: 'Confirm the wipe', need_yes: true } });
    });
    const preview = tab.waitForRequest('**/api/instances/install');
    await tab.locator('#machine-install').click();
    await tab.locator('#dlg button[value=ok]').click();
    await preview;
    await tab.clock.fastForward(3000);
    await tab.getByRole('button', { name: 'Read it again' }).click();
    await tab.locator('#refresh').waitFor();
    releasePreview();
    await tab.locator('#dlg[open], #machine-install:enabled').first().waitFor();
    same(await tab.locator('#dlg').isVisible(), false, 'an expired confirmation cannot retry the install');
    await tab.clock.fastForward(300000);
    await tab.getByText(/UI stopped following after 5 minutes/).waitFor();
    same(await tab.locator('.note', { hasText: 'Reading again' }).count(), 0, 'timeout ends the watch');
    await tab.waitForLoadState('networkidle');
    await tab.close();
    console.log('ok: install progress, local clock, poll state and timeout');
  }

  try {
    await reportEvidence();
    await followInstall();
    await open('#/definitions/web', 'web');
    await saveOutcomes('definitions/web', 'definitions/web', '#f-KERNEL_OPTIONS', 'Save the definition');
    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await saveOutcomes('scripts/10-hostname.sh', 'scripts/10-hostname.sh', '#script-body', 'Save the script');
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#machine .rail button').nth(1).click();
    await saveOutcomes('instances', 'instances/' + WEB1, '#own-1-KERNEL_OPTIONS', 'Save disk 1 settings');
    await teamFleet();
    await phaseFleet();

    // Machines
    await open('#/machines', 'Machines');
    await page.locator('#rows tr').nth(6).waitFor();
    same(await page.locator('#rows tr').count(), 7, 'machines');
    await page.locator('#rows tr', { hasText: 'api-02' }).getByText('SSM not registered').waitFor();
    same(await page.locator('.dot.up').getAttribute('title'), '3 tried OS 1', 'only blue in the demo attempt total');
    same(await page.locator('#rows tr').first().locator('.name').innerText(), 'api-01', 'the machine with a problem is first');
    const reported = page.locator('#rows tr', { hasText: 'web-01' }).locator('.rail .image-os');
    same((await reported.allTextContents()).join(), 'Rocky Linux 9,Rocky Linux 10', 'one definition, two reported disk images');
    await page.locator('nav#nav .num').first().waitFor();
    await shot('machines');
    await page.locator('#theme').click();
    await shot('machines-light');
    await page.locator('#theme').click();
    await page.setViewportSize({ width: 390, height: 844 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'machines fit the phone');
    await shot('machines-mobile');
    const disk = page.locator('#rows tr', { hasText: 'api-01' }).locator('.rail button').nth(1);
    const imageRef = 'docker.io/config0/ec2-boot-image-ubuntu:26.04-stage2';
    same((await disk.getAttribute('title')).includes(imageRef), true, 'hover shows the image');
    await disk.click();
    await dialog.waitFor();
    same(await dialog.locator('.image-ref code').innerText(), imageRef, 'tap reveals full installed image');
    same(await dialog.locator('.image-ref').evaluate(el => el.scrollWidth <= el.clientWidth), true, 'complete image tag fits the phone');
    await page.keyboard.press('Escape');
    await page.locator('#menu').click();
    await page.locator('#side').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('#side').waitFor({ state: 'hidden' });
    await page.setViewportSize({ width: 1400, height: 900 });
    await page.route('**/api/definitions', route => route.fulfill({ status: 502, json: { error: 'Catalog unavailable' } }), { times: 1 });
    await disk.click();
    await dialog.getByText('Catalog unavailable', { exact: false }).waitFor();
    same(await dialog.locator('.image-ref code').innerText(), imageRef, 'image available without definition lookup');
    same(await dialog.locator('select').count(), 0, 'failed lookup offers no changes');
    await dialog.getByText('Close').click();
    await page.fill('#q', 'missing');
    await page.locator('#rows .none').waitFor();
    await page.fill('#q', 'web');
    same(await page.locator('#rows tr').count(), 4, 'find');
    await page.fill('#q', '');
    await page.selectOption('#def', 'api');
    same(await page.locator('#rows tr').count(), 2, 'filter by definition');
    await page.selectOption('#def', '');
    await page.locator('.chip', { hasText: 'Need you' }).click();
    same(await page.locator('#rows tr').count(), 1, 'filter by state');
    await page.locator('.chip', { hasText: 'All' }).click();
    await page.check('#pending');
    same(await page.locator('#rows tr').count(), 3, 'only with a pending request');
    same((await page.locator('#rows tr .name').allInnerTexts()).sort().join('\n'), 'api-01\nweb-03\nweb-04', 'pending request machines');
    await page.uncheck('#pending');
    same(await page.locator('#fleet input, .tools [data-act]').count(), 0, 'no machine selection or group actions');
    console.log('ok: machines');

    // Both views use the same fleet read.
    const map = page.locator('.s3-map');
    const mapView = page.getByRole('button', { name: 'S3 map', exact: true });
    const listView = page.getByRole('button', { name: 'List', exact: true });
    const mapRequests = [];
    const recordMap = r => mapRequests.push(r.url());
    page.on('request', recordMap);
    await mapView.click();
    await map.getByText('s3://my-bucket').waitFor();
    same(await page.locator('#fleet, .tools [data-act]').count(), 0, 'map has no bulk actions');
    same(await map.locator('.name').count(), 7, 'all machines on map');
    const web = map.locator('.branch', { hasText: 'teams/demo/app/web/' });
    same(await web.locator('.name').count(), 4, 'machines sharing the web role');
    await shot('s3-map');
    await page.locator('#theme').click();
    await shot('s3-map-light');
    await page.setViewportSize({ width: 390, height: 844 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'map fits the phone');
    await shot('s3-map-mobile-light');
    await page.locator('#theme').click();
    await shot('s3-map-mobile');
    await web.locator('.group').press('Space');
    same(await web.locator('.members').isVisible(), false, 'collapse membership');
    await web.locator('.group').press('Enter');
    const installing = web.locator('.map-machine', { hasText: 'web-04' });
    same(await installing.getByText('After install · stay in memory').isVisible(), true, 'install without nextboot');
    await installing.locator('summary').press('Enter');
    const paths = installing.locator('.paths');
    await paths.getByText(`instances/${WEB4}/disk1/install`, { exact: true }).waitFor();
    await paths.getByText(`instances/${WEB4}/assigned/demo/app/web`, { exact: true }).waitFor();
    await paths.getByText(`used/${WEB4}`, { exact: true }).waitFor();
    same(await paths.locator('a').getAttribute('href'), '#/definitions/web', 'linked definition');
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'expanded paths fit the phone');
    same(await map.getByText(/boot\/disk0/).count(), 0, 'a memory OS target does not imply a boot marker');
    await page.setViewportSize({ width: 1280, height: 800 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 1280, 'map fits the laptop');
    await shot('s3-map-paths');
    await page.fill('#q', `instances/${WEB4}/disk1/install`);
    same(await map.locator('.name').innerText(), 'web-04', 'find by request key');
    await page.fill('#q', '');
    await page.check('#pending');
    same(await map.locator('.name').count(), 3, 'pending on the map');
    await page.selectOption('#def', 'web');
    same(await map.locator('.name').count(), 2, 'definition on the map');
    await page.locator('.chip', { hasText: 'Moving' }).click();
    same(await map.locator('.name').innerText(), 'web-04', 'state on the map');
    await page.fill('#q', 'missing');
    await page.getByText('No machine matches.').waitFor();
    await page.fill('#q', 'teams/demo/app/web/');
    await listView.click();
    same(await page.locator('#rows .name').innerText(), 'web-04', 'filters kept across views');
    await page.uncheck('#pending');
    await page.locator('.chip', { hasText: 'All' }).click();
    await shot('machines-laptop');
    await mapView.press('Enter');
    page.off('request', recordMap);
    same(mapRequests.join(), '', 'switching and filtering made no requests');
    await web.getByRole('link', { name: 'web-01' }).press('Enter');
    await page.locator('#machine h1', { hasText: 'web-01' }).waitFor();
    await page.goBack();
    await map.waitFor();
    same(await page.inputValue('#q'), 'teams/demo/app/web/', 'back restores the filtered map');
    await page.setViewportSize({ width: 1400, height: 900 });
    console.log('ok: S3 map, paths, filters and navigation');

    // Check: one finding
    await open('#/check', 'Bucket check');
    await page.locator('.finds li').first().waitFor();
    same(await page.locator('.finds li').count(), 1, 'findings');
    await shot('check');
    await page.getByRole('button', { name: 'Check again' }).click();
    await page.locator('.finds li').first().waitFor();
    console.log('ok: check');

    // The pages that are only read
    await open('#/definitions', 'Definitions');
    await page.locator('.card').nth(2).waitFor();
    for (const [name, label, glyph] of [
      ['api', 'Ubuntu 26.04', 'ubuntu'], ['default', 'Rocky Linux 10', 'rockylinux'], ['web', 'Rocky Linux 9', 'rockylinux'],
    ]) {
      const os = page.locator('.card', { has: page.getByRole('link', { name, exact: true }) }).locator('.base-os .image-os');
      same(await os.innerText(), label, name + ' base OS');
      same(await os.locator('use').getAttribute('href'), '#i-' + glyph, name + ' OS icon');
    }
    await shot('definitions');
    await page.locator('#theme').click();
    await shot('definitions-light');
    await page.setViewportSize({ width: 360, height: 800 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 360, 'definitions fit the phone');
    await shot('definitions-phone-light');
    await page.locator('#theme').click();
    await shot('definitions-phone');
    await page.setViewportSize({ width: 1400, height: 900 });
    await open('#/scripts', 'Scripts');
    await page.locator('#main tbody tr').nth(2).waitFor();
    await shot('scripts');
    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await page.locator('#script-body').waitFor();
    await shot('script');
    await open('#/machines/' + WEB1, 'web-01');
    same(await page.locator('#s-own-1').isVisible(), false, 'settings start folded');
    same(await page.locator('#own-1-TRANSITION').isVisible(), false, 'disk 1 settings form starts closed');
    await page.locator('#s-stage1[open] .kv').getByText(/rocky:9-stage1/).first().waitFor();
    same(await page.locator('#workflow-disk').isVisible(), false, 'workflow choices start folded');
    same(await page.locator('#s-request table').isVisible(), false, 'requests start folded');
    await shot('machine');
    await page.locator('#theme').click();
    await shot('machine-light');
    await page.locator('#theme').click();
    await page.locator('#s-log summary').click();
    await page.locator('#machine pre.lines.raw', { hasText: 'install is done' }).waitFor();
    await page.locator('#s-values > summary').click();
    await page.locator('#s-values tr', { hasText: 'rocky:9-stage2' }).first().waitFor();
    await page.locator('#s-values > summary').click();

    // Hold, and clear hold, with the reads every 3 seconds
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.getByText('touches no OS disk').waitFor();
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    await settled('Holding', 'hold');
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await settled('OS 1', 'clear hold');

    // A plain reboot asks first, names the machine, and reads again until OS 1 is back
    const showBeforeReboot = await instanceApi(WEB1);
    const sinceBeforeReboot = showBeforeReboot.STATUS_SINCE;
    // The open tab predates a reboot through the CLI.
    const rebootPath = '**/api/instances/' + WEB1;
    await page.route(rebootPath, route => route.fulfill({ json: { ...showBeforeReboot, STATUS_SINCE: '2020-01-01T00:00:00Z' } }), { times: 1 });
    await page.reload();
    await page.locator('#s-log summary').click();
    await statusLog().waitFor();
    const logAtReboot = await statusLog().innerText();
    // EC2 can accept a reboot well before the next boot report appears.
    let reads = 0, reading = false, overlap = false;
    await page.route(rebootPath, async route => {
      if (reading) overlap = true;
      reading = true;
      const n = ++reads;
      if (n === 2) await new Promise(resolve => setTimeout(resolve, 3500));
      if (n === 3) await route.fulfill({ status: 502, json: { error: 'Cannot read the report' } });
      else if (n <= 4) await route.fulfill({ json: showBeforeReboot });
      else await route.continue();
      reading = false;
    });
    await page.getByRole('button', { name: 'Reboot', exact: true }).click();
    await dialog.locator('.who', { hasText: 'web-01' }).filter({ hasText: WEB1 }).waitFor();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).click();
    const rebootNotice = page.locator('.note', { hasText: 'Reboot requested' });
    await rebootNotice.waitFor();
    same(await rebootNotice.locator('use').getAttribute('href'), '#i-boot', 'boot icon while waiting for a fresh report');
    same(await page.locator('#machine .boot').getByText('Last 1').isVisible(), true, 'previous boot while awaiting a fresh report');
    same(await machinePill('Waiting for report').isVisible(), true, 'previous OS is not marked running during reboot');
    same(await page.locator('#s-now .pill').count(), 0, 'old report carries no matching attempt badge');
    await shot('phases-reboot', false);
    await page.getByRole('button', { name: 'Read it again' }).click();
    await page.locator('#refresh:enabled').waitFor();
    same(await machinePill('Waiting for report').isVisible(), true, 'retry still waits for a newer boot report');
    same(await page.locator('#wf-watch').isDisabled(), true, 'manual Watch cannot confirm the previous boot');
    same(await page.locator('#s-now .pill').count(), 0, 'retry cannot turn the old report into a match');
    await settled('OS 1', 'reboot');
    same(await page.locator('#wf-watch').isEnabled(), true, 'Watch is available after the new report');
    same(await page.locator('#machine .boot .now').getByText('Last 1').isVisible(), true, 'reported disk after reboot');
    same(await rebootNotice.count(), 0, 'reboot notice clears after a fresh report');
    same(await page.locator('#s-now .phase-boot use').getAttribute('href'), '#i-boot', 'stage 1 reported a boot');
    await page.unroute(rebootPath);
    same(overlap, false, 'a slow status read never overlaps the next poll');
    same(reads >= 7, true, 'waits for a new report and two stable reads after retry');
    const showAfterReboot = await instanceApi(WEB1);
    same(await statusLog().innerText(), logAtReboot, 'status log unchanged across reboot');
    same(showAfterReboot.STATUS_SINCE !== sinceBeforeReboot, true, 'STATUS_SINCE changed after reboot');

    // Install of one machine: disk and boot are chosen first, and cancel sends nothing
    let sent = 0;
    const count = r => { if (r.url().includes('/api/instances/install')) sent++; };
    page.on('request', count);
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await page.selectOption('#action-disk', '2');
    await dialog.getByText('wipes disk 2 and installs').waitFor();
    await page.selectOption('#action-disk', '1,2');
    await dialog.getByText('wipes disks 1 and 2').waitFor();
    await page.selectOption('#action-boot', '2');
    await dialog.getByRole('button', { name: 'Wipe disks 1 and 2 and install, then boot disk 2 and reboot' }).waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await open('#/machines/' + DB1, 'db-01');
    await page.getByRole('button', { name: 'Boot', exact: true }).click();
    same(await dialog.locator('#action-disk option[value="2"]').count(), 0, 'no disk 2 to boot');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    same(await dialog.locator('#action-disk option').count(), 1, 'only the attached OS disk can be wiped');
    same(await dialog.locator('#action-boot option[value="2"]').count(), 0, 'no disk 2 after install');
    await dialog.locator('#action-boot').waitFor();
    await page.selectOption('#action-boot', '1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).waitFor();
    await page.selectOption('#action-boot', '');
    await dialog.getByText('The memory OS wipes disk 1').waitFor();
    same(await onlyOff('button[data-act]'), true, 'the action buttons are off while the dialog is open');
    same(sent, 0, 'requests before the confirm');
    same(await dialog.locator('input[type=checkbox]').count(), 1, 'only the reboot box');
    await shot('install-confirm', false);
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true }).waitFor();
    await dialog.locator('input[type=checkbox]').check();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    same(sent, 0, 'requests after cancel');
    await page.waitForFunction(() => [...document.querySelectorAll('button[data-act]')].some(b => b.textContent === 'Install' && !b.disabled));
    const dbPosts = [];
    const recordDb = r => { if (r.method() === 'POST' && r.url().includes('/api/instances/install')) dbPosts.push(JSON.parse(r.postData())); };
    page.on('request', recordDb);
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    same(await dialog.locator('#action-disk').inputValue(), '1', 'install defaults to disk 1');
    await page.selectOption('#action-boot', '1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).click();
    await dialog.getByText('disk 1 runs now').waitFor();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    await settled('OS 1', 'install');
    samePostBodies(dbPosts, [
      { ids: [DB1], reboot: true, yes: false, disk: '1', boot: '1' },
      { ids: [DB1], reboot: true, yes: true, disk: '1', boot: '1' },
    ], 'db-01 running reinstall');
    page.off('request', count);
    page.off('request', recordDb);

    // Pending install is cleared with Boot to the memory OS, which cancels the queued wipe
    const bootPostOk = () => page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/instances/boot') && r.ok());
    const disk1InstallRow = () => page.locator('#s-request tr', { hasText: 'disk1/install' });
    for (const id of [WEB1, WEB2]) {
      await open('#/machines/' + id, id === WEB1 ? 'web-01' : 'web-02');
      await page.locator('#machine').waitFor();
      await page.getByRole('button', { name: 'Install', exact: true }).click();
      same(await dialog.locator('.who code').innerText(), id, 'only this machine is targeted');
      await dialog.locator('input[type=checkbox]').uncheck();
      const install = dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true });
      await install.click();
      await dialog.getByText('no next boot disk is set').waitFor();
      await install.click();
      await page.locator('#s-request > summary').click();
      await disk1InstallRow().getByText('set', { exact: true }).waitFor();
      await page.getByRole('button', { name: 'Boot', exact: true }).click();
      await dialog.locator('#action-disk').waitFor();
      await page.selectOption('#action-disk', '0');
      await dialog.getByText('cancels any hold and any queued install').waitFor();
      await dialog.locator('input[type=checkbox]').uncheck();
      await Promise.all([
        bootPostOk(),
        dialog.getByRole('button', { name: 'Boot the memory OS', exact: true }).click(),
      ]);
      await disk1InstallRow().getByText('not set').waitFor();
      const queued = await instanceApi(id);
      same(queued.REQUESTED_BOOT, 'disk0', 'queued boot clears requested boot');
      same(!!queued.DISK1_INSTALL, false, 'queued boot clears disk1 install');
      same(!!queued.DISK2_INSTALL, false, 'queued boot clears disk2 install');
    }
    console.log('ok: install');

    // Install is offered on a stopped machine, and the API decides what happens
    await open('#/machines/' + API2, 'api-02');
    same(await page.getByRole('button', { name: 'Install', exact: true }).isEnabled(), true, 'install on a stopped machine');
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await page.selectOption('#action-boot', '1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1', exact: true }).waitFor();
    same(await dialog.locator('input[type=checkbox]').count(), 0, 'no reboot box for a stopped machine');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    // Later steps start on web-02. web-01 and web-02 have boot/disk0 from booting each into the memory OS. db-01 has no install pending after its install with reboot. api-02 is still stopped.

    // An answer that comes after the operator has gone to another page draws nothing there
    await open('#/machines/' + WEB2, 'web-02');
    let slow = true;
    await page.route('**/api/instances/hold', async route => {
      if (slow) await new Promise(r => setTimeout(r, 2500));
      await route.continue();
    });
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.locator('input[type=checkbox]').uncheck();
    const holdDone = page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/instances/hold') && r.ok());
    await Promise.all([
      holdDone,
      dialog.getByRole('button', { name: 'Hold', exact: true }).click(),
    ]);
    await page.evaluate(id => { location.hash = '#/machines/' + id; }, DB1);
    await page.locator('main h1', { hasText: 'db-01' }).waitFor();
    same(await page.locator('main h1').first().innerText(), 'db-01', 'the page of the machine that was opened last');
    same(await page.getByRole('button', { name: 'Clear hold' }).count(), 0, 'nothing of the other machine is drawn');
    slow = false;
    await open('#/machines/' + WEB2, 'web-02');
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.getByRole('button', { name: 'Hold', exact: true }).waitFor();
    await page.unroute('**/api/instances/hold');

    // An action that was done, and a reading after it that failed
    let broken = false;
    await page.route('**/api/instances/' + WEB2, async route => {
      if (broken) await route.fulfill({ status: 502, contentType: 'application/json', body: '{"error":"EC2 is down"}' });
      else await route.continue();
    });
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.locator('input[type=checkbox]').uncheck();
    broken = true;
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.locator('.note', { hasText: 'The action was done' }).waitFor();
    await page.locator('.note', { hasText: 'This page is old' }).waitFor();
    same(await onlyOff('button[data-act]'), true, 'the old page offers no action');
    await page.locator('#machine .rail button').nth(1).click();
    await page.fill('#own-1-STAGE2_IMAGE', 'rocky:9');
    same(await page.locator('#s-own-1 button').isDisabled(), true, 'stale disk save disabled');
    await page.locator('#s-own-1 form').evaluate(form => form.requestSubmit());
    same(await dialog.isVisible(), false, 'stale disk submission cannot reach confirmation');
    broken = false;
    let sendRetry;
    const retry = new Promise(resolve => { sendRetry = resolve; });
    await page.route('**/api/instances/' + WEB2, sendRetry, { times: 1 });
    await page.getByRole('button', { name: 'Read it again' }).click();
    const retryRead = await retry;
    same(await page.locator('#s-own-1 button:enabled').count(), 0, 'retry never unlocks the old disk form');
    await retryRead.fallback();
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().waitFor();
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.getByRole('button', { name: 'Hold', exact: true }).waitFor();
    await page.unroute('**/api/instances/' + WEB2);
    console.log('ok: late answers and a failed reading');

    // Hold without a reboot: the file is written, and nothing reads again
    await open('#/machines/' + WEB2, 'web-02');
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().waitFor();
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'no reads without a reboot');
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.getByRole('button', { name: 'Hold', exact: true }).waitFor();

    // A reboot is refused while install is pending, and boot to the memory OS clears it
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true }).click();
    await dialog.getByText('stays in the memory OS while an OS runs now').waitFor();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true }).click();
    await page.locator('#s-request > summary').click();
    await page.locator('#s-request tr', { hasText: 'disk1/install' }).locator('.tag', { hasText: 'set' }).waitFor();
    same(await page.getByRole('button', { name: 'Install', exact: true }).isEnabled(), true, 'install is still offered with install pending');
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'queued install does not wait for a reboot');
    const sinceBeforeRebootRefusal = (await instanceApi(WEB2)).STATUS_SINCE;
    await page.getByRole('button', { name: 'Reboot', exact: true }).click();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).click();
    await dialog.getByText('pending install').waitFor();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    same((await instanceApi(WEB2)).STATUS_SINCE, sinceBeforeRebootRefusal, 'cancel on need_yes reboot sent no reboot');
    await page.getByRole('button', { name: 'Boot', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await page.selectOption('#action-disk', '0');
    await dialog.locator('input[type=checkbox]').uncheck();
    await Promise.all([
      page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/instances/boot') && r.ok()),
      dialog.getByRole('button', { name: 'Boot the memory OS', exact: true }).click(),
    ]);
    await page.locator('#s-request tr', { hasText: 'disk1/install' }).getByText('not set').waitFor();
    await page.getByRole('button', { name: 'Install', exact: true }).waitFor();
    console.log('ok: refusal of a reboot');

    // Disk settings on web-01: kernel options on disk 2 only, then transition on disk 1
    const moving = await instanceApi(WEB1);
    Object.assign(moving, { STATUS: 'runs', CURRENT_BOOT: 'disk0', REQUESTED_BOOT: 'disk0', SYNC: 'in sync', DISK1_INSTALL: true });
    await page.route(rebootPath, route => route.fulfill({ json: moving }), { times: 2 });
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#machine .rail button').nth(2).click();
    const disk1KernelBefore = await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).first().innerText();
    same(await page.locator('#own-2-DEFINITION').evaluate(el => el === document.activeElement), true, 'disk 2 opens its definition selector');
    Object.assign(moving, { SYNC: 'needs a reboot', DISK1_INSTALL: false, DISK2_INSTALL: true });
    await machinePill('Queued').waitFor({ timeout: 8000 });
    same(await page.locator('#own-2-DEFINITION:focus').count(), 1, 'a status poll keeps keyboard focus');
    await page.locator('#s-next', { hasText: 'Wipe requested' }).getByText('Disk 2').waitFor();
    same(await machinePill('Install pending').count(), 0, 'a newer install request is queued');
    await page.locator('#own-2-KERNEL_OPTIONS').fill('isolcpus=2-7 nohz_full=2-7');
    await page.getByRole('button', { name: 'Save disk 2 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).filter({ hasText: 'isolcpus=2-7' }).filter({ hasText: `instances/${WEB1}/disk2/definition.env` }).waitFor();
    same(await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).first().innerText(), disk1KernelBefore, 'disk 1 kernel options unchanged');
    await page.locator('#s-own-1 summary').click();
    await page.locator('#own-1-TRANSITION').selectOption('kexec');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'TRANSITION' }).filter({ hasText: `instances/${WEB1}/disk1/definition.env` }).waitFor();
    same(await page.locator('#own-1-TRANSITION').isVisible(), true, 'disk 1 settings stay open after save');
    await page.locator('#own-1-TRANSITION').selectOption('');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'TRANSITION' }).first().filter({ hasText: '(the default)' }).waitFor();
    console.log('ok: values of a machine');

    // A definition: look, edit, save, a second save over the first, create, delete
    await open('#/definitions/web', 'web');
    await page.locator('#f-STAGE1_IMAGE').waitFor();
    const baseOS = page.locator('#s-images .base-os .image-os');
    same(await baseOS.innerText(), 'Rocky Linux 9', 'web detail shows the configured OS');
    await shot('definition');
    await page.setViewportSize({ width: 360, height: 800 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 360, 'definition detail fits the phone');
    await shot('definition-phone');
    await page.setViewportSize({ width: 1400, height: 900 });
    const puts = [];
    const saveShared = async tab => {
      await tab.getByRole('button', { name: 'Save the definition' }).click();
      await tab.locator('#dlg').getByText('Confirm shared change').click();
    };
    page.on('request', r => { if (r.method() === 'PUT' && r.url().includes('/api/definitions/web')) puts.push(JSON.parse(r.postData())); });
    await page.locator('input[name=TRANSITION][value=kexec]').check();
    await page.getByRole('group', { name: 'Stage 2 scripts' }).locator('input[value="20-ssh-keys.sh"]').check();
    let releaseScope;
    const scopeRead = new Promise(resolve => { releaseScope = resolve; });
    await page.route('**/api/instances', releaseScope, { times: 1 });
    await page.getByRole('button', { name: 'Save the definition' }).click();
    const scope = await scopeRead;
    same(await page.getByRole('button', { name: 'Delete web' }).isDisabled(), true, 'Delete cannot replace a pending save dialog');
    const scopeRows = await (await scope.fetch()).json();
    Object.assign(scopeRows.find(m => m.INSTANCE_ID === WEB2), { ROLE: '', DEFINITION_NAMES: [], ERRORS: ['Could not read disk settings'] });
    await scope.fulfill({ json: scopeRows });
    await dialog.getByText(WEB1, { exact: true }).waitFor();
    await dialog.locator('.note').getByText(WEB2, { exact: true }).waitFor();
    await dialog.getByText('Could not read disk settings').waitFor();
    await dialog.getByText('Confirm shared change').click();
    await page.locator('.note.is-ok', { hasText: 'Each instance that uses it gets this at the next install.' }).waitFor();
    same(JSON.stringify(puts[0]), JSON.stringify({ keys: { TRANSITION: 'kexec', STAGE2_SCRIPTS: '10-hostname.sh,20-ssh-keys.sh,30-agent.sh' } }), 'a save sends only the keys that changed');
    const second = await context.newPage();
    watch(second, 'second page');
    await second.goto(BASE + '#/definitions/web');
    await second.locator('#f-STAGE1_IMAGE').waitFor();
    await second.locator('input[name=TRANSITION][value=switchroot]').check();
    await saveShared(second);
    await second.locator('.note.is-ok').waitFor();
    await page.locator('input[name=TRANSITION][value=switchroot]').check();
    await saveShared(page);
    await page.locator('.note.is-bad', { hasText: 'somebody else changed definitions/web/definition.env' }).waitFor();
    await page.getByRole('button', { name: 'Load it again' }).click();
    await page.locator('.note.is-bad').waitFor({ state: 'detached' });
    await page.locator('#f-STAGE1_IMAGE').waitFor();
    await page.locator('input[name=TRANSITION][value=switchroot]:checked').waitFor();
    await second.close();
    // Only inheriting the Stage 2 image changes the base OS.
    for (const stage of [1, 2]) {
      const field = '#f-STAGE' + stage + '_IMAGE';
      const image = await page.inputValue(field);
      await page.fill(field, '');
      await saveShared(page);
      await page.waitForFunction(s => document.querySelector(s).placeholder.includes('from definitions/default/definition.env'), field);
      same(await baseOS.innerText(), stage === 2 ? 'Rocky Linux 10' : 'Rocky Linux 9', 'inherited Stage ' + stage);
      await page.fill(field, image);
      await saveShared(page);
      await page.waitForFunction(s => document.querySelector(s).placeholder === 'not set', field);
      same(await baseOS.innerText(), 'Rocky Linux 9', 'web image restored');
    }
    console.log('ok: definition and 412');

    await open('#/new-definition', 'New definition');
    const defaults = [];
    page.on('request', r => { if (r.method() === 'POST' && r.url().endsWith('/api/definitions/default')) defaults.push(r); });
    await page.fill('#dn', 'default');
    await page.fill('#f-KERNEL_OPTIONS', 'quiet');
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await dialog.getByText('Create shared definition default?').waitFor();
    await dialog.getByText(WEB1, { exact: true }).waitFor();
    await dialog.getByText(API1, { exact: true }).waitFor();
    await dialog.getByText('quiet', { exact: true }).waitFor();
    await dialog.getByText('Cancel').click();
    same(defaults.length, 0, 'cancel sends no default creation');
    await page.fill('#dn', 'staging');
    await page.fill('#f-STAGE1_IMAGE', 'docker.io/config0/ec2-boot-image-rocky:10-stage1');
    await page.fill('#f-STAGE2_IMAGE', 'docker.io/config0/ec2-boot-image-rocky:10-stage2');
    await page.fill('#f-KERNEL_OPTIONS', 'quiet');
    await page.getByRole('group', { name: 'Stage 2 scripts' }).locator('input[value="30-agent.sh"]').check();
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await page.locator('main h1', { hasText: 'staging' }).waitFor();
    await page.locator('#f-KERNEL_OPTIONS').waitFor();
    same(await page.inputValue('#f-KERNEL_OPTIONS'), 'quiet', 'staging kernel options');
    await page.locator('#nav a[data-page=definitions] .num', { hasText: '4' }).waitFor();
    // A definition by itself falls back to Rocky 10. The web role supplies Rocky 9 first.
    await page.fill('#f-STAGE2_IMAGE', '');
    await saveShared(page);
    await page.locator('#f-STAGE2_IMAGE[placeholder*="definitions/default/"]').waitFor();
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#machine .rail button').nth(1).click();
    await page.selectOption('#own-1-DEFINITION', 'staging');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await dialog.getByText('Stage 2 image Inherited on the machine').waitFor();
    same((await dialog.innerText()).includes('rocky:10-stage2'), false, 'review omits standalone fallback');
    await dialog.getByText('Cancel').click();
    await open('#/definitions/staging', 'staging');
    await page.getByRole('button', { name: 'Delete staging' }).click();
    await dialog.getByText('definitions/staging/definition.env', { exact: true }).waitFor();
    await dialog.getByRole('button', { name: 'Delete staging' }).click();
    await page.locator('main h1', { hasText: 'Definitions' }).waitFor();
    await page.locator('.card').nth(2).waitFor();
    same(await page.locator('.card', { hasText: 'staging' }).count(), 0, 'the deleted definition');
    console.log('ok: create and delete a definition');

    // The delete of a definition in use is refused
    await open('#/definitions/web', 'web');
    await page.getByRole('button', { name: 'Delete web' }).click();
    await dialog.getByRole('button', { name: 'Delete web' }).click();
    await dialog.getByText('in use by').waitFor();
    await dialog.getByText('web-01').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();

    // A script: upload with a file, edit, delete; the refusal names the definition
    await open('#/new-script', 'Upload a script');
    await page.setInputFiles('#script-file', { name: 'upload.sh', mimeType: 'text/x-shellscript', buffer: Buffer.from('#!/bin/bash\necho hello\n') });
    await page.waitForFunction(() => document.querySelector('#script-body').value.includes('echo hello'));
    same(await page.inputValue('#sn'), 'upload.sh', 'the name from the file');
    await page.getByRole('button', { name: 'Upload the script' }).click();
    await page.locator('main h1', { hasText: 'upload.sh' }).waitFor();
    await page.locator('#nav a[data-page=scripts] .num', { hasText: '4' }).waitFor();
    await page.fill('#script-body', '#!/bin/bash\necho changed\n');
    await page.getByRole('button', { name: 'Save the script' }).click();
    await dialog.getByText('has other content').waitFor();
    await dialog.getByRole('button', { name: 'Replace the script' }).click();
    await page.locator('.note.is-ok', { hasText: 'Stage 2 gets it only at the next install' }).waitFor();
    await page.fill('#script-body', '#!/bin/bash\necho again\n');
    // Pause the second save's read so Delete cannot race it using the first save's success message.
    const scriptURL = BASE + 'api/scripts/upload.sh';
    const refreshing = page.waitForRequest(r => r.url() === scriptURL && r.method() === 'GET');
    let release;
    const gate = new Promise(resolve => { release = resolve; });
    await page.route(scriptURL, async route => {
      if (route.request().method() === 'GET') await gate;
      await route.continue();
    });
    await page.getByRole('button', { name: 'Save the script' }).click();
    await dialog.getByRole('button', { name: 'Replace the script' }).click();
    await refreshing;
    try {
      same(await page.locator('.note.is-ok').count(), 0, 'the first save message is gone');
      same(await page.getByRole('button', { name: 'Delete', exact: true }).isDisabled(), true, 'no delete during save');
      same(await page.getByRole('button', { name: 'Save the script' }).isDisabled(), true, 'no second save during save');
    } finally {
      release();
    }
    await page.locator('.note.is-ok', { hasText: 'written to scripts/upload.sh' }).waitFor();
    await page.unroute(scriptURL);
    await page.getByRole('button', { name: 'Delete', exact: true }).click();
    await dialog.getByRole('button', { name: 'Delete upload.sh' }).click();
    await page.locator('main h1', { hasText: 'Scripts' }).waitFor();
    await page.locator('#main tbody tr').first().waitFor();
    same(await page.locator('#main tbody tr', { hasText: 'upload.sh' }).count(), 0, 'the deleted script');

    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await page.getByRole('button', { name: 'Delete', exact: true }).click();
    await dialog.getByRole('button', { name: 'Delete 10-hostname.sh' }).click();
    await dialog.getByText('is named by definitions/web/definition.env').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    console.log('ok: scripts');

    // The machine that failed shows its report
    await open('#/machines/' + API1, 'api-01');
    await page.locator('#s-stage0[open] > summary', { hasText: 'Memory OS stayed' }).waitFor();
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'a recovered stays machine does not auto watch');
    await page.locator('.tail', { hasText: 'stage 1 could not boot stage 2' }).waitFor();
    await page.locator('#s-log summary').click();
    await page.locator('#machine pre.lines.raw', { hasText: 'staying in the memory OS' }).waitFor();
    same(await page.locator('.head .btn.bad').innerText(), 'Install', 'install warns on a failed machine');
    console.log('ok: a failed machine');

    // Mocked instance show for disk 2 participation vs attachment (no writes).
    const web1Api = '**/api/instances/' + WEB1;
    const routeWeb1Get = patch => page.route(web1Api, async route => {
      if (route.request().method() !== 'GET') {
        await route.continue();
        return;
      }
      const response = await route.fetch();
      const body = await response.json();
      patch(body);
      await route.fulfill({
        status: response.status(),
        contentType: 'application/json',
        body: JSON.stringify(body),
      });
    });
    const wfDisk2Opts = () => page.locator('#workflow-disk option[value="2"]').count();
    const disk2Settings = () => page.locator('#s-own-2').count();

    await routeWeb1Get(body => {
      body.DISK2_ATTACHED = true;
      body.DISK2_DEFINITION = null;
    });
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#s-workflows').waitFor();
    same(await wfDisk2Opts(), 1, 'disk 2 attached, broken own file: workflow offers disk 2');
    same(await disk2Settings(), 1, 'disk 2 attached, broken own file: disk 2 settings');
    await page.unroute(web1Api);

    await routeWeb1Get(body => {
      body.DISK2_ATTACHED = false;
      body.DISK2_DEFINITION = 'web';
    });
    await page.waitForLoadState('networkidle');
    await page.reload();
    await page.locator('#s-workflows').waitFor();
    same(await wfDisk2Opts(), 0, 'disk 2 detached, definition kept: workflow hides disk 2');
    same(await disk2Settings(), 1, 'disk 2 detached, definition kept: disk 2 settings');
    same(await page.locator('#machine .rail').getByText('2', { exact: true }).count(), 0, 'definition alone does not add a slot');
    await page.unroute(web1Api);
    console.log('ok: disk 2 UI states');

    for (const [patch, expected] of [
      [{ CURRENT_BOOT: 'unknown', STATUS: '', SYNC: '' }, 'Boot unknown'],
      [{ CURRENT_BOOT: 'disk1', STATUS: 'starts', SYNC: 'needs a reboot' }, 'needs a reboot'],
    ]) {
      await open('#/machines/' + WEB2, 'web-02');
      await routeWeb1Get(body => Object.assign(body, patch, { REQUESTED_BOOT: 'disk1', STATE: 3 }));
      await open('#/machines/' + WEB1, 'web-01');
      const boot = page.locator('#machine .boot');
      await page.locator('#machine').getByText(expected, { exact: true }).waitFor();
      same(await boot.getByText(patch.STATUS ? 'Last 1' : 'Next 1').isVisible(), true, expected);
      same(await boot.getByText(patch.STATUS ? /^Next / : /^Last /).count(), 0, expected + ' has one disk label');
      await page.unroute(web1Api);
    }

    // The API decides membership permissions even when a role is still visible.
    const missing = 'instances/' + WEB1 + '/assigned/demo/app/web is missing used/' + WEB1;
    const restricted = {
      HOLD: true, USED: false, ALLOWED_ACTIONS: ['hold', 'repair'], BOOT_TARGETS: [],
      ACTION_LIMIT: missing, ERRORS: [missing], DEFINITION_NAMES: [],
    };
    for (const patch of [restricted, {
      ...restricted, ROLE: '', ROLE_ID: '', MEMBERSHIP: 'unassigned', ERRORS: [],
      ACTION_LIMIT: 'membership "unassigned" requires a verified role assignment',
    }]) {
      await open('#/machines/' + WEB2, 'web-02');
      await routeWeb1Get(body => Object.assign(body, patch));
      await open('#/machines/' + WEB1, 'web-01');
      await page.locator('#machine .note', { hasText: patch.ACTION_LIMIT }).waitFor();
      same((await page.locator('#machine button[data-act]').allInnerTexts()).join(), 'Refresh,Hold,Advice,Watch,Repair', 'recovery and inspection only');
      same(await page.locator('#s-values form, #s-workflows select').count(), 0, 'no settings or workflow choices');
      await page.getByRole('button', { name: 'Hold', exact: true }).click();
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await page.unroute(web1Api);
    }

    // web-02 names api on its only disk but still inherits the web template.
    await page.route('**/api/instances', async route => {
      const response = await route.fetch();
      const rows = await response.json();
      Object.assign(rows.find(m => m.INSTANCE_ID === WEB1), restricted);
      Object.assign(rows.find(m => m.INSTANCE_ID === WEB2), {
        DISK1_DEFINITION: 'api', DEFINITION_NAMES: ['api', 'web'], DISK1: 'config0/ec2-boot-image-rocky:abcdef123-10-stage2',
      });
      rows.find(m => m.INSTANCE_ID === API1).DISK1 = 'ubuntu.example:5000/custom:24.04';
      rows.find(m => m.INSTANCE_ID === API2).DISK1 = 'config0/ec2-boot-image-ubuntu:123456789-stage2';
      Object.assign(rows.find(m => m.INSTANCE_ID === DB1), { ROLE: '', ROLE_ID: '', MEMBERSHIP: 'unassigned/demo', USED: false, DEFINITION_NAMES: [] });
      await route.fulfill({ response, json: rows });
    });
    await open('#/machines', 'Machines');
    same(await page.locator('#rows tr', { hasText: 'api-01' }).locator('.image-os').count(), 0, 'custom image ignores registry and definition names');
    same(await page.locator('#rows tr', { hasText: 'api-02' }).locator('.image-os').textContent(), 'Ubuntu', 'a commit is not an OS version');
    await page.locator('#rows tr', { hasText: 'web-01' }).locator('.rail button').nth(1).click();
    await dialog.getByText('Close').waitFor();
    same(await dialog.locator('select').count(), 0, 'no definition editing without set permission');
    await dialog.getByText('Close').click();
    await page.selectOption('#def', 'web');
    const inherited = page.locator('#rows tr', { hasText: 'web-02' });
    same(await inherited.count(), 1, 'filter includes the inherited template');
    await inherited.locator('[data-l="Disks"]', { hasText: 'api' }).waitFor();
    same(await inherited.locator('.image-os').textContent(), 'Rocky Linux 10', 'the reported image pins a commit and a version');
    await mapView.click();
    const references = map.locator('.map-machine', { hasText: 'web-02' }).locator('.paths a');
    same((await references.allTextContents()).join(), 'definitions/api/,definitions/web/', 'both definition references on the map');
    await page.selectOption('#def', '');
    const pool = map.locator('.branch.logical', { hasText: 'unassigned/demo' });
    await pool.locator('summary').click();
    await pool.getByText(`instances/${DB1}/unassigned/demo`, { exact: true }).waitFor();
    same(await pool.getByText(/used\/|teams\//).count(), 0, 'pool membership implies no claim or role prefix');
    await open('#/definitions/web', 'web');
    await page.locator('#s-machines tr', { hasText: 'web-02' }).waitFor();
    await page.unroute('**/api/instances');
    console.log('ok: membership permissions and inherited definitions');
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
    await page.screenshot({ path: '/shots/failure.png', fullPage: true }).catch(() => {});
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('all steps passed, and the log of the browser has no error');
})();
