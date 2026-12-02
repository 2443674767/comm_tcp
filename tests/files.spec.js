import {test, expect} from '@playwright/test';
import {createHash, randomBytes, randomUUID} from 'node:crypto';
import {readFile} from 'node:fs/promises';
import {Long, MongoClient} from 'mongodb';

const fixture = (name, length = 31) => ({
  name: `${randomUUID().slice(0, 8)}-${name}`,
  mimeType: 'application/octet-stream',
  buffer: randomBytes(length)
});

async function enter(page, name) {
  await page.goto('/');
  await page.getByLabel('你的昵称').fill(name);
  await page.getByRole('button', {name: '进入聊天室', exact: true}).click();
  await expect(page.locator('#connection-label')).toHaveText('已连接');
}

async function createChannel(page) {
  const name = `文件测试-${randomUUID().slice(0, 8)}`;
  await page.getByRole('button', {name: '创建频道', exact: true}).click();
  await page.getByLabel('频道名称').fill(name);
  await page.getByRole('button', {name: '确认创建', exact: true}).click();
  await expect(page.locator('#channel-title')).toHaveText(name);
  return name;
}

async function chooseFile(page, file) {
  await expect(page.getByRole('button', {name: '发送文件', exact: true})).toBeVisible({timeout: 2500});
  await page.getByRole('button', {name: '发送文件', exact: true}).click();
  const dialog = page.getByRole('dialog', {name: '发送文件'});
  await dialog.getByLabel('选择文件').setInputFiles(file);
  return dialog;
}

const card = (page, file) => page.locator('.file-card').filter({hasText: file.name});
const row = (page, file) => page.getByRole('dialog', {name: '管理文件'}).getByRole('listitem').filter({hasText: file.name});
const goToChannel = (page, label) => page.getByLabel('当前频道').selectOption({label});
const manage = page => page.getByRole('button', {name: '管理文件', exact: true}).click();

async function screenshot(page, testInfo, filename, label) {
  const path = testInfo.outputPath(filename);
  await page.screenshot({path});
  await testInfo.attach(label, {path, contentType: 'image/png'});
}

function testDiskPicker() {
  window.savedFile = {chunks: [], closed: false};
  window.showSaveFilePicker = async () => {
    if (!navigator.userActivation.isActive) throw new Error('The picker requires a user gesture');
    return {
      createWritable: async () => ({
        write: async bytes => window.savedFile.chunks.push(new Uint8Array(bytes)),
        close: async () => { window.savedFile.closed = true; },
        abort: async () => { window.savedFile.chunks.length = 0; },
      }),
    };
  };
}

test('a public file resumes after a lost chunk acknowledgement and a download interruption', async ({browser}) => {
  const sender = await browser.newContext();
  const receiver = await browser.newContext();
  try {
    await receiver.addInitScript(testDiskPicker);
    const [a, b] = await Promise.all([sender.newPage(), receiver.newPage()]);
    await enter(a, '文件发送');
    await enter(b, '文件接收');
    const channel = await createChannel(a);
    await goToChannel(b, channel);
    const file = fixture('分片校验.bin', 4 * 1024 * 1024 + 657);
    const dialog = await chooseFile(a, file);
    const offsets = [];
    let queriedOffset;
    await a.route('**/api/files/*/upload', async route => {
      const response = await route.fetch();
      queriedOffset = (await response.json()).offset;
      await route.fulfill({response});
    });
    await a.route('**/api/files/*/chunks?offset=*', async route => {
      offsets.push(Number(new URL(route.request().url()).searchParams.get('offset')));
      if (offsets.length !== 1) return route.continue();
      const response = await route.fetch();
      expect(response.ok()).toBe(true);
      await route.abort('connectionreset');
    });
    let completed = false;
    await a.route('**/api/files/*/complete', async route => {
      if (completed) return route.continue();
      const response = await route.fetch();
      expect(response.ok()).toBe(true);
      completed = true;
      await route.abort('connectionreset');
    });
    await dialog.getByRole('button', {name: '开始上传'}).click();
    await expect(card(b, file)).toHaveCount(1);
    await expect(a.getByText('上传完成', {exact: true})).toBeVisible();
    expect(offsets).toEqual([0, 4194304]);
    expect(queriedOffset).toBe(4194304);
    expect(completed).toBe(true);

    const ranges = [];
    await b.route('**/api/files/*/content', async route => {
      const {range, 'if-range': ifRange} = route.request().headers();
      ranges.push({range, ifRange});
      if (ranges.length === 2) return route.abort('connectionreset');
      await route.continue();
    });
    await card(b, file).getByRole('button', {name: '下载文件'}).click();
    await expect(b.getByText('下载完成', {exact: true})).toBeVisible();
    const result = await b.evaluate(() => ({
      sizes: savedFile.chunks.map(chunk => chunk.length),
      closed: savedFile.closed
    }));
    expect(result.sizes).toEqual([4194304, 657]);
    expect(result.closed).toBe(true);
    const sha256 = await b.evaluate(async () => {
      const joined = new Blob(savedFile.chunks);
      const digest = await crypto.subtle.digest('SHA-256', await joined.arrayBuffer());
      return [...new Uint8Array(digest)].map(n => n.toString(16).padStart(2, '0')).join('');
    });
    expect(sha256).toBe(createHash('sha256').update(file.buffer).digest('hex'));
    expect(ranges.map(({range}) => range)).toEqual([
      'bytes=0-4194303', 'bytes=4194304-4194960', 'bytes=4194304-4194960'
    ]);
    expect(ranges[1].ifRange).toBeTruthy();
    expect(ranges[2].ifRange).toBe(ranges[1].ifRange);
    await b.reload();
    await expect(card(b, file)).toHaveCount(1);
    await manage(a);
    await row(a, file).getByRole('button', {name: '删除文件'}).click();
    await a.getByRole('button', {name: '确认删除'}).click();
    await expect(card(b, file).getByText('已删除', {exact: true})).toBeVisible();
    await expect(card(b, file).getByRole('button', {name: '下载文件'})).toBeDisabled();
  } finally {
    await Promise.all([sender.close(), receiver.close()]);
  }
});

