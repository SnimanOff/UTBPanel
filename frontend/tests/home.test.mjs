// Run after npm run build with the same local Chromium and playwright-core as the Codex E2E tests.
import assert from 'node:assert/strict'
import { createRequire } from 'node:module'
import { join } from 'node:path'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'

const { chromium } = createRequire(import.meta.url)(process.env.UTBP_PLAYWRIGHT)
const dist = fileURLToPath(new URL('../dist/', import.meta.url))
const origin = 'https://panel.test'
const groups = [{ id: 1, name: 'Первая группа' }, { id: 2, name: 'Вторая группа' }]
const bots = Array.from({ length: 12 }, (_, i) => ({
  id: i + 1, name: 'Помощник ' + (i + 1), username: 'helper_' + (i + 1) + '_bot',
  position: i, group_id: i % 2 + 1, state: i % 3 ? 'running' : 'stopped', version: '0.1.0',
}))
const copy = { ...bots[0], id: 20, name: 'Тестовая копия', test_for: 1 }
let browser
before(async () => {
  browser = await chromium.launch({ executablePath: process.env.UTBP_BROWSER, headless: true })
})
after(async () => { await browser?.close() })

// Mock the API at the network boundary. Nothing reaches a real server.
async function home(t, role, rows, { all = true, width = 1280, collapsed = false, missingGroups = false, owner = role === 'full' } = {}) {
  const page = await browser.newPage({ viewport: { width, height: 800 }, serviceWorkers: 'block' })
  t.after(() => page.close())
  page.setDefaultTimeout(4000)
  const calls = []
  const errors = []
  page.on('pageerror', e => errors.push(e.message))
  if (collapsed) await page.addInitScript(() => localStorage.setItem('collapsed', '{"0":true,"1":true}'))
  await page.route('**/*', route => {
    const req = route.request()
    const { pathname, origin: host } = new URL(req.url())
    if (host !== origin) return route.abort()
    if (pathname === '/') return route.fulfill({ path: join(dist, 'index.html') })
    if (/^\/assets\/[\w.-]+$/.test(pathname)) return route.fulfill({ path: join(dist, pathname) })
    calls.push(req.method() + ' ' + pathname)
    const json = (body, status = 200) => route.fulfill({ json: body, status })
    if (pathname === '/api/ping') return json({
      pong: 'Fixture', kind: 'web', source: 'web', owner,
      scope: { role, all, bots: all ? [] : rows.map(b => b.id) }
    })
    if (pathname === '/api/bots') return json(rows)
    const details = /^\/api\/bots\/(\d+)(\/metrics)?$/.exec(pathname)
    if (details) {
      const row = rows.find(b => b.id === Number(details[1]))
      if (!row) return json({ error:{ code:'not_found', message:'Нет такого бота' } }, 404)
      if (!details[2]) return json(row)
      return json({
        series: { period:'24h', step:60, points:[], totals:{}, p50:12, p95:23, p99:32, uniques:{ dau:7 }, deploys:[] },
        users: { total:35, d7:0.2 }, flags:[],
      })
    }
    if (pathname === '/api/groups' && role === 'full' && !missingGroups) return json(groups)
    if (pathname === '/api/live') return route.fulfill({ status: 204 })
    if (pathname === '/api/panics/summary' && role === 'full') return json({})
    if (pathname === '/api/groups' || pathname === '/api/panics/summary') {
      return json({ error: { code: 'forbidden', message: 'доступно только владельцу' } }, 403)
    }
    return json([])
  })
  const loaded = page.waitForResponse(origin + '/api/bots')
  await page.goto(origin)
  await loaded
  // Both the old and new list have a stable signal that the store applied the response.
  if (rows.length) {
    await page.waitForFunction(() => (document.querySelector('[role=listitem]') || document.body.innerText.includes('Экспорт всех ботов')))
  } else {
    await page.getByText(/Ботов пока нет|Нет доступных ботов/).waitFor()
  }
  const cards = page.getByRole('listitem')
  t.after(() => {
    assert.deepEqual(errors, [])
    assert.deepEqual(calls.filter(s => !s.startsWith('GET ')), [])
  })
  return { page, cards, calls }
}

async function shot(page, name) {
  if (process.env.UTBP_SCREENSHOTS) await page.screenshot({path:join(process.env.UTBP_SCREENSHOTS, name + '.png'), fullPage:true})
}

