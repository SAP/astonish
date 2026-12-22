#!/usr/bin/env node
// Live headed Chrome/CDP acceptance for Studio brand packs × light/dark.
// Uses Node built-ins and the installed Chrome/Chromium only (no downloads, no headless fallback).
//
//   node tests/scenarios/studio-theme-ui.mjs --start-vite --port 5179 \
//     --themes dark,light --packs neutral,classic --checks tokens,controls,layout,contrast
//
// Renders web/src/test/fixtures/theme-gallery.html for each pack/mode, asserts computed
// styles, and writes screenshots to /tmp/astonish-theme-gallery/<pack>-<mode>.png.
import { access, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { constants } from 'node:fs'
import { spawn } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { tmpdir } from 'node:os'

const args = process.argv.slice(2)
const option = (name, fallback) => { const i = args.indexOf(name); return i < 0 ? fallback : args[i + 1] }
const port = Number(option('--port', '5179'))
const themes = option('--themes', 'dark,light').split(',').filter(Boolean)
const packs = option('--packs', 'neutral,classic').split(',').filter(Boolean)
const checks = new Set(option('--checks', 'tokens,controls,layout,contrast').split(',').filter(Boolean))
const shotsDir = option('--out', '/tmp/astonish-theme-gallery')
const root = fileURLToPath(new URL('../../', import.meta.url))
const base = `http://127.0.0.1:${port}`
const fixture = '/src/test/fixtures/theme-gallery.html'
const KNOWN_CHECKS = ['tokens', 'controls', 'layout', 'contrast']
for (const c of checks) if (!KNOWN_CHECKS.includes(c)) { console.error(`Unknown check group: ${c}`); process.exit(2) }

let vite, chrome, socket, profile
let viteOutput = ''
const delay = ms => new Promise(resolve => setTimeout(resolve, ms))
async function until(fn, message, timeout = 30000) { const deadline = Date.now() + timeout; while (Date.now() < deadline) { if (await fn()) return; await delay(100) } throw new Error(message) }
async function stop(child) { if (child && child.exitCode === null) { const exited = new Promise(resolve => child.once('exit', resolve)); child.kill('SIGTERM'); await Promise.race([exited, delay(5000)]) } }

// Runs inside the page: returns { failures: string[], facts: object }.
function pageChecks(pack, mode, groups) {
  const failures = []
  const facts = {}
  const fail = msg => failures.push(msg)
  const q = sel => document.querySelector(sel)
  const parse = c => {
    const m = String(c).match(/rgba?\(([^)]+)\)/)
    if (!m) return null
    const p = m[1].split(/[\s,/]+/).filter(Boolean).map(Number)
    return { r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1 }
  }
  const lum = ({ r, g, b }) => {
    const ch = v => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4) }
    return 0.2126 * ch(r) + 0.7152 * ch(g) + 0.0722 * ch(b)
  }
  const ratio = (a, b) => { const la = lum(a), lb = lum(b); return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05) }
  const opaqueBg = el => {
    for (let n = el; n; n = n.parentElement) {
      const c = parse(getComputedStyle(n).backgroundColor)
      if (c && c.a > 0.5) return c
    }
    return parse(getComputedStyle(document.body).backgroundColor) || { r: 255, g: 255, b: 255, a: 1 }
  }
  const contrastOf = el => ratio(parse(getComputedStyle(el).color), opaqueBg(el))
  const near = (v, want, tol = 1) => Math.abs(v - want) <= tol

  const send = q('[data-testid=gallery-send]')
  const primary = q('[data-testid=gallery-primary]')
  if (!send || !primary) { fail('gallery controls missing'); return { failures, facts } }

  if (groups.includes('tokens')) {
    const html = document.documentElement
    if (html.dataset.theme !== pack) fail(`html[data-theme] = ${html.dataset.theme}, want ${pack}`)
    if (html.classList.contains('dark') !== (mode === 'dark')) fail(`html.dark mismatch for ${mode}`)
    const body = getComputedStyle(document.body)
    facts.bodyBackgroundImage = body.backgroundImage
    facts.bodyBackgroundColor = body.backgroundColor
    facts.fontFamily = body.fontFamily
    if (pack === 'neutral') {
      if (body.backgroundImage !== 'none') fail(`neutral body backgroundImage should be none, got ${body.backgroundImage.slice(0, 80)}`)
      if (!/^"?Inter/.test(body.fontFamily)) fail(`neutral font should start with Inter, got ${body.fontFamily}`)
      const bg = parse(body.backgroundColor)
      const l = bg ? lum(bg) : -1
      if (mode === 'dark' && !(l < 0.02)) fail(`neutral dark page should be near-black, luminance ${l.toFixed(3)}`)
      if (mode === 'light' && !(l > 0.95)) fail(`neutral light page should be white, luminance ${l.toFixed(3)}`)
      const s = getComputedStyle(send)
      facts.sendBackgroundImage = s.backgroundImage
      if (s.backgroundImage !== 'none') fail(`neutral send button should have no gradient, got ${s.backgroundImage.slice(0, 80)}`)
      const fill = parse(s.backgroundColor)
      const fl = fill ? lum(fill) : -1
      facts.sendFillLuminance = Number(fl.toFixed(3))
      if (mode === 'dark' && !(fl > 0.7)) fail(`neutral dark send fill should be near-white, luminance ${fl.toFixed(3)}`)
      if (mode === 'light' && !(fl < 0.05)) fail(`neutral light send fill should be near-black, luminance ${fl.toFixed(3)}`)
      const sc = contrastOf(send)
      facts.sendContrast = Number(sc.toFixed(2))
      if (sc < 4.5) fail(`neutral send contrast ${sc.toFixed(2)} < 4.5`)
      if (/Fraunces/.test(getComputedStyle(q('h1') || document.body).fontFamily)) fail('neutral home heading still uses Fraunces')
    } else {
      if (!body.backgroundImage.includes('radial-gradient')) fail(`${pack} body should keep its radial-gradient background`)
      const s = getComputedStyle(send)
      if (!s.backgroundImage.includes('linear-gradient')) fail(`${pack} send button should keep its gradient`)
      if (s.color !== 'rgb(255, 255, 255)') fail(`${pack} send text should be white, got ${s.color}`)
    }
    const pc = contrastOf(primary)
    facts.primaryContrast = Number(pc.toFixed(2))
    // Neutral is held to WCAG AA. Colorful packs keep their pre-existing brand colors
    // (not edited by the Neutral work), so their contrast is reported, not enforced.
    if (pack === 'neutral' && pc < 4.5) fail(`primary button contrast ${pc.toFixed(2)} < 4.5`)
    if (pack !== 'neutral' && pc < 4.5) facts.baselineContrastWarning = `primary ${pc.toFixed(2)} < 4.5 (pack palette)`
  }

  if (groups.includes('controls')) {
    const r = primary.getBoundingClientRect()
    const s = getComputedStyle(primary)
    facts.buttonHeight = r.height
    facts.buttonRadius = s.borderTopLeftRadius
    facts.buttonWeight = s.fontWeight
    if (!near(r.height, 36)) fail(`primary button height ${r.height}, want 36`)
    if (s.borderTopLeftRadius !== '8px') fail(`primary button radius ${s.borderTopLeftRadius}, want 8px`)
    if (s.fontWeight !== '500') fail(`primary button weight ${s.fontWeight}, want 500`)
  }

  if (groups.includes('layout')) {
    const header = q('[data-testid=gallery-header]')?.firstElementChild
    const sidebar = q('[data-testid=gallery-sidebar]')?.firstElementChild
    const row = q('[data-testid=gallery-sidebar] [data-session-row]')
    const bubble = q('[data-testid=gallery-bubble]')
    const md = q('[data-testid=gallery-markdown]')
    facts.headerHeight = header?.getBoundingClientRect().height
    facts.sidebarWidth = sidebar?.getBoundingClientRect().width
    facts.rowHeight = row?.getBoundingClientRect().height
    if (!header || !near(header.getBoundingClientRect().height, 48)) fail(`header height ${facts.headerHeight}, want 48`)
    if (!sidebar || !near(sidebar.getBoundingClientRect().width, 260)) fail(`sidebar width ${facts.sidebarWidth}, want 260`)
    if (!row || !near(row.getBoundingClientRect().height, 36)) fail(`session row height ${facts.rowHeight}, want 36`)
    if (!bubble || getComputedStyle(bubble).borderTopLeftRadius !== '18px') fail(`user bubble radius ${bubble && getComputedStyle(bubble).borderTopLeftRadius}, want 18px`)
    if (!md || getComputedStyle(md).fontSize !== '15px') fail(`markdown font-size ${md && getComputedStyle(md).fontSize}, want 15px`)
    // ChatGPT-style: only the user's message has a bubble; the assistant reply sits on the page.
    const reply = q('[data-testid=gallery-agent-reply]')
    if (!reply) fail('gallery-agent-reply missing')
    else {
      const rs = getComputedStyle(reply)
      const bg = parse(rs.backgroundColor)
      if (bg && bg.a > 0) fail(`assistant reply should have no background, got ${rs.backgroundColor}`)
      if (parseFloat(rs.borderTopWidth) > 0) fail(`assistant reply should have no border, got ${rs.borderTopWidth}`)
      if (parseFloat(rs.paddingLeft) > 0) fail(`assistant reply should have no padding, got ${rs.paddingLeft}`)
    }
    // color-mix() packs compute to oklab()/color(), so only reject a fully transparent fill.
    const userBgRaw = bubble ? getComputedStyle(bubble).backgroundColor : ''
    const userBg = parse(userBgRaw)
    if (!bubble || /^(transparent|rgba\(0, 0, 0, 0\))$/.test(userBgRaw) || (userBg && userBg.a === 0)) fail(`user bubble should keep a background, got ${userBgRaw}`)
    // Neutral: one flat background for sidebar, header and body (ChatGPT-style).
    if (pack === 'neutral') {
      const want = mode === 'dark' ? 'rgb(15, 15, 17)' : 'rgb(252, 252, 252)'
      const appToolbar = q('[data-testid=gallery-app-card]')?.firstElementChild?.firstElementChild
      const codeSidebar = q('[data-testid=gallery-code-sidebar]')?.firstElementChild
      const appCard = q('[data-testid=gallery-app-card]')?.firstElementChild
      const appFrame = appCard?.querySelector('iframe')
      const surfaces = { body: document.body, header, sidebar, appToolbar, codeSidebar, appCard, appFrame }
      // App card outline must be the same hairline as other surfaces (not a white brand ring).
      const border = appCard && parse(getComputedStyle(appCard).borderTopColor)
      facts.appCardBorder = appCard && getComputedStyle(appCard).borderTopColor
      if (!border || border.a > 0.2) fail(`app card border should be a subtle hairline, got ${facts.appCardBorder}`)
      for (const [name, el] of Object.entries(surfaces)) {
        const bg = el && getComputedStyle(el).backgroundColor
        facts[`${name}Bg`] = bg
        if (bg !== want) fail(`neutral ${name} background ${bg}, want ${want}`)
      }
    }
    // Neutral user bubble: the one accent (indigo dark / lavender light), readable text.
    if (pack === 'neutral' && bubble) {
      const want = mode === 'dark' ? 'rgb(24, 26, 51)' : 'rgb(237, 229, 252)'
      const bs = getComputedStyle(bubble)
      facts.userBubbleBg = bs.backgroundColor
      if (bs.backgroundColor !== want) fail(`neutral user bubble ${bs.backgroundColor}, want ${want}`)
      const c = contrastOf(bubble)
      facts.userBubbleContrast = Number(c.toFixed(2))
      if (c < 7) fail(`user bubble text contrast ${c.toFixed(2)} < 7`)
    }
    // Row delete stays in the layout (reachable by touch), only faded until hover/focus.
    const trash = row && row.querySelector('[aria-label^="Delete"]')
    if (!trash || getComputedStyle(trash).display === 'none') fail('session row delete control must stay in the layout for touch')
    // Sidebar rows show only the title (no relative time).
    if (row && /\b(ago|just now)\b/.test(row.innerText || '')) fail(`session row should show only the title, got "${row.innerText}"`)
  }

  if (groups.includes('contrast')) {
    const legacy = q('[data-testid=gallery-legacy-primary]')
    if (!legacy) fail('gallery-legacy-primary missing')
    else {
      const c = contrastOf(legacy)
      facts.legacyPrimaryContrast = Number(c.toFixed(2))
      if (pack === 'neutral' && c < 4.5) fail(`converted primary button contrast ${c.toFixed(2)} < 4.5`)
    }
  }
  return { failures, facts }
}