test('private files stay out of chat and remain manageable only in the original browser', async ({browser}, testInfo) => {
  const owner = await browser.newContext({permissions: ['clipboard-read', 'clipboard-write']});
  const visitor = await browser.newContext({acceptDownloads: true});
  try {
    await visitor.addInitScript(() => { Object.defineProperty(window, 'showSaveFilePicker', {value: undefined}); });
    const [a, b] = await Promise.all([owner.newPage(), visitor.newPage()]);
    await enter(a, '原浏览器');
    const channel = await createChannel(a);
    const file = fixture('仅凭链接.txt');
    const dialog = await chooseFile(a, file);
    await expect(dialog.getByLabel('保留天数')).toHaveValue('30');
    await dialog.getByLabel('保留天数').fill('2');
    await dialog.getByLabel('私有链接').check();
    await dialog.getByRole('button', {name: '开始上传'}).click();
    await expect(row(a, file)).toBeVisible();
    await screenshot(a, testInfo, 'files-manager-desktop.png', '桌面文件管理');
    await expect(card(a, file)).toHaveCount(0);
    await row(a, file).getByRole('button', {name: '复制链接'}).click();
    const link = await a.evaluate(() => navigator.clipboard.readText());
    expect(new URL(link).pathname).toMatch(/^\/files\/[^/]+$/);
    await b.goto(link);
    await expect(b.getByRole('heading', {name: file.name})).toBeVisible();
    await screenshot(b, testInfo, 'files-share-desktop.png', '匿名分享下载页');
    const download = b.waitForEvent('download');
    await b.getByRole('button', {name: '下载文件'}).click();
    const saved = await download;
    expect(saved.suggestedFilename()).toBe(file.name);
    expect(await readFile(await saved.path())).toEqual(file.buffer);
    await expect(b.getByText(/浏览器下载器/)).toBeVisible();

    await a.getByRole('button', {name: '关闭管理'}).click();
    await a.getByRole('button', {name: '退出登录'}).click();
    await expect(a.getByLabel('你的昵称')).toBeVisible();
    await enter(a, '重新取名');
    await manage(a);
    await expect(row(a, file).getByRole('button', {name: '复制链接'})).toBeVisible();
    await enter(b, '重新取名');
    await goToChannel(b, channel);
    await manage(b);
    await expect(b.getByRole('dialog', {name: '管理文件'}).getByText('此浏览器暂无文件')).toBeVisible();
    await expect(row(b, file)).toHaveCount(0);
    await expect(card(b, file)).toHaveCount(0);

    await row(a, file).getByRole('button', {name: '删除文件'}).click();
    await a.getByRole('button', {name: '确认删除'}).click();
    await expect(row(a, file)).toHaveCount(0);
    await b.goto(link);
    await expect(b.getByText(/已删除|已过期|链接无法使用/)).toBeVisible();
    await expect(b.getByRole('button', {name: '下载文件'})).toBeHidden();
  } finally {
    await Promise.all([owner.close(), visitor.close()]);
  }
});

