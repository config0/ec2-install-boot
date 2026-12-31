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
  // A reload aborts the check of the installation that still runs.
  page.on('requestfailed', r => (r.failure()?.errorText === 'net::ERR_ABORTED' && r.url().endsWith('/verify')) || problems.push(`${name}: request failed: ${r.url()} ${r.failure()?.errorText}`));
}

function same(got, want, what) {
  if (got !== want) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}

async function instanceApi(id) {
  const r = await fetch(BASE + 'api/instances/' + encodeURIComponent(id));
  if (!r.ok) throw new Error(`instance ${id}: ${r.status}`);
  return r.json();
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
      if (writes === 1) return route.fulfill({ status: 409, json: { error: 'write refused' } });
      if (writes === 2) return route.fulfill({ status: 200, body: '{' });
      if (writes === 3) return route.fulfill({ status: 502, json: { error: 'the change is already written, but the fleet could not be read back', output: 'file saved' } });
      return route.fulfill({ json: { output: 'file saved' } });
    });
    for (const message of ['write refused','Save outcome unknown', 'fleet could not be read back', 'Saved, but']) {
      await save.click();
      if (path === 'definitions/web') await dialog.getByText('Confirm shared change').click();
      const notice = page.locator('main .note', { hasText: message });
      await notice.waitFor({ timeout: 5000 });
      if (message === 'fleet could not be read back') {
        same(await notice.getByText('file saved').count(), 1, button + ' keeps the write result');
        if (!await notice.getByRole('button', { name: 'Load it again' }).isVisible()) problems.push(button + ' offers no reload after a failed fleet check');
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
    await page.route(list, route => {
      reads++;
      return route.fulfill({ json: rows });
    });
    await page.route(detail, route => route.fulfill({ json: rows[0] }));
    const nav = page.locator('#nav');
    const item = name => nav.getByRole('link', { name, exact: true });
    const machines = nav.locator('[data-page="machines"]');
    const pair = 'keeper-01,keeper-02';
    const check = async (name, names) => {
      await page.locator('#crumbs li:last-child').getByText(name, { exact: true }).waitFor();
      same((await page.locator('#rows .name').allInnerTexts()).join(), names, name + ' machines in name order');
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
      same(await page.locator('#count').innerText(), '2 machines', 'the count is local to the role');
      same((await page.locator('#def option').allTextContents()).join(), 'All definitions,keeper', 'only role definitions');
      await page.mouse.move(0, 0);
      await shot('teams');
      same(await page.locator('#rows button').count(), 0, 'the disks in the list can only be read');
      await page.locator('#theme').click();
      await shot('teams-light');
      await page.locator('#theme').click();
      await page.goBack();
      await check('clickhouse', 'extra,' + pair + ',server');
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
      await page.locator('#rows [data-l="Status"]').click();
      await page.locator('#machine h1', { hasText: 'keeper-01' }).waitFor();
      same(await item('keeper').getAttribute('aria-current'), 'page', 'detail keeps the selected role');
      await page.locator('#crumbs').getByRole('link', { name: 'keeper' }).click();
      await check('keeper', 'keeper-01');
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
      await page.locator('#rows [data-l="Instance ID"]').first().click();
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

      // A script preview from a previous page must never open on a machine. Its actions wait until the upload has its answer.
      await open('#/new-script', 'Upload a script');
      await page.fill('#sn', '10-hostname.sh');
      let preview;
      const uploading = new Promise(resolve => { preview = resolve; });
      await page.route('**/api/scripts/10-hostname.sh', preview, { times: 1 });
      await page.getByRole('button', { name: 'Upload the script' }).click();
      const upload = await uploading;
      await machines.click();
      await page.locator('#rows .name', { hasText: 'keeper-01' }).click();
      await page.locator('#machine-install:disabled').waitFor();
      await upload.fulfill({ status: 409, json: { error: 'different script', need_yes: true } });
      await page.locator('#machine-install:enabled').waitFor();
      same(await dialog.isVisible(), false, 'late script preview discarded');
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
      const onMap = await page.locator('.s3-map').count() === 1;
      const visible = async (name, text) => same(await boot(name).getByText(text, { exact: true }).isVisible(), true, name + ' shows ' + text);
      for (const name of ['api-01', 'api-03', 'web-03', 'web-04']) await visible(name, 'Last 0 · Memory OS');
      for (const name of ['db-01', 'web-01', 'web-02']) {
        await visible(name, name === 'web-02' ? 'Last 2' : 'Last 1');
        same(await row(name).locator('.pill').innerText(),
          !onMap ? 'Online' : name === 'web-02' ? 'Stage 1 tried OS 2' : 'Stage 1 tried OS 1', 'stage 1 attempts');
        same(await boot(name).getByText(/^Next /).count(), 0, name + ' shows a single matched disk');
      }
      same(await boot('db-01').getByText('2', { exact: true }).count(), 0, 'single disk has no second slot');
      await visible('web-01', '2');
      await visible('web-02', '1');
      await visible('web-05', 'Last 1');
      await visible('web-05', 'Next 2');
      await visible('web-05', 'needs a reboot');
      same(await row('web-05').locator('.pill').innerText(), onMap ? 'Queued' : 'Online', 'requested OS 2 is not running');
      await visible('api-02', 'Last 1');
      same(await boot('api-02').getByText(/^Now /).count(), 0, 'stopped machine has no active disk');
      await visible('api-04', 'Last 0 · Memory OS');
      await visible('api-04', 'Next 1');
      same(await row('api-04').locator('.pill').innerText(), onMap ? 'Boot unconfirmed' : 'Online', 'old memory report during handoff');
      if (!onMap) {
        const pending = async name => (await row(name).locator('[data-l=Pending]').textContent());
        same(await pending('api-04'), 'In progress', 'the handoff is in progress');
        same(await pending('web-05'), 'Boot disk 2', 'a boot that waits');
        same(await pending('web-01'), 'none', 'nothing waits');
        same(await pending('api-03'), 'In progress', 'the memory OS works');
        same(await pending('web-03'), 'HoldInstall disk 1', 'hold and install in words');
        same(await page.locator('#rows').getByText(/stage|tried|unconfirmed/i).count(), 0, 'the list has no words of the boot stages');
      }
      await visible('web-03', 'Hold blocks install');
      same(await boot('web-03').getByText(/After install|Next /).count(), 0, 'hold overrides nextboot');
      same(await row('web-04').getByText(onMap ? 'disk1/install' : 'Install disk 1', { exact: true }).isVisible(), true, 'install targets disk 1');
      same(await row('web-04').locator('.pill').innerText(), onMap ? 'Install pending' : 'Online', 'the install disk differs from nextboot');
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
      await shot('phases-list');
      await page.locator('#theme').click();
      await checkBoot();
      same(await row('db-01').locator('.rail > span').count(), 2, 'memory and one OS disk');
      same(await row('web-02').locator('.rail > span').count(), 3, 'memory and two OS disks');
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
    const reopen = async patch => {
      await open('#/check', 'Bucket check');
      await snapshot(patch);
      await open('#/machines/' + API1, 'api-01');
    };
    const attention = page.locator('#s-attention');
    const running = page.locator('#s-running');
    const writes = [];
    const record = req => { if (req.method() !== 'GET') writes.push(req.url()); };
    page.on('request', record);
    // The page says that the machine needs attention. It shows no reason, command, log, script or file of S3.
    await snapshot({ STATUS_LOG: ['disk 0 mounted', failure], DISK1_STAGE0_SCRIPTS: '10-prepare.sh' });
    await open('#/machines', 'Machines');
    await page.locator('#rows tr', { hasText: 'api-01' }).locator('[data-l=Status]').click();
    const plain = async what => {
      await attention.waitFor();
      same((await attention.innerText()).trim(), 'Needs attention', what);
    };
    await plain('a failed boot');
    same((await running.innerText()).replace(/\s+/g, ' ').trim(), 'Running Memory OS Disk 0', 'the memory OS runs without a hold');
    same((await page.locator('#s-next').innerText()).replace(/\s+/g, ' ').trim(), 'Next boot Disk 1 · Blue', 'the disk that S3 requests');
    const text = await page.locator('#machine').evaluate(el => el.textContent);
    for (const raw of [failure, 'instance show', '10-prepare.sh', 'instances/', 'Stage 0', 'Stage 1', 'Stage 2']) same(text.includes(raw), false, 'the page leaves out ' + raw);
    await shot('machine-failure');
    // A machine that the list marks is marked on its page too, also when Go gives no error and no progress.
    await reopen({ PROGRESS: '', PROGRESS_GOAL: '', PROGRESS_REASON: '' });
    await plain('the memory OS stayed without a hold');
    // Right after a boot from the memory OS the last report still says that it stayed. That is no failure.
    await reopen({ STATUS: 'stays', CURRENT_BOOT: 'disk0', REQUESTED_BOOT: 'disk1', HOLD: false, ACTIVE: 'unknown',
      PROGRESS: 'pending', PROGRESS_GOAL: 'disk1', PROGRESS_REASON: 'the request is in S3, and the machine has not reported since' });
    await page.locator('#s-progress').waitFor();
    same(await attention.count(), 0, 'a boot in progress needs no attention');
    await reopen({ ERRORS: ['Missing image pair'], WARNINGS: ['Check kernel options'], ACTION_LIMIT: 'Missing image pair' });
    await plain('an error and a warning');
    same(await page.locator('#machine').getByText(/Missing image pair|Check kernel options/).count(), 0, 'the machine page shows no raw error');
    await reopen({ STATUS: '', STATUS_SINCE: '', CURRENT_BOOT: 'unknown', SYNC: '', DISK1: 'unknown', PROGRESS: '',
      ACTIVE: 'unknown', ACTIVE_UNKNOWN: 'the machine has not reported a boot' });
    await running.getByText('The machine has not reported a boot.').waitFor();
    // A report of stage 1 and a fresh ping are no proof. Only ACTIVE of Go names the OS that runs.
    await reopen({ STATUS: 'starts', CURRENT_BOOT: 'disk1', SYNC: 'in sync', SSM: 'Online', SSM_LAST_PING: new Date().toISOString(),
      PROGRESS: '', ACTIVE: 'unknown', ACTIVE_UNKNOWN: 'SSM has not heard from the machine since its last report' });
    await running.getByText('Unknown', { exact: true }).waitFor();
    same((await running.innerText()).includes('Ubuntu'), false, 'a boot attempt names no running OS');
    await reopen({ EC2_STATE: 'stopped', PROGRESS: '', ACTIVE: 'unknown', ACTIVE_UNKNOWN: 'EC2 says the machine is stopped' });
    await running.getByText('Not running', { exact: true }).waitFor();
    same(writes.length, 0, 'inspection makes no changes');
    page.off('request', record);
    console.log('ok: what runs, what needs attention and why');
  }

  // The list names what is installed as Details does. It never shows the configured definition in its place.
  async function fleetInstalled() {
    const fleet = await (await fetch(BASE + 'api/instances')).json();
    await open('#/machines', 'Machines');
    await page.locator('#rows .name').nth(6).waitFor();
    const slots = {};
    for (const m of fleet) {
      slots[m.INSTANCE_ID] = await page.locator('#rows tr', { hasText: m.INSTANCE_ID }).locator('.disk-os').allInnerTexts();
    }
    for (const m of fleet) {
      await open('#/machines/' + m.INSTANCE_ID, m.NAME);
      await page.locator('#s-details > summary').click();
      const details = (await page.locator('#s-disks .os').allInnerTexts()).slice(1).map(os => (os === 'Nothing installed' ? 'Empty' : os));
      same(slots[m.INSTANCE_ID].join(), details.join(), m.NAME + ' has the same OS in the list and in Details');
    }

    const base = fleet.find(m => m.INSTANCE_ID === WEB1);
    const long = 'example-clickhouse-keeper-0';
    const disks = (n, patch) => ({ ...base, INSTANCE_ID: 'i-0a6d239f58cb7410' + n, NAME: long + n, DISK1_DEFINITION: 'default', DISK2_DEFINITION: 'default', ...patch });
    const custom = 'registry.example:5000/team/keeper-os:2026.12-build.7-stage2';
    await page.route('**/api/instances', route => route.fulfill({ json: [
      disks(1, { DISK1: '', DISK2: '' }), disks(2, { DISK1: 'unknown' }), disks(3, { STATUS: '', CURRENT_BOOT: 'unknown', DISK1: 'unknown', DISK2: 'unknown' }),
      disks(4, { DISK1_INSTALL: true }), disks(5, { DISK1: custom + '@sha256:' + 'a'.repeat(64) }), disks(6, { NAME: 'x'.repeat(120) + '-06' }),
    ] }));
    try {
      await open('#/check', 'Bucket check');
      await open('#/machines', 'Machines');
      const row = n => page.locator('#rows tr', { hasText: 'i-0a6d239f58cb7410' + n });
      await row(6).waitFor();
      for (const [n, want] of [[1, 'Empty,Empty'], [2, 'Unknown,Rocky Linux 10'], [3, 'Unknown,Unknown'], [4, 'Unknown,Rocky Linux 10'], [5, 'keeper-os:2026.12-build.7-stage2,Rocky Linux 10']]) {
        same((await row(n).locator('.disk-os').allInnerTexts()).join(), want, 'installed on machine ' + n);
      }
      same(await page.locator('#rows .rail').getByText('default').count(), 0, 'no definition in place of an OS');
      const overflow = () => page.locator('#fleet, #fleet tr, #rows td, #rows .name, #rows .rail, .map-machine, .map-machine .rail, .map-machine .name').evaluateAll(all => all.filter(e => e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== 'inline').map(e => e.innerText));
      for (const width of [1920, 1440, 1280, 1101, 861, 360]) {
        await page.setViewportSize({ width, height: 900 });
        same(await page.evaluate(() => document.documentElement.scrollWidth), width, 'long names fit ' + width);
        same((await overflow()).join(), '', 'nothing is cut off at ' + width);
        const names = page.locator('#rows .name');
        same((await names.allInnerTexts())[1], long + 2, 'the whole name at ' + width);
        same(await names.nth(1).evaluate(e => getComputedStyle(e).textOverflow), 'clip', 'no ellipsis');
        if (width > 860) {
          const edges = await page.locator('#fleet tr').evaluateAll(all => all.map(tr => [...tr.children].slice(0, 5).map(c => Math.round(c.getBoundingClientRect().left)).join()));
          same(new Set(edges).size, 1, 'the columns line up at ' + width);
        }
        await shot('fleet-long-' + width);
      }
      // Without the one extreme name the usual long names have one line on a laptop and wider.
      await page.fill('#q', long);
      for (const width of [1920, 1440, 1280]) {
        await page.setViewportSize({ width, height: 900 });
        const lines = await page.locator('#rows .name').evaluateAll(all => all.map(e => Math.round(e.getBoundingClientRect().height / parseFloat(getComputedStyle(e).lineHeight))));
        same(lines.join(), '1,1,1,1,1', 'one line at ' + width);
        await shot('fleet-names-' + width);
      }
      await page.fill('#q', '');
      await page.getByRole('button', { name: 'S3 map', exact: true }).click();
      for (const width of [1280, 360]) {
        await page.setViewportSize({ width, height: 900 });
        same(await page.evaluate(() => document.documentElement.scrollWidth), width, 'the map fits ' + width);
        same((await overflow()).join(), '', 'the map cuts nothing off at ' + width);
        await shot('fleet-map-' + width);
      }
    } finally {
      await page.unroute('**/api/instances');
      await page.setViewportSize({ width: 1400, height: 900 });
    }
    await open('#/check', 'Bucket check');
    console.log('ok: whole names and what is installed');
  }

  async function fleetExpiry() {
    const tab = await browser.newPage();
    watch(tab, 'fleet expiry');
    const now = Date.now();
    const m = await instanceApi(WEB1);
    await tab.clock.install({ time: new Date(now - 60000) });
    await tab.clock.pauseAt(new Date(now));
    await tab.route('**/api/instances', route => route.fulfill({ json: [
      { ...m, SSM: 'Online', SSM_LAST_PING: new Date(now - 599000).toISOString() },
    ] }));
    await tab.goto(BASE + '#/machines?q=online');
    await tab.locator('#rows .online').waitFor();
    await tab.clock.fastForward(2000);
    same(await tab.locator('#rows .name').count(), 0, 'online search drops an expired ping');
    await tab.fill('#q', '');
    await tab.locator('#rows').getByText('SSM stale').waitFor();
    await tab.close();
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
    let finished = false;
    await tab.route('**/api/instances/' + WEB1, route => {
      reads++;
      if (finished) return route.fulfill({ json: m });
      return route.fulfill({ json: { ...m, PROGRESS: 'pending', PROGRESS_GOAL: 'disk2', PROGRESS_REASON: 'the memory OS installs',STATUS: 'runs', CURRENT_BOOT: 'disk0', REQUESTED_BOOT: 'disk0',
        SSM: 'Online', SSM_LAST_PING: ago(599), STATUS_SINCE: ago(10), DISK1_INSTALL: reads === 1, DISK2_INSTALL: true,
        ACTIVE: 'unknown', ACTIVE_UNKNOWN: 'the memory OS is still working', DISK2_REQUESTED_STAGE2: 'docker.io/config0/ec2-boot-image-ubuntu:26.04-stage2',
        DISK1_INSTALL_SINCE: ago(150), DISK2_INSTALL_SINCE: ago(150), NEXTBOOT: 'disk2' } });
    });
    await tab.goto(BASE + '#/machines/' + WEB1);
    const wipes = tab.locator('[id^=s-install-]');
    await wipes.nth(1).waitFor();
    same(await wipes.locator('time').count(), 2, 'each pending wipe has a request age');
    same(await tab.locator('#s-install-2 strong').innerText(), 'Erase disk 2, install Ubuntu 26.04', 'the target and the new OS');
    same(await tab.locator('#s-next dd').innerText(), 'Disk 2 · Green', 'S3 requests disk 0 during an install, and the goal is disk 2');
    await tab.locator('#s-progress', { hasText: 'The memory OS installs.' }).waitFor();
    same(await tab.locator('#s-installation').count(), 0, 'nothing is verified during an install');
    await tab.screenshot({ path: '/shots/machine-install.png' });
    await tab.clock.fastForward(2000);
    same(await tab.locator('#read-age').innerText(), '2s ago', 'snapshot ages between reads');
    same(reads, 1, 'age changes do not fetch the machine');
    const details = tab.locator('#s-details > summary');
    await details.press('Enter');
    const reading = () => details.evaluate(el => [el === document.activeElement, el.parentElement.open, scrollY].join());
    const before = await reading();
    same(before.startsWith('true,true'), true, 'the keyboard opens Details');
    await tab.clock.fastForward(1000);
    await tab.locator('#s-install-1').waitFor({ state: 'detached' });
    same(await reading(), before, 'a read keeps the focus, the open Details and the scroll position');
    same(await wipes.locator('time').count(), 1, 'only disk 2 remains pending');
    // The link in Details keeps the focus too.
    const definition = tab.locator('#disk-1-definition');
    await definition.focus();
    const again = reads;
    await tab.clock.fastForward(3000);
    await tab.waitForFunction(() => document.querySelector('#read-age').textContent === '0s ago');
    same(reads, again + 1, 'the page read the machine again');
    same(await definition.evaluate(el => el === document.activeElement), true, 'a read keeps the focus on a link');

    // A preview from before a failed read has expired, also after the next read works.
    finished = true;
    await tab.clock.fastForward(3000);
    await tab.locator('#machine-boot:enabled').waitFor();
    let releasePreview;
    const gate = new Promise(resolve => { releasePreview = resolve; });
    const bootPath = '**/api/machines/' + WEB1 + '/boot';
    await tab.route(bootPath, async route => {
      await gate;
      await route.fulfill({ status: 409, json: { error: 'Confirm the boot', need_yes: true, confirmation: 'old',
        preview: { instance_id: WEB1, disk: 0 } } });
    });
    await tab.locator('#machine-boot').click();
    await tab.locator('#dlg input[name=disk][value="0"]').check();
    const preview = tab.waitForRequest(bootPath);
    await tab.locator('#dlg button[value=ok]').click();
    await preview;
    await tab.route('**/api/instances/' + WEB1, route => route.fulfill({ status: 502, json: { error: 'Read failed' } }), { times: 1 });
    await tab.clock.fastForward(30000);
    await tab.locator('.note', { hasText: 'This page is old' }).waitFor();
    await tab.clock.fastForward(3000);
    await tab.locator('.note', { hasText: 'This page is old' }).waitFor({ state: 'detached' });
    releasePreview();
    await tab.locator('#dlg[open], #machine-boot:enabled').first().waitFor();
    same(await tab.locator('#dlg').isVisible(), false, 'an expired preview cannot be confirmed');
    await tab.waitForLoadState('networkidle');
    await tab.close();
    console.log('ok: install progress, local clock and an expired preview');
  }

  try {
    await fleetExpiry();
    await fleetInstalled();
    await reportEvidence();
    await followInstall();
    await open('#/definitions/web', 'web');
    await saveOutcomes('definitions/web', 'definitions/web', '#f-KERNEL_OPTIONS', 'Save the definition');
    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await saveOutcomes('scripts/10-hostname.sh', 'scripts/10-hostname.sh', '#script-body', 'Save the script');
    await teamFleet();
    await phaseFleet();

    // Machines
    await open('#/machines', 'Machines');
    await page.locator('#rows tr').nth(6).waitFor();
    same(await page.locator('#rows tr').count(), 7, 'machines');
    await page.locator('#rows tr', { hasText: 'api-02' }).getByText('Stopped', { exact: true }).waitFor();
    const web01 = page.locator('#rows tr', { hasText: 'web-01' });
    same(await web01.locator('[data-l="Machine"]').innerText(), 'web-01', 'the name stands alone, without a role or a path');
    same(await web01.locator('[data-l="Instance ID"]').innerText(), WEB1, 'the full ID has its own column');
    same(/^Online\s+SSM \d+[sm] ago$/.test(await web01.locator('[data-l="Status"]').innerText()), true, 'online with the age of the SSM evidence');
    const names = async () => (await page.locator('#rows .name').allInnerTexts()).join();
    same(await names(), 'api-01,api-02,db-01,web-01,web-02,web-03,web-04', 'name order, whatever the state');
    const problem = page.locator('#rows tr', { hasText: 'api-01' });
    same((await problem.locator('.pill').allInnerTexts()).join(), 'Online,Needs attention', 'a problem in plain words');
    same(await page.locator('#rows .problem').count(), 0, 'the list has no troubleshooting text');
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
    // The narrowest list with columns, and the width where the menu comes next to it.
    for (const width of [861, 1101]) {
      await page.setViewportSize({ width, height: 844 });
      same(await page.evaluate(() => document.documentElement.scrollWidth), width, 'machines fit ' + width);
      const cut = await page.locator('#fleet, #fleet tr, #rows td').evaluateAll(all => all.filter(e => e.scrollWidth > e.clientWidth).map(e => e.innerText));
      same(cut.join(), '', 'no cell is cut off at ' + width);
    }
    await shot('machines-1101');
    await page.setViewportSize({ width: 390, height: 844 });
    const disk = page.locator('#rows tr', { hasText: 'api-01' }).locator('.rail > span').nth(1);
    const imageRef = 'docker.io/config0/ec2-boot-image-ubuntu:26.04-stage2';
    same((await disk.getAttribute('title')).includes(imageRef), true, 'hover shows the image');
    await page.locator('#menu').click();
    await page.locator('#side').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('#side').waitFor({ state: 'hidden' });
    await page.setViewportSize({ width: 1400, height: 900 });
    await page.fill('#q', 'missing');
    await page.locator('#rows .none').waitFor();
    await page.fill('#q', 'web');
    same(await page.locator('#rows tr').count(), 4, 'find');
    await page.fill('#q', '');
    await page.selectOption('#def', 'api');
    same(await page.locator('#rows tr').count(), 2, 'filter by definition');
    await page.selectOption('#def', '');
    await page.fill('#q', 'needs attention');
    same(await names(), 'api-01', 'find by the words in the list');
    await page.fill('#q', '');
    await page.check('#pending');
    same(await page.locator('#rows tr').count(), 3, 'only with a pending request');
    same(await names(), 'api-01,web-03,web-04', 'pending request machines');
    await page.uncheck('#pending');
    same(await page.locator('#fleet input, .tools [data-act]').count(), 0, 'no machine selection or group actions');

    // An old link that names a state shows every machine of its scope.
    await open('#/machines?scope=teams/demo/app/web&state=needs', 'Machines');
    await page.locator('#crumbs li:last-child').getByText('web', { exact: true }).waitFor();
    same(await names(), 'web-01,web-02,web-03,web-04', 'a state in the URL hides no machine');
    same(await page.locator('#count').innerText(), '4 machines', 'nothing is filtered');

    // Equal names are in the order of the instance ID. A stopped machine keeps its state next to the mark.
    await page.route('**/api/instances', async route => {
      const response = await route.fetch();
      const rows = (await response.json()).sort((a, b) => b.INSTANCE_ID.localeCompare(a.INSTANCE_ID));
      rows.find(m => m.INSTANCE_ID === WEB2).NAME = 'web-01';
      rows.find(m => m.INSTANCE_ID === API2).ERRORS = ['Missing image pair'];
      rows.find(m => m.INSTANCE_ID === DB1).WARNINGS = ['Check the image pair'];
      await route.fulfill({ response, json: rows });
    });
    await open('#/check', 'Bucket check');
    await open('#/machines', 'Machines');
    await page.locator('#rows .name').nth(6).waitFor();
    same(await names(), 'api-01,api-02,db-01,web-01,web-01,web-03,web-04', 'name order does not depend on the API');
    same((await page.locator('#rows [data-l="Instance ID"]').allInnerTexts()).slice(3, 5).join(), [WEB1, WEB2].join(), 'equal names by instance ID');
    const pills = async name => (await page.locator('#rows tr', { hasText: name }).locator('.pill').allInnerTexts()).join();
    same(await pills('api-02'), 'Stopped,Needs attention', 'a stopped machine with an error');
    same(await pills('db-01'), 'Online,Needs attention', 'a machine with a warning');
    same(await page.getByText('Missing image pair').count(), 0, 'the list does not explain the error');
    await page.getByRole('button', { name: 'S3 map', exact: true }).click();
    await page.locator('.map-machine', { hasText: 'api-02' }).getByText('Missing image pair').waitFor();
    await page.unroute('**/api/instances');

    // Only a running machine that Go calls Online is online. A machine without a name does not repeat its ID.
    const states = [['running', 'Stale', 'SSM stale'], ['running', 'ConnectionLost', 'SSM connection lost'], ['running', 'not registered', 'SSM not registered'],
      ['running', 'Unknown', 'SSM unknown'], ['running', null, 'SSM unknown'], ['stopped', 'Online', 'Stopped'], ['gone', 'Online', 'Gone']];
    await page.route('**/api/instances', async route => {
      const response = await route.fetch();
      const rows = await response.json();
      rows.forEach((m, i) => Object.assign(m, { NAME: i ? 'm-' + i : '', EC2_STATE: states[i][0], SSM: states[i][1], TEST: i }));
      await route.fulfill({ response, json: rows });
    });
    await open('#/check', 'Bucket check');
    await open('#/machines', 'Machines');
    await page.locator('#rows .name', { hasText: 'm-6' }).waitFor();
    same(await page.locator('#rows').getByText('Online').count(), 0, 'no other state is online');
    for (const [i, [, , want]] of states.entries()) {
      const row = page.locator('#rows tr', { hasText: i ? 'm-' + i : 'Unnamed' });
      same(await row.locator('.pill').first().innerText(), want, 'state of row ' + i);
    }
    const unnamed = page.locator('#rows tr', { hasText: 'Unnamed' });
    const unnamedID = await unnamed.locator('[data-l="Instance ID"]').innerText();
    same((await unnamed.innerText()).split(unnamedID).length, 2, 'the ID is there once');
    same(await unnamed.locator('.name').getAttribute('aria-label'), 'Unnamed, ' + unnamedID, 'the link still says which machine');
    await page.unroute('**/api/instances');
    await open('#/check', 'Bucket check');
    await open('#/machines', 'Machines');
    await page.locator('#rows .name', { hasText: 'web-02' }).waitFor();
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
    await map.locator('.map-machine', { hasText: 'api-01' }).getByText('Hold is not set.', { exact: false }).waitFor();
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
    same((await map.locator('.name').allInnerTexts()).join(), 'web-03,web-04', 'both filters on the map');
    await page.fill('#q', 'missing');
    await page.getByText('No machine matches.').waitFor();
    await page.fill('#q', 'teams/demo/app/web/');
    await listView.click();
    same(await names(), 'web-03,web-04', 'filters kept across views');
    await page.uncheck('#pending');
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

    // Check reads the whole bucket. Its page is there at once, and nothing of the page before stays while the answer is held.
    const checkPath = '**/api/check';
    const finds = page.locator('.finds li');
    const nav = name => page.locator(`#nav [data-page=${name}]`);
    const held = [];
    const holdCheck = async button => {
      const asked = page.waitForRequest(checkPath);
      await button.click();
      await asked;
      await page.locator('#main [role=status]').getByText('Checking…', { exact: true }).waitFor({ timeout: 5000 });
      same(await page.locator('#main').locator('button, input, a, .finds').count(), 0, 'nothing old can be used during a check');
      same(await page.locator('#main h1').innerText(), 'Bucket check', 'the heading during a check');
      same(await page.locator('#crumbs').innerText(), 'Check', 'the breadcrumb during a check');
      same(await page.title(), 'Check - ec2-install-boot', 'the title during a check');
    };
    const answerCheck = async () => {
      const answered = page.waitForResponse(checkPath);
      await held.at(-1).continue();
      await (await answered).finished();
    };
    await open('#/definitions/web', 'web');
    await page.route(checkPath, route => { held.push(route); });
    await holdCheck(nav('check'));
    await nav('definitions').click();
    await page.locator('.card').first().waitFor();
    await answerCheck();
    await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 100)));
    same(await page.locator('#main h1').innerText(), 'Definitions', 'a late check does not replace a later page');
    same(await page.title(), 'Definitions - ec2-install-boot', 'a late check does not change a later title');
    await holdCheck(nav('check'));
    await answerCheck();
    await finds.first().waitFor();
    same(await finds.count(), 1, 'findings');
    await shot('check');
    await holdCheck(page.getByRole('button', { name: 'Check again' }));
    await answerCheck();
    await finds.first().waitFor();
    same(held.length, 3, 'one read for each check');
    await page.unroute(checkPath);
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
    await page.locator('#s-installation').getByText('Verified', { exact: true }).waitFor();
    same(await page.locator('#s-disks').isVisible(), false, 'Details starts closed');
    await shot('machine');
    await page.locator('#theme').click();
    await shot('machine-light');
    await page.locator('#s-details > summary').click();
    await shot('machine-details-light');
    await page.locator('#theme').click();
    // Admins read the log and the settings from the utility. The page does not repeat them.
    const admin = await instanceApi(WEB1);
    same(admin.STATUS_LOG.join('\n').includes('install is done'), true, 'the API has the boot log');
    same(admin.DISK1_STAGE2_IMAGE.endsWith('rocky:9-stage2'), true, 'the API has the settings of the disk');

    // An answer that comes after the operator has gone to another page draws nothing there
    const bootPath = '**/api/machines/' + WEB2 + '/boot';
    let answer;
    const asked = new Promise(resolve => { answer = resolve; });
    await open('#/machines/' + WEB2, 'web-02');
    await page.route(bootPath, answer, { times: 1 });
    await page.locator('#machine-boot').click();
    await dialog.locator('input[name=disk][value="0"]').check();
    await dialog.getByRole('button', { name: 'Continue' }).click();
    const late = await asked;
    await open('#/machines/' + DB1, 'db-01');
    await late.fulfill({ status: 409, json: { error: 'Confirm the boot', need_yes: true, confirmation: 'late',
      preview: { instance_id: WEB2, disk: 0 } } });
    await page.locator('#machine-boot:enabled').waitFor();
    same(await dialog.isVisible(), false, 'a late preview of another machine is not shown');

    // A stopped machine: Go says whether an action is possible, and the page shows the reason
    await open('#/machines/' + API2, 'api-02');
    await page.locator('#machine-boot').click();
    await dialog.locator('input[name=disk]').first().waitFor();
    same(await dialog.locator('input[name=disk]:enabled').count(), 0, 'nothing to boot on a stopped machine');
    await dialog.getByText('stopped', { exact: false }).first().waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    console.log('ok: late answers and a stopped machine');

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
    await open('#/machines?scope=teams/demo/app/web', 'Machines');
    await page.getByRole('button', { name: 'Change the default definition' }).click();
    await dialog.getByLabel('Shared definition').selectOption('staging');
    await dialog.getByRole('button', { name: 'Review the change' }).click();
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
    await page.locator('#s-attention.is-bad').waitFor();
    same((await instanceApi(API1)).STATUS_LOG.join('\n').includes('stage 1 could not boot stage 2'), true, 'the API has the reason');
    same(await page.locator('.actions .btn.bad').innerText(), 'Install', 'install warns on a failed machine');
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
    for (const [patch, detached] of [
      [{ DISK2_ATTACHED: true, DISK2_DEFINITION: null }, 0], [{ DISK2_ATTACHED: false, DISK2_DEFINITION: 'web' }, 1],
    ]) {
      await open('#/machines/' + WEB2, 'web-02');
      await routeWeb1Get(body => Object.assign(body, patch));
      await open('#/machines/' + WEB1, 'web-01');
      await page.locator('#s-details > summary').click();
      await page.locator('#disk-2').waitFor();
      same(await page.locator('#disk-2').getByText('Not attached').count(), detached, 'disk 2 with ' + JSON.stringify(patch));
      await page.unroute(web1Api);
    }
    // Without evidence no disk has the arrow, and the page says why.
    await open('#/machines/' + WEB2, 'web-02');
    await routeWeb1Get(body => Object.assign(body, { ACTIVE: 'unknown', ACTIVE_UNKNOWN: 'the last SSM ping is old' }));
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#s-running').getByText('The last SSM ping is old.').waitFor();
    same(await page.locator('#s-disks .current > *').count(), 0, 'no disk is current without evidence');
    await page.unroute(web1Api);
    console.log('ok: disk 2 and an unknown OS');

    // The API decides what the membership allows even when a role is still visible.
    const missing = 'instances/' + WEB1 + '/assigned/demo/app/web is missing used/' + WEB1;
    const restricted = { HOLD: true, USED: false, ACTION_LIMIT: missing, ERRORS: [missing], DEFINITION_NAMES: [] };
    await open('#/machines/' + WEB2, 'web-02');
    await routeWeb1Get(body => Object.assign(body, restricted, { ERRORS: [], INSTALL_CHOICES: [{ disk: 1, refusal: missing }] }));
    await open('#/machines/' + WEB1, 'web-01');
    same(await page.locator('#machine').getByText(missing).count(), 0, 'only the dialog has the refusal');
    await page.locator('#machine-install').click();
    await dialog.getByText(missing).waitFor();
    same(await dialog.locator('input[name=disk]:enabled').count(), 0, 'no install without a verified role');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await page.unroute(web1Api);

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
    await page.selectOption('#def', 'web');
    const inherited = page.locator('#rows tr', { hasText: 'web-02' });
    same(await inherited.count(), 1, 'filter includes the inherited template');
    same((await inherited.locator('[data-l="Disks"]').innerText()).includes('api'), false, 'the definition is not what is installed');
    same((await inherited.locator('.rail > span').nth(1).getAttribute('title')).includes('Configured definition: api'), true, 'the title names the definition');
    same(await page.locator('#rows tr', { hasText: 'api-01' }).count(), 0, 'the definition filter still works');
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