const allFailures = []
try {
  let executablePath
  for (const path of [process.env.ASTONISH_BROWSER_EXECUTABLE, process.env.CHROME_PATH, '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/usr/bin/chromium', '/usr/bin/google-chrome'].filter(Boolean)) {
    try { await access(path, constants.X_OK); executablePath = path; break } catch {}
  }
  if (!executablePath) throw new Error('Installed Chromium/Chrome required; set ASTONISH_BROWSER_EXECUTABLE. No downloads/headless fallback allowed.')
  if (args.includes('--start-vite')) {
    let existing = false
    try { await fetch(base); existing = true } catch {}
    if (existing) throw new Error(`Port ${port} is occupied; use a free fixture port`)
    vite = spawn(process.execPath, ['node_modules/vite/bin/vite.js', '--host', '127.0.0.1', '--port', String(port), '--strictPort'], { cwd: `${root}web`, stdio: ['ignore', 'pipe', 'pipe'] })
    vite.stdout.on('data', d => { viteOutput += d }); vite.stderr.on('data', d => { viteOutput += d })
    await until(async () => { if (vite.exitCode !== null) throw new Error(viteOutput); try { return (await fetch(`${base}${fixture}`)).ok } catch { return false } }, `Vite not ready: ${viteOutput}`)
  }
  await mkdir(shotsDir, { recursive: true })
  profile = await mkdtemp(`${tmpdir()}/astonish-theme-ui-`)
  chrome = spawn(executablePath, ['--remote-debugging-port=0', `--user-data-dir=${profile}`, '--no-first-run', '--no-default-browser-check', '--window-size=1440,960', 'about:blank'], { stdio: ['ignore', 'ignore', 'pipe'] })
  let endpoint
  chrome.stderr.on('data', d => { const m = String(d).match(/DevTools listening on (ws:\/\/[^\s]+)/); if (m) endpoint = m[1] })
  await until(() => !!endpoint, 'Installed headed Chrome failed to expose CDP')
  const origin = endpoint.replace('ws:', 'http:').split('/devtools/')[0]
  let page
  await until(async () => { const targets = await (await fetch(`${origin}/json/list`)).json(); page = targets.find(t => t.type === 'page'); return !!page }, 'No Chrome page target')
  socket = new WebSocket(page.webSocketDebuggerUrl)
  await new Promise((resolve, reject) => { socket.addEventListener('open', resolve, { once: true }); socket.addEventListener('error', reject, { once: true }) })
  let nextId = 0
  const pending = new Map(), pageErrors = []
  socket.addEventListener('message', event => {
    const msg = JSON.parse(event.data)
    if (msg.method === 'Runtime.exceptionThrown') pageErrors.push(msg.params.exceptionDetails.exception?.description || msg.params.exceptionDetails.text)
    if (msg.id) { const h = pending.get(msg.id); pending.delete(msg.id); msg.error ? h.reject(new Error(JSON.stringify(msg.error))) : h.resolve(msg.result) }
  })
  const cdp = (method, params = {}) => new Promise((resolve, reject) => { const id = ++nextId; pending.set(id, { resolve, reject }); socket.send(JSON.stringify({ id, method, params })) })
  const evaluate = async expression => { const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true }); if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails)); return r.result.value }
  await cdp('Runtime.enable'); await cdp('Page.enable'); await cdp('Page.bringToFront')
  await cdp('Emulation.setDeviceMetricsOverride', { width: 1440, height: 960, deviceScaleFactor: 1, mobile: false })
  const groups = [...checks]
  for (const pack of packs) for (const mode of themes) {
    pageErrors.length = 0
    await cdp('Page.navigate', { url: `${base}${fixture}?pack=${encodeURIComponent(pack)}&mode=${encodeURIComponent(mode)}` })
    await until(() => evaluate(`!!document.querySelector('[data-testid=gallery-send]') && location.search.includes('pack=${pack}')`).catch(() => false), `Gallery failed to render for ${pack}/${mode}`)
    await evaluate('document.fonts ? document.fonts.ready.then(() => true) : true').catch(() => true)
    await delay(300)
    const result = await evaluate(`(${pageChecks.toString()})(${JSON.stringify(pack)}, ${JSON.stringify(mode)}, ${JSON.stringify(groups)})`)
    if (pageErrors.length) result.failures.push(`page errors: ${pageErrors.join(' | ').slice(0, 400)}`)
    const shot = await cdp('Page.captureScreenshot', { format: 'png' })
    const file = `${shotsDir}/${pack}-${mode}.png`
    await writeFile(file, Buffer.from(shot.data, 'base64'))
    if (result.failures.length) {
      allFailures.push(...result.failures.map(f => `${pack}/${mode}: ${f}`))
      console.log(`FAIL ${pack}/${mode} [${groups.join(',')}] ${JSON.stringify(result.facts)}`)
      for (const f of result.failures) console.log(`  - ${f}`)
    } else {
      console.log(`PASS ${pack}/${mode} [${groups.join(',')}] ${JSON.stringify(result.facts)} → ${file}`)
    }
  }
} catch (err) {
  allFailures.push(String(err?.stack || err))
  console.error(err)
} finally {
  try { socket?.close() } catch {}
  await stop(chrome)
  await stop(vite)
  if (profile) await rm(profile, { recursive: true, force: true }).catch(() => {})
}
if (allFailures.length) { console.error(`\n${allFailures.length} failure(s)`); process.exit(1) }
console.log(`\nAll ${packs.length * themes.length} pack/mode combinations passed. Screenshots: ${shotsDir}`)