test('a mobile upload keeps its target channel when the user switches channels', async ({browser}, testInfo) => {
  const context = await browser.newContext({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});
  try {
    const page = await context.newPage();
    await enter(page, '手机上传');
    const channel = await createChannel(page);
    const file = fixture(`${'长文件名'.repeat(14)}.bin`, 0);
    const dialog = await chooseFile(page, file);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await screenshot(page, testInfo, 'files-mobile.png', '移动端上传');
    let releaseComplete;
    const held = new Promise(resolve => { releaseComplete = resolve; });
    let completeStarted;
    const started = new Promise(resolve => { completeStarted = resolve; });
    await page.route('**/api/files/*/complete', async route => {
      completeStarted();
      await held;
      await route.continue();
    });
    try {
      await dialog.getByRole('button', {name: '开始上传'}).click();
      await started;
      await goToChannel(page, '公共频道');
    } finally {
      releaseComplete();
    }
    await expect(page.getByText('上传完成', {exact: true})).toBeVisible();
    await expect(card(page, file)).toHaveCount(0);
    await goToChannel(page, channel);
    await expect(card(page, file)).toHaveCount(1);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  } finally {
    await context.close();
  }
});

test('cancelling or logging out stops pending upload retries', async ({page}) => {
  await enter(page, '取消上传');
  for (const buttonName of ['取消上传', '退出登录']) {
    const file = fixture('取消.bin');
    const dialog = await chooseFile(page, file);
    let attempts = 0;
    await page.route('**/api/files/*/chunks?offset=*', async route => {
      attempts++;
      await route.abort('connectionreset');
    });
    await dialog.getByRole('button', {name: '开始上传'}).click();
    await expect(page.getByText(/连接中断|正在重试/).first()).toBeVisible();
    await page.getByRole('button', {name: buttonName, exact: true}).click();
    if (buttonName === '退出登录') await expect(page.getByLabel('你的昵称')).toBeVisible();
    else await expect(page.getByText('已取消上传', {exact: true})).toBeVisible();
    await expect(page.getByRole('button', {name: '取消上传', exact: true})).toBeHidden();
    const attemptsAtCancel = attempts;
    await new Promise(resolve => setTimeout(resolve, 650));
    expect(attempts).toBe(attemptsAtCancel);
    await page.unroute('**/api/files/*/chunks?offset=*');
  }
});

test('a share page reports an expired link and stops an in-progress download at expiry', async ({browser}) => {
  const owner = await browser.newContext({permissions: ['clipboard-read', 'clipboard-write']});
  const visitor = await browser.newContext();
  try {
    await visitor.addInitScript(testDiskPicker);
    const [a, b] = await Promise.all([owner.newPage(), visitor.newPage()]);
    await enter(a, '过期分享');
    const file = fixture('过期链接.bin', 4 * 1024 * 1024 + 5);
    const dialog = await chooseFile(a, file);
    await dialog.getByLabel('私有链接').check();
    const completion = a.waitForResponse(r => r.request().method() === 'POST' && /\/complete$/.test(r.url()));
    await dialog.getByRole('button', {name: '开始上传'}).click();
    const {file: uploaded} = await (await completion).json();
    await row(a, file).getByRole('button', {name: '复制链接'}).click();
    const link = await a.evaluate(() => navigator.clipboard.readText());
    await b.goto(link);
    await expect(b.getByRole('heading', {name: file.name})).toBeVisible();

    let requests = 0;
    await b.route('**/api/shares/*/content', async route => {
      if (++requests === 2) {
        const client = new MongoClient(process.env.MONGO_URI);
        try {
          const entries = client.db(process.env.MONGO_DATABASE).collection('entries');
          const result = await entries.updateOne({_id: uploaded.id}, {$set: {'file.expires': Long.fromNumber(1)}});
          expect(result.modifiedCount).toBe(1);
        } finally {
          await client.close();
        }
      }
      await route.continue();
    });
    await b.getByRole('button', {name: '下载文件'}).click();
    await expect(b.getByText('文件已过期', {exact: true})).toBeVisible();
    await expect(b.getByRole('button', {name: '下载文件'})).toBeHidden();
    expect(requests).toBe(2);
    expect(await b.evaluate(() => ({closed: savedFile.closed, remaining: savedFile.chunks.length}))).toEqual({closed: false, remaining: 0});
    await b.reload();
    await expect(b.getByText('文件已过期', {exact: true})).toBeVisible();
    await expect(b.getByRole('button', {name: '下载文件'})).toBeHidden();
  } finally {
    await Promise.all([owner.close(), visitor.close()]);
  }
});