test('view: all twelve grouped bots are visible, searchable and read-only', async t => {
  const { page, cards } = await home(t, 'view', [...bots, copy])
  await shot(page, 'view')
  assert.equal(await cards.count(), 12)
  for (const bot of bots) assert.equal(await cards.getByText(bot.name, { exact:true }).count(), 1)
  assert.equal(await page.getByText(copy.name).count(), 0)
  assert.equal(await cards.getByRole('button').count(), 0)
  await page.getByRole('button', { name:'работают', exact:true }).click()
  assert.equal(await cards.count(), 8)
  const search = page.getByRole('textbox', { name:'Поиск ботов' })
  await search.fill('HELPER_12')
  assert.equal(await cards.count(), 1)
  await cards.getByRole('link').press('Enter')
  assert.equal(new URL(page.url()).pathname, '/bots/12')
  await page.getByRole('heading', { name:'Помощник 12', exact:true }).waitFor()
  await page.getByText('35 / 7', { exact:true }).waitFor()
  assert.equal(await page.getByText('23 мс', { exact:true }).count(), 1)
})

test('manage: mixed groups and ungrouped bots are reachable on mobile', async t => {
  const rows = [bots[0], { ...bots[2], group_id: 0 }, bots[3]]
  const { page, cards } = await home(t, 'manage', rows, { all:false, width:360, collapsed:true })
  await shot(page, 'manage-mobile')
  assert.equal(await cards.count(), rows.length)
  assert.equal(await cards.getByRole('button', { name:'Рестарт' }).count(), rows.length)
  assert.equal(await page.locator('[draggable=true]').count(), 0)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false)
  await page.getByRole('textbox', { name:'Поиск ботов' }).fill('нет совпадений')
  await page.getByText('Нет ботов под фильтр').waitFor()
})

test('view: no editing of ungrouped cards, groups or imports, no forbidden requests', async t => {
  const { page, cards, calls } = await home(t, 'view', [{ ...bots[0], group_id:0 }], { all:false })
  assert.equal(await cards.count(), 1)
  assert.equal(await cards.getByRole('button').count(), 0)
  assert.equal(await page.getByPlaceholder('Новая группа').count(), 0)
  assert.equal(await page.getByText(/Импорт бота|Экспорт всех ботов|Перетащите/).count(), 0)
  assert.equal(await page.getByRole('button', {name:/всех ботов группы/}).count(), 0)
  assert.ok(!calls.includes('GET /api/groups') && !calls.includes('GET /api/panics/summary'))
})

test('manage: an empty scope does not offer to create a bot', async t => {
  const { page } = await home(t, 'manage', [], { all:false })
  assert.equal(await page.getByText(/Нажмите.*Бот|Перетащите сюда карточку/).count(), 0)
  await page.getByText('Нет доступных ботов', { exact:true }).waitFor()
})

test('manage: every allowed card remains visible when all bots have groups', async t => {
  const { page, cards } = await home(t, 'manage', bots)
  assert.equal(await cards.count(), 12)
  await shot(page, 'manage')
  assert.equal(await page.getByPlaceholder('Новая группа').count(), 0)
  assert.equal(await page.getByRole('button', {name:/всех ботов группы/}).count(), 0)
})

test('full: unavailable group list cannot hide cards or enable moving them', async t => {
  const { page, cards } = await home(t, 'full', bots, { missingGroups:true })
  assert.equal(await cards.count(), 12)
  assert.equal(await page.locator('[draggable=true]').count(), 0)
  assert.equal(await page.getByRole('button', {name:/всех ботов группы/}).count(), 0)
})

test('full: desktop shows grouped bots and panel sections without owner access', async t => {
  const { page, cards, calls } = await home(t, 'full', bots, { owner:false, width:1600 })
  await page.getByRole('group', {name:groups[0].name, exact:true}).waitFor()
  await shot(page, 'full-desktop')
  assert.equal(await cards.count(), 12)
  for (const g of groups) {
    assert.equal(await page.getByRole('group', {name:g.name, exact:true}).getByRole('listitem').count(), 6)
  }
  assert.deepEqual(await page.locator('header nav a').allTextContents(), ['Главная', 'Сервер', 'Аудит', 'Ключи', 'Нейросети', 'Codex'])
  assert.equal(await page.getByRole('button', {name:'+ Бот', exact:true}).count(), 1)
  assert.equal(await page.getByText('Владелец', {exact:true}).count(), 0)
  assert.equal(await page.locator('a[href="/access"]').count(), 0)
  assert.equal(calls.some(s => s.includes('/api/access') || s.includes('/api/mcp/actions')), false)
})

test('owner: groups, controls and ungrouped cards remain intact', async t => {
  const { page, cards } = await home(t, 'full', [...bots, copy, { ...bots[0], id:21, group_id:0 }])
  await shot(page, 'owner')
  assert.equal(await cards.count(), 13)
  for (const g of groups) {
    const section = page.getByRole('group', {name:g.name, exact:true})
    assert.equal(await section.getByRole('listitem').count(), 6)
    assert.equal(await section.getByRole('button', {name:'Переименовать группу'}).count(), 1)
  }
  assert.equal(await page.getByRole('group',{name:'Без группы'}).getByRole('listitem').count(), 1)
  assert.equal(await page.getByPlaceholder('Новая группа').count(), 1)
  assert.equal(await page.locator('[draggable=true]').count(), 13)
})
