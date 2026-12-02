import {expect, test} from '@playwright/test'
import {randomUUID} from 'node:crypto'

async function account(page, username, register, password = '跨设备-Chat-42!') {
  await page.goto('/')
  await page.getByRole('button', {name: register ? '注册账号' : '账号登录', exact: true}).click()
  await page.getByLabel('用户名', {exact: true}).fill(username)
  await page.getByLabel('密码', {exact: true}).fill(password)
  await page.getByRole('button', {name: register ? '注册并进入' : '登录并进入', exact: true}).click()
  await expect(page.locator('#connection-label')).toHaveText('已连接')
}

async function openFriends(page) {
  await page.getByRole('button', {name:'好友', exact:true}).click()
  return page.getByRole('dialog')
}

test('offline requests, mutual friendship and private chat follow the account across devices', async ({browser}) => {
  test.setTimeout(90000)
  const names = ['甲','乙'].map(prefix => prefix + randomUUID().slice(0,8))
  const text = '私聊-' + randomUUID()
  const sender = await browser.newContext()
  const original = await browser.newContext()
  const phone = await browser.newContext({viewport:{width:390,height:844}})
  const extra = await browser.newContext()
  try {
    const a = await sender.newPage()
    await account(a, names[0], true)
    await account(await original.newPage(), names[1], true)
    await original.close()
    const aDialog = await openFriends(a)
    await aDialog.getByLabel('好友用户名').fill(names[1])
    await aDialog.getByRole('button',{name:'发送申请'}).click()
    await expect(aDialog.getByRole('button',{name:'撤回'})).toBeVisible()

    const b = await phone.newPage()
    await account(b, names[1], false)
    const bDialog = await openFriends(b)
    await expect(bDialog.getByText(names[0], {exact:true})).toBeVisible()
    await bDialog.getByRole('button',{name:'接受',exact:true}).click()
    await aDialog.getByRole('button',{name:'私聊',exact:true}).click()
    await bDialog.getByRole('button',{name:'私聊',exact:true}).click()
    await aDialog.getByLabel('私聊内容').fill(text)
    await aDialog.getByRole('button',{name:'发送私聊'}).click()
    await expect(bDialog.getByText(text,{exact:true})).toBeVisible()
    expect(await b.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)

    const third = await extra.newPage()
    await account(third, names[0], false)
    const thirdDialog = await openFriends(third)
    await thirdDialog.getByRole('button',{name:'私聊',exact:true}).click()
    await expect(thirdDialog.getByText(text,{exact:true})).toBeVisible()
    const history = await third.request.get('/api/messages')
    expect(await history.text()).not.toContain(text)

    await bDialog.getByRole('button',{name:'返回好友',exact:true}).click()
    await bDialog.getByRole('button',{name:'删除好友',exact:true}).click()
    await bDialog.getByRole('button',{name:'确认删除',exact:true}).click()
    await expect(aDialog.getByLabel('私聊内容')).toHaveCount(0)
    await expect(thirdDialog.getByLabel('私聊内容')).toHaveCount(0)
    await expect(bDialog.getByRole('button',{name:'私聊',exact:true})).toHaveCount(0)
  } finally {
    await Promise.all([sender.close(), original.close(), phone.close(), extra.close()])
  }
})

test('a guest sharing an account name can use channels and cannot access friends', async ({page}) => {
  const name = '游客' + randomUUID().slice(0,8)
  await account(page, name, true)
  await page.getByRole('button',{name:'退出登录'}).click()
  await page.getByRole('button',{name:'游客进入',exact:true}).click()
  await page.getByLabel('你的昵称').fill(name)
  await page.getByRole('button',{name:'进入聊天室',exact:true}).click()
  await expect(page.locator('#connection-label')).toHaveText('已连接')
  await expect(page.getByRole('button',{name:'好友',exact:true})).toHaveCount(0)
  const guest = await (await page.request.get('/api/me')).json()
  expect(guest.account_id).toBeFalsy()
  expect((await page.request.get('/api/friends')).status()).toBe(403)
})

test('an account with an empty password can sign in again', async ({page}) => {
  const username = '空密码' + randomUUID().slice(0, 8)
  await account(page, username, true, '')
  const registered = await (await page.request.get('/api/me')).json()
  await page.getByRole('button', {name: '退出登录'}).click()
  await account(page, username, false, '')
  const signedIn = await (await page.request.get('/api/me')).json()
  expect(registered.account_id).toBeTruthy()
  expect(signedIn.account_id).toBe(registered.account_id)
})