test('a slow upload that keeps sending bytes outlives its initial idle period', async ({page, context}) => {
  // Compress the production idle interval while Chromium throttles the actual
  // request body. The file takes over three intervals to reach the server.
  await page.addInitScript(() => {
    const schedule = window.setTimeout.bind(window);
    window.setTimeout = (fn, ms, ...args) => schedule(fn, ms === 120_000 ? 650 : ms, ...args);
  });
  await enter(page, '慢速上传');
  const file = fixture('慢速.bin', 512 * 1024);
  const dialog = await chooseFile(page, file);
  const cdp = await context.newCDPSession(page);
  await cdp.send('Network.enable');
  await cdp.send('Network.emulateNetworkConditions', {
    offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: 160 * 1024,
  });
  let puts = 0;
  page.on('request', request => { if (request.method() === 'PUT') puts++; });
  const start = Date.now();
  await dialog.getByRole('button', {name: '开始上传'}).click();
  await expect(page.getByText('上传完成', {exact: true})).toBeVisible({timeout: 9000});
  expect(Date.now() - start).toBeGreaterThan(1300);
  expect(puts).toBe(1);
});

test('a stalled upload times out and a manual cancel aborts the next attempt', async ({page}) => {
  await page.addInitScript(() => {
    const schedule = window.setTimeout.bind(window);
    window.setTimeout = (fn, ms, ...args) => schedule(fn, ms === 120_000 ? 800 : ms, ...args);
    window.uploadAborts = 0;
    const open = XMLHttpRequest.prototype.open;
    XMLHttpRequest.prototype.open = function(method, path, ...rest) {
      if (method === 'PUT') this.addEventListener('abort', () => window.uploadAborts++);
      return open.call(this, method, path, ...rest);
    };
  });
  await enter(page, '停滞上传');
  const file = fixture('停滞.bin');
  const dialog = await chooseFile(page, file);
  let attempts = 0;
  await page.route('**/api/files/*/chunks?offset=*', () => { attempts++; });
  const recovered = page.waitForResponse(r => r.url().endsWith('/upload'));
  await dialog.getByRole('button', {name: '开始上传'}).click();
  expect((await (await recovered).json()).offset).toBe(0);
  await expect.poll(() => attempts).toBe(2);
  await page.getByRole('button', {name: '取消上传', exact: true}).click();
  await expect(page.getByText('已取消上传', {exact: true})).toBeVisible();
  expect(await page.evaluate(() => window.uploadAborts)).toBe(2);
  await expect(card(page, file)).toHaveCount(0);
});

test('completing an upload waits for object assembly and can still be cancelled', async ({page}) => {
  await page.addInitScript(() => {
    const schedule = window.setTimeout.bind(window);
    // Exercise the ordinary 45 s idle timer in the time of a browser test.
    window.setTimeout = (fn, ms, ...args) => schedule(fn, ms === 45_000 ? 450 : ms, ...args);
  });
  await enter(page, '对象合并');
  const file = fixture('等待完成.bin');
  const dialog = await chooseFile(page, file);
  let completions = 0;
  await page.route('**/api/files/*/complete', async route => {
    completions++;
    await new Promise(resolve => setTimeout(resolve, 1100));
    await route.continue();
  });
  await dialog.getByRole('button', {name: '开始上传'}).click();
  await expect(page.getByText('上传完成', {exact:true})).toBeVisible({timeout:4500});
  expect(completions).toBe(1);

  const another = await chooseFile(page, fixture('取消合并.bin'));
  await another.getByRole('button', {name: '开始上传'}).click();
  await expect.poll(() => completions).toBe(2);
  await page.getByRole('button', {name:'取消上传', exact:true}).click();
  await expect(page.getByText('已取消上传', {exact:true})).toBeVisible();
});
