// The user stories of docs/user-stories.md, in Chromium against `task ui-demo`. The operator only clicks and types. After each step the test reads the
// files in the fake S3 and the calls that reached the fake EC2 and S3, through the control of the demo. What the fake cannot show (a real boot, disk 1,
// the SSM shell, a script that runs) is not tested here. Used by: task ui-test
'use strict';
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8484/';
const CONTROL = 'http://127.0.0.1:8486/control/';
const SLOW = 90000;
const COMMIT = '5f0c1b8e7a3d49a6b2c1e8f04d7a9b3c6e1f2a85';
const ROCKY = 'docker.io/config0/ec2-boot-image-rocky';
const UBUNTU = 'docker.io/config0/ec2-boot-image-ubuntu';

const problems = [];
// The refusals of the API are answers with status 409 and 412. The browser logs them as errors, and the test asks for them.
const expected = /Failed to load resource: the server responded with a status of (409|412)/;

const same = (got, want, what) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
};
const has = (text, part, what) => {
  if (!text.includes(part)) throw new Error(`${what}: ${JSON.stringify(text)} has no ${JSON.stringify(part)}`);
};

// The control of the demo: the objects of the bucket, and the calls that changed something since the last read.
const control = async (path, method = 'GET') => {
  const r = await fetch(CONTROL + path, { method });
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return r;
};
const keys = async prefix => (await control('keys?prefix=' + encodeURIComponent(prefix))).json();
const file = async key => (await control('file?key=' + encodeURIComponent(key))).text();
const calls = async () => (await (await control('calls')).json()).filter(c => !c.includes('(dry run)'));
const launch = async (name, disk2 = false) => {
  let q = `launch?name=${encodeURIComponent(name)}`;
  if (disk2) q += '&disk2=1';
  return (await (await control(q, 'POST')).text());
};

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
  page.on('console', m => {
    if ((m.type() === 'error' || m.type() === 'warning') && !expected.test(m.text())) problems.push(`console ${m.type()}: ${m.text()}`);
  });
  page.on('pageerror', e => problems.push(`page error: ${e.message}`));
  // A reload aborts the reads of the page that it leaves.
  page.on('requestfailed', r => r.failure()?.errorText !== 'net::ERR_ABORTED' && problems.push(`request failed: ${r.url()} ${r.failure()?.errorText}`));

  const dialog = page.locator('#dlg');
  const open = async (hash, heading) => {
    await page.goto(BASE + hash);
    await page.locator('main h1', { hasText: heading }).first().waitFor();
  };
  const statusLog = () => page.locator('#machine pre.lines.raw');
  const button = (name, exact = true) => page.getByRole('button', { name, exact });
  const press = name => dialog.getByRole('button', { name, exact: true }).click();
  // choose fills in the first dialog of Install or Boot. The second one has the preview and the confirmation.
  const choose = async (action, disk, definition) => {
    await button(action).click();
    await page.locator('#dlg[open] h2', { hasText: new RegExp('^' + action) }).waitFor();
    await dialog.locator(`input[name=disk][value="${disk}"]`).check();
    if (definition) await dialog.locator('#install-definition').selectOption(definition);
    await press('Continue');
  };
  // The page follows the request by itself, up to the one check of the installation that runs.
  const verified = async disk => {
    await page.locator('.note.is-ok', { hasText: 'Verified. The running OS is the installation on disk ' + disk }).waitFor({ timeout: SLOW });
    same((await calls()).filter(c => c.startsWith('ssm:')).length, 1, 'one check after the boot of disk ' + disk);
  };
  const inMemory = async () => {
    await page.locator('#disk-0 .state', { hasText: 'Active' }).waitFor({ timeout: SLOW });
  };
  const installCalls = (id, disk, ...more) => [`s3:PutObject instances/${id}/disk${disk}/definition.env`, `s3:PutObject instances/${id}/boot/disk0`,
    ...more, `s3:PutObject instances/${id}/disk${disk}/nextboot`, `s3:PutObject instances/${id}/disk${disk}/install`, `ec2:RebootInstances ${id}`];
  const done = what => console.log('ok:', what);

  try {
    await calls();

    // Story 1: a new machine starts in the memory OS.
    const m1 = await launch('story-01', true);
    const m3 = await launch('story-03');
    const m4 = await launch('story-04');
    await open('#/machines', 'Machines');
    const row = name => page.locator('#rows tr', { hasText: name });
    await row('story-01').waitFor();
    has(await row('story-01').innerText(), 'Memory OS stayed', 'story 1: the state of the new machine');
    same(await keys('instances/' + m1 + '/'), [`instances/${m1}/assigned/demo/app/default`, `instances/${m1}/boot/disk0`, `instances/${m1}/status`], 'story 1: the files of the new machine');
    has(await file(`instances/${m1}/status`), 'disk 0 has no stage 1', 'story 1: the status');
    same(await calls(), [], 'story 1: the list changed nothing');
    done('story 1: a new machine is in the list, in the memory OS');

    // Story 2: upload a stage 2 script, make a definition with a pair of commit tags and the script, give it to the machine.
    await open('#/new-script', 'Upload a script');
    await page.setInputFiles('#script-file', { name: 'story-hello.sh', mimeType: 'text/x-shellscript', buffer: Buffer.from('#!/bin/bash\necho hello > /etc/story\n') });
    await page.waitForFunction(() => document.querySelector('#script-body').value.includes('echo hello'));
    await page.getByRole('button', { name: 'Upload the script' }).click();
    await page.locator('main h1', { hasText: 'story-hello.sh' }).waitFor();
    same(await file('scripts/story-hello.sh'), '#!/bin/bash\necho hello > /etc/story\n', 'story 2: the script in S3');
    same(await calls(), ['s3:PutObject scripts/story-hello.sh'], 'story 2: the calls of the upload');
    await open('#/new-definition', 'New definition');
    await page.fill('#dn', 'rocky10');
    await page.fill('#f-STAGE1_IMAGE', `${ROCKY}:${COMMIT}-10-stage1`);
    await page.fill('#f-STAGE2_IMAGE', `${ROCKY}:${COMMIT}-10-stage2`);
    await page.getByRole('group', { name: 'Stage 2 scripts' }).locator('input[value="story-hello.sh"]').check();
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await page.locator('main h1', { hasText: 'rocky10' }).waitFor();
    const written = await file('definitions/rocky10/definition.env');
    has(written, `STAGE1_IMAGE=${ROCKY}:${COMMIT}-10-stage1`, 'story 2: the definition');
    has(written, `STAGE2_IMAGE=${ROCKY}:${COMMIT}-10-stage2`, 'story 2: the definition');
    has(written, 'STAGE2_SCRIPTS=story-hello.sh', 'story 2: the definition');
    same(await calls(), ['s3:PutObject definitions/rocky10/definition.env'], 'story 2: the calls of the definition');
    done('story 2: script and definition');

    // Story 3: install disk 1 and boot it. Cancel changes nothing.
    await open('#/machines/' + m1, 'story-01');
    await choose('Install', 1, 'rocky10');
    await dialog.getByText('Erase disk 1 on story-01?').waitFor();
    has(await dialog.innerText(), m1, 'story 3: the question has the id');
    has(await dialog.innerText(), 'All data on disk 1 will be permanently erased', 'story 3: the question says what is lost');
    has(await dialog.innerText(), `${ROCKY}:${COMMIT}-10-stage2`, 'story 3: the question has the image');
    await press('Cancel');
    same(await calls(), [], 'story 3: cancel makes no call');
    same(
      await keys('instances/' + m1 + '/'),
      [`instances/${m1}/assigned/demo/app/default`, `instances/${m1}/boot/disk0`, `instances/${m1}/status`],
      'story 3: cancel changes no file',
    );
    await choose('Install', 1, 'rocky10');
    await press('Erase disk 1, install Rocky Linux 10 and reboot');
    await page.locator('#s-progress').waitFor();
    same(await calls(), installCalls(m1, 1), 'story 3: the calls of the install');
    await verified(1);
    same(
      await keys('instances/' + m1 + '/'),
      [`instances/${m1}/assigned/demo/app/default`, `instances/${m1}/boot/disk1`, `instances/${m1}/disk1/definition.env`,
        `instances/${m1}/disk1/installed.json`, `instances/${m1}/status`],
      'story 3: the memory OS recorded the install and cleared the request',
    );
    same(await file(`instances/${m1}/disk1/definition.env`), 'DEFINITION=rocky10\n', 'story 3: the definition of the disk');
    await page.locator('#s-values > summary').click();
    await page.locator('#s-values tr', { hasText: 'STAGE2_SCRIPTS' }).filter({ hasText: 'story-hello.sh' }).first().waitFor();
    await page.locator('#s-stage1[open] #s-log summary').click();
    await statusLog().waitFor();
    has(await statusLog().innerText(), `installed ${ROCKY}:${COMMIT}-10-stage2`, 'story 3: the status log names the image');
    has(await file(`instances/${m1}/status`), `installed ${ROCKY}:${COMMIT}-10-stage2`, 'story 3: the status file');
    done('story 3: install disk 1 and boot it, with cancel first');

    // Story 4: boot disk 0, which is hold. The machine stays in the memory OS. Booting disk 1 leaves hold.
    await choose('Boot', 0);
    await press('Hold and reboot into the memory OS');
    await page.locator('#s-progress').waitFor();
    same(await calls(), [`s3:PutObject instances/${m1}/hold`, `ec2:RebootInstances ${m1}`], 'story 4: the calls of the hold');
    await inMemory();
    has(
      await file(`instances/${m1}/status`),
      'hold is in S3: staying in the memory OS. No disk is touched',
      'story 4: the status',
    );
    await page.locator('#s-stage0[open] #s-log[open] pre.raw').waitFor();
    has(await statusLog().innerText(), 'hold is in S3', 'story 4: the status log on the page');
    await page.locator('#s-log summary').click();
    await page.locator('#s-stage0 .tail', { hasText: 'hold is in S3' }).waitFor();
    same((await keys('instances/' + m1 + '/')).includes(`instances/${m1}/hold`), true, 'story 4: hold is in S3');
    await choose('Boot', 1);
    await press('Reboot into disk 1');
    await page.locator('#s-progress').waitFor();
    has((await calls()).join(), `s3:DeleteObject instances/${m1}/hold`, 'story 4: the boot removes hold');
    await verified(1);
    same((await keys('instances/' + m1 + '/')).includes(`instances/${m1}/hold`), false, 'story 4: hold is gone');
    done('story 4: boot the memory OS with hold, and boot disk 1');

    // Story 5: install two machines separately to Ubuntu 26.04 and boot disk 1 on each.
    await open('#/definitions/rocky10', 'rocky10');
    await page.fill('#f-STAGE1_IMAGE', `${UBUNTU}:26.04-stage1`);
    await page.fill('#f-STAGE2_IMAGE', `${UBUNTU}:26.04-stage2`);
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await dialog.getByText(m1, { exact: true }).waitFor();
    await dialog.getByText('Cancel').click();
    same(await file('definitions/rocky10/definition.env'), written, 'cancel leaves the shared definition unchanged');
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await dialog.getByText('Confirm shared change').click();
    await page.locator('.note.is-ok', { hasText: 'Each instance that uses it gets this at the next install.' }).waitFor();
    has(await file('definitions/rocky10/definition.env'), `STAGE2_IMAGE=${UBUNTU}:26.04-stage2`, 'story 5: the changed definition');
    await calls();
    for (const [id, name] of [[m3, 'story-03'], [m4, 'story-04']]) {
      await open('#/machines/' + id, name);
      await choose('Install', 1, 'rocky10');
      await dialog.getByText('Erase disk 1 on ' + name + '?').waitFor();
      same(await dialog.locator('.who code').allTextContents(), [id], 'story 5: only one machine');
      await press('Erase disk 1, install Ubuntu 26.04 and reboot');
      await page.locator('#s-progress').waitFor();
      same(await calls(), installCalls(id, 1), 'story 5: only the confirmed machine changes');
      await verified(1);
      has(await file(`instances/${id}/disk1/installed.json`), `${UBUNTU}:26.04-stage2`, 'story 5: the machine is Ubuntu');
    }
    done('story 5: install Ubuntu one machine at a time');

    // Story 6: install the new OS on the other disk, and go back to the disk that was left as it is.
    await open('#/machines/' + m1, 'story-01');
    await verified(1);
    const disk1Before = await file(`instances/${m1}/disk1/installed.json`);
    has(disk1Before, `${ROCKY}:${COMMIT}-10-stage2`, 'story 6: the changed definition does not rename disk 1');
    await page.locator('#disk-1', { hasText: 'Rocky Linux 10' }).waitFor();
    await choose('Install', 2, 'rocky10');
    await press('Erase disk 2, install Ubuntu 26.04 and reboot');
    await page.locator('#s-progress').waitFor();
    same(await calls(), installCalls(m1, 2, `s3:DeleteObject instances/${m1}/boot/disk1`), 'story 6: the calls of the install on disk 2');
    await verified(2);
    same(await file(`instances/${m1}/disk1/installed.json`), disk1Before, 'story 6: disk 1 is as it was');
    await choose('Boot', 1);
    await press('Reboot into disk 1');
    await verified(1);
    done('story 6: install the other disk, and go back');

    // Story 7: teams, applications and roles are created one at a time, below the one that is open.
    await calls();
    await open('#/machines?scope=teams', 'Machines');
    const add = async (kind, name) => {
      await button('Add ' + kind).click();
      await dialog.getByLabel('Name').fill(name);
      if (kind === 'role') {
        same(await dialog.getByRole('button', { name: 'Create the role' }).isDisabled(), true, 'story 7: a role needs a definition');
        await dialog.getByLabel('Shared definition').selectOption('web');
      }
      await press('Create the ' + kind);
      await page.locator('#crumbs li:last-child', { hasText: name }).waitFor();
    };
    await add('team', 'story');
    has((await keys('teams/story/')).join(), 'teams/story/.created_at', 'story 7: the empty team stays');
    same(/^\d{10}\n$/.test(await file('teams/story/.created_at')), true, 'story 7: the creation time');
    await page.locator('#nav').getByRole('link', { name: 'story', exact: true }).waitFor();
    await add('application', 'shop');
    await add('role', 'cart');
    same((await keys('teams/story/')).length, 4, 'story 7: two markers, the role ID and its settings');
    await button('Change the default definition').click();
    await dialog.getByLabel('Shared definition').selectOption('api');
    await press('Review the change');
    await dialog.getByText('0 machines in scope').waitFor();
    await press('Confirm shared change');
    await page.locator('#team-admin', { hasText: 'Default definition api' }).waitFor();
    has(await file('teams/story/shop/cart/definition.env'), 'DEFINITION=api', 'story 7: the new default');
    await page.locator('#crumbs').getByRole('link', { name: 'shop' }).click();
    await button('Delete application').click();
    await press('Delete application');
    await dialog.getByText('it still has story/shop/cart').waitFor();
    await press('Close');
    await page.locator('#nav').getByRole('link', { name: 'cart', exact: true }).click();
    for (const kind of ['role', 'application', 'team']) {
      await button('Delete ' + kind).click();
      await press('Delete ' + kind);
      await button('Delete ' + kind).waitFor({ state: 'detached' });
    }
    same(await keys('teams/story'), [], 'story 7: everything is deleted, one at a time');
    done('story 7: teams, applications and roles');

    // Story 8: a machine with one OS disk is installed again while that disk runs. Each install has its own ID.
    await open('#/machines/' + m3, 'story-03');
    await verified(1);
    const first = JSON.parse(await file(`instances/${m3}/disk1/installed.json`));
    await choose('Install', 1, 'rocky10');
    await dialog.getByText('Disk 1 is the running OS.', { exact: true }).waitFor();
    await press('Erase disk 1, install Ubuntu 26.04 and reboot');
    await page.locator('#s-progress').waitFor();
    same((await calls()).filter(c => c.startsWith('ec2:')), [`ec2:RebootInstances ${m3}`], 'story 8: one reboot');
    await verified(1);
    const again = JSON.parse(await file(`instances/${m3}/disk1/installed.json`));
    same(again.stage2_digest, first.stage2_digest, 'story 8: the same image');
    same(again.installation_id === first.installation_id, false, 'story 8: a new installation');
    await calls();
    done('story 8: reinstall the only OS disk');

    // Story 9: registry typo in a definition. An install with it is refused before any write.
    await open('#/new-definition', 'New definition');
    await page.fill('#dn', 'typo');
    await page.fill('#f-STAGE1_IMAGE', `${ROCKY}:10-stage1`);
    await page.fill('#f-STAGE2_IMAGE', `${ROCKY}:10-stage3`);
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await page.locator('main h1', { hasText: 'typo' }).waitFor();
    await calls();
    await open('#/machines/' + m3, 'story-03');
    await verified(1);
    await choose('Install', 1, 'typo');
    await dialog.locator('pre', { hasText: `${ROCKY}:10-stage3` }).first().waitFor();
    same(await dialog.getByRole('button', { name: /^Erase/ }).count(), 0, 'story 9: nothing to confirm');
    await press('Close');
    same(await calls(), [], 'story 9: a missing image writes nothing');
    same(await file(`instances/${m3}/disk1/definition.env`), 'DEFINITION=rocky10\n', 'story 9: disk settings stay as before');
    await open('#/check', 'Bucket check');
    await page.locator('.finds li', { hasText: 'definitions/typo/definition.env' }).waitFor();
    has(await page.locator('.finds li', { hasText: 'definitions/typo/definition.env' }).innerText(), `${ROCKY}:10-stage3`, 'story 9: the finding names the image');
    await open('#/definitions/typo', 'typo');
    await page.fill('#f-STAGE2_IMAGE', `${ROCKY}:10-stage2`);
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await dialog.getByText('Confirm shared change').click();
    await page.locator('.note.is-ok').waitFor();
    has(await file('definitions/typo/definition.env'), `STAGE2_IMAGE=${ROCKY}:10-stage2`, 'story 9: the image repair');
    await open('#/check', 'Bucket check');
    const checkFresh = page.waitForResponse(r => r.request().method() === 'GET' && r.url().includes('/api/check') && r.status() === 200);
    await page.getByRole('button', { name: 'Check again' }).click();
    await checkFresh;
    await page.locator('.finds li', { hasText: 'scratch/notes.txt' }).waitFor();
    same(await page.locator('.finds li.e').count(), 0, 'story 9: no error findings after repair');
    same(await page.locator('.finds li', { hasText: 'definitions/typo/definition.env' }).count(), 0, 'story 9: no image finding after repair');
    done('story 9: registry typo and refused script, found and repaired');

    // Story 10: forget with confirm, running refused, gone machines, and deletes.
    await calls();
    const forgetRunning = await page.request.post(BASE + 'api/instances/forget', { data: { ids: [m1] } });
    same(forgetRunning.status(), 409, 'story 10: running forget refused without yes');
    same((await forgetRunning.json()).need_yes === true, false, 'story 10: running forget is not need_yes');
    same(await calls(), [], 'story 10: running forget touches no file');
    same((await keys('instances/' + m1 + '/')).length > 0, true, 'story 10: the running folder stays');
    const forgetBadYes = await page.request.post(BASE + 'api/instances/forget', { data: { ids: [m1], yes: true } });
    same(forgetBadYes.status(), 400, 'story 10: forget rejects yes');
    has(await forgetBadYes.text(), 'yes is not allowed', 'story 10: forget names the bad field');
    const missing = await launch('story-missing');
    const folder = await keys('instances/' + missing + '/');
    const claim = await file('used/' + missing);
    await control(`state?id=${missing}&state=gone`, 'POST');
    const m6 = await launch('story-06');
    await control(`state?id=${m6}&state=terminated`, 'POST');
    await open('#/machines', 'Machines');
    has(await row(missing).innerText(), 'Gone', 'story 10: EC2 does not know the machine');
    same(await row(missing).getByRole('button', { name: 'Forget' }).count(), 0, 'story 10: no forget for a missing machine');
    await calls();
    const refused = await page.request.post(BASE + 'api/instances/forget', { data: { ids: [missing] } });
    same(refused.status(), 409, 'story 10: missing forget refused');
    has((await refused.json()).error, 'EC2 must confirm it is terminated', 'story 10: reason for refusal');
    same(await calls(), [], 'story 10: missing forget touches no file');
    same(await keys('instances/' + missing + '/'), folder, 'story 10: missing folder stays intact');
    same(await file('used/' + missing), claim, 'story 10: missing claim stays intact');

    has(await row('story-06').innerText(), 'Gone', 'story 10: a terminated machine is gone');
    await calls();
    await row('story-06').getByRole('button', { name: 'Forget' }).click();
    await dialog.getByRole('button', { name: 'Delete the folder' }).click();
    await row('story-06').waitFor({ state: 'detached' });
    same(await keys('instances/' + m6 + '/'), [], 'story 10: the folder is deleted');
    same(await keys('used/' + m6), [`used/${m6}`], 'story 10: forget retains the claim');
    same(
      await calls(),
      ['s3:PutObject membership.lock', `s3:DeleteObject instances/${m6}/assigned/demo/app/default`,
        `s3:DeleteObject instances/${m6}/boot/disk0`, `s3:DeleteObject instances/${m6}/status`, 's3:DeleteObject membership.lock'],
      'story 10: forget deletes from S3',
    );
    // A definition and a script that are in use are refused with the reason. Unused ones go.
    await open('#/definitions/rocky10', 'rocky10');
    await button('Delete rocky10').click();
    await dialog.getByRole('button', { name: 'Delete rocky10' }).click();
    await dialog.getByText('in use by').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    await open('#/scripts/story-hello.sh', 'story-hello.sh');
    await button('Delete').click();
    await dialog.getByRole('button', { name: 'Delete story-hello.sh' }).click();
    await dialog.getByText('is named by definitions/rocky10/definition.env').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    same(await calls(), ['s3:PutObject membership.lock', 's3:DeleteObject membership.lock'], 'story 10: refusals only take and release the lock');
    has((await keys('definitions/')).join(' '), 'definitions/rocky10/definition.env', 'story 10: the used definition is still there');
    has((await keys('scripts/')).join(' '), 'scripts/story-hello.sh', 'story 10: the used script is still there');
    await open('#/definitions/typo', 'typo');
    await button('Delete typo').click();
    await dialog.getByRole('button', { name: 'Delete typo' }).click();
    await page.locator('main h1', { hasText: 'Definitions' }).waitFor();
    same((await keys('definitions/typo/')), [], 'story 10: the unused definition is deleted');
    await open('#/new-script', 'Upload a script');
    await page.setInputFiles('#script-file', { name: 'story-unused.sh', mimeType: 'text/x-shellscript', buffer: Buffer.from('#!/bin/bash\ntrue\n') });
    await page.waitForFunction(() => document.querySelector('#script-body').value.includes('true'));
    await page.getByRole('button', { name: 'Upload the script' }).click();
    await page.locator('main h1', { hasText: 'story-unused.sh' }).waitFor();
    await button('Delete').click();
    await dialog.getByRole('button', { name: 'Delete story-unused.sh' }).click();
    await page.locator('main h1', { hasText: 'Scripts' }).waitFor();
    same(await keys('scripts/story-unused'), [], 'story 10: the unused script is deleted');
    done('story 10: gone machines, forget, and deletes');
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
    await page.screenshot({ path: '/shots/stories-failure.png', fullPage: true }).catch(() => {});
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('all stories passed, and the log of the browser has no error');
})();
