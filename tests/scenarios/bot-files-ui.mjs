#!/usr/bin/env node
// Live headed Chrome/CDP acceptance using Node built-ins. No downloaded browser or daemon mutation.
import { access, writeFile, mkdtemp, rm, readFile, stat } from 'node:fs/promises'
import { constants } from 'node:fs'
import { spawn, spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import assert from 'node:assert/strict'
import { tmpdir } from 'node:os'
import { createHash } from 'node:crypto'
const args = process.argv.slice(2)
const option = (name, fallback) => { const i = args.indexOf(name); return i < 0 ? fallback : args[i + 1] }
const port = Number(option('--port', '5178'))
const states = option('--states', 'closed,empty,loading,error,populated,preview,read-only,deleted').split(',')
const viewports = option('--viewports', '1440x900,390x844').split(',').map(value => { const [width, height] = value.split('x').map(Number); return { width, height } })
const themes = option('--themes', 'dark,light').split(',')
const brands = option('--brands', 'default,second').split(',')
const root = fileURLToPath(new URL('../../', import.meta.url))
const base = `http://127.0.0.1:${port}`
let vite, chrome, socket, profile
const contractPath = `${root}web/src/test/fixtures/bot-artifact-contract.json`
let viteOutput = ''
const evidence = []
const delay = ms => new Promise(resolve => setTimeout(resolve, ms))
async function until(fn, message) { const deadline = Date.now() + 30000; while (Date.now() < deadline) { if (await fn()) return; await delay(100) } throw new Error(message) }
async function stop(process) { if (process && process.exitCode === null) { const exited = new Promise(resolve => process.once('exit', resolve)); process.kill('SIGTERM'); await exited } }
try {
  if (args.includes('--live-evidence')) {
    assert(args.includes('--require-all-live-tests'), 'Live acceptance must reject skipped tests')
    for (const [path, source, name] of [
      [option('--docker-evidence', '/tmp/astonish-bot-save-first-docker-evidence.json'), 'pkg/daemon/bot_chat_tools_acceptance_test.go', 'TestBotChatNavigateScreenshotDockerAcceptance'],
      [option('--browser-evidence', '/tmp/astonish-bot-file-workspace-browser-evidence.json'), 'pkg/api/bot_file_workspace_browser_test.go', 'TestBotFileWorkspaceBrowserAcceptance']
    ]) {
      const receipt = JSON.parse(await readFile(path, 'utf8'))
      assert.equal(receipt.test, name)
      assert(Date.now() - Date.parse(receipt.at) < 15 * 60 * 1000 && Date.parse(receipt.at) <= Date.now(), 'Stale live evidence')
      assert.equal(receipt.source_sha256, createHash('sha256').update(await readFile(root + source)).digest('hex'), 'Evidence source changed')
      assert.equal(receipt.headed, true)
      if (name.includes('Docker')) { assert.equal(receipt.captures, 1); assert(receipt.next_model_withheld && receipt.chat_library_native_download && receipt.executor_teardown_restore) }
      assert.equal(receipt.passed, true, 'Live test did not record a passing outcome')
      // Also reject a current test wrapper around stale production code or a stale built UI.
      for (const dependency of ['pkg/daemon/bot_browser_image_capture_test.go', 'pkg/tools/browser_observe.go', 'pkg/launcher/bot_generated_artifacts.go', 'pkg/api/bot_file_handlers.go', 'web/src/components/StudioChat.tsx', 'web/src/components/bots/BotWorkspace.tsx']) {
        assert((await stat(root + dependency)).mtimeMs <= Date.parse(receipt.at), `Live evidence predates ${dependency}`)
      }
      if (!name.includes('Docker')) { assert.deepEqual(receipt.scopes, ['personal', 'team']); assert(receipt.native_download && receipt.reload) }
      evidence.push(receipt)
    }
    args.push('--fixture', '--start-vite', '--artifact-events')
  }
  assert(args.includes('--fixture'), 'This isolated acceptance requires --fixture')
  if (args.includes('--artifact-events')) {
    const generated = spawnSync('go', ['test', '-json', './pkg/api', '-run', '^TestBotArtifactStudioFixtureContract$', '-count=1'], { cwd: root, env: { ...process.env, ASTONISH_ARTIFACT_STUDIO_FIXTURE: contractPath }, encoding: 'utf8', timeout: 120000, maxBuffer: 10 * 1024 * 1024 })
    assert.equal(generated.status, 0, generated.stderr + generated.stdout)
    const events = generated.stdout.split('\n').filter(line => line.startsWith('{')).map(line => JSON.parse(line))
    assert(events.some(e => e.Action === 'pass' && e.Test === 'TestBotArtifactStudioFixtureContract'), 'Exact Go fixture root did not pass')
    const contract = JSON.parse(await readFile(contractPath, 'utf8'))
    assert.equal(contract.event_type, 'bot_artifact_ready_v1'); assert(!JSON.stringify(contract).includes('content_ref'))
  }
  let executablePath
  for (const path of [process.env.ASTONISH_BROWSER_EXECUTABLE, process.env.CHROME_PATH, '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/usr/bin/chromium', '/usr/bin/google-chrome'].filter(Boolean)) {
    try { await access(path, constants.X_OK); executablePath = path; break } catch {}
  }
  assert(executablePath, 'Installed Chromium/Chrome required; configure ASTONISH_BROWSER_EXECUTABLE. No downloads/headless fallback allowed.')
  if (args.includes('--start-vite')) {
    let existing = false
    try { await fetch(base); existing = true } catch {}
    assert(!existing, `Port ${port} is occupied; use a free fixture port`)
    vite = spawn(process.execPath, ['node_modules/vite/bin/vite.js', '--host', '127.0.0.1', '--port', String(port), '--strictPort'], { cwd: `${root}web`, stdio: ['ignore', 'pipe', 'pipe'] })
    vite.stdout.on('data', data => { viteOutput += data }); vite.stderr.on('data', data => { viteOutput += data })
    await until(async () => { if (vite.exitCode !== null) throw new Error(viteOutput); try { return (await fetch(`${base}/src/test/fixtures/bot-files-workspace.html`)).ok } catch { return false } }, `Vite not ready: ${viteOutput}`)
  }
  profile = await mkdtemp(`${tmpdir()}/astonish-files-ui-`)
  chrome = spawn(executablePath, ['--remote-debugging-port=0', `--user-data-dir=${profile}`, '--no-first-run', '--no-default-browser-check', 'about:blank'], { stdio: ['ignore', 'ignore', 'pipe'] })
  let endpoint
  chrome.stderr.on('data', data => { const match = String(data).match(/DevTools listening on (ws:\/\/[^\s]+)/); if (match) endpoint = match[1] })
  await until(() => !!endpoint, 'Installed headed Chrome failed to expose CDP')
  const origin = endpoint.replace('ws:', 'http:').split('/devtools/')[0]
  const targets = await (await fetch(`${origin}/json/list`)).json()
  socket = new WebSocket(targets.find(target => target.type === 'page').webSocketDebuggerUrl)
  await new Promise((resolve, reject) => { socket.addEventListener('open', resolve, { once: true }); socket.addEventListener('error', reject, { once: true }) })
  let nextId = 0
  const pending = new Map(), errors = []
  socket.addEventListener('message', event => { const message = JSON.parse(event.data); if (message.method === 'Runtime.exceptionThrown') errors.push(message.params.exceptionDetails.text); if (message.id) { const handlers = pending.get(message.id); pending.delete(message.id); message.error ? handlers.reject(new Error(JSON.stringify(message.error))) : handlers.resolve(message.result) } })
  const cdp = (method, params = {}) => new Promise((resolve, reject) => { const id = ++nextId; pending.set(id, { resolve, reject }); socket.send(JSON.stringify({ id, method, params })) })
  const evaluate = async expression => { const result = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true }); if (result.exceptionDetails) throw new Error(JSON.stringify(result.exceptionDetails)); return result.result.value }
  const click = async selector => { assert(await evaluate(`!!document.querySelector(${JSON.stringify(selector)})`), `Missing ${selector}`); await evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`); await delay(30) }
  const escape = async () => { await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 }); await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 }); await delay(30) }
  // Keep the inspected headed tab focused across navigations. CDP can acknowledge
  // key dispatch on an unfocused macOS window without delivering a DOM key event.
  await cdp('Runtime.enable'); await cdp('Page.enable'); await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
  await cdp('Page.bringToFront')
  for (const viewport of viewports) for (const theme of themes) for (const brand of brands) for (const state of states) {
    assert(['closed', 'empty', 'loading', 'error', 'populated', 'preview', 'read-only', 'deleted'].includes(state), `Unknown state ${state}`)
    await cdp('Emulation.setDeviceMetricsOverride', { ...viewport, deviceScaleFactor: 1, mobile: false })
    await cdp('Page.navigate', { url: `${base}/src/test/fixtures/bot-files-workspace.html?state=${state}&theme=${theme}` })
    await until(() => evaluate(`!!document.querySelector('[aria-label="Watcher files"]') && location.search.includes('state=${state}')`), 'Fixture failed to render')
    if (brand === 'second') await evaluate(`document.documentElement.style.setProperty('--primary', '210 80% 45%')`)
    const geometry = await evaluate(`(() => { const t=document.querySelector('[aria-label="Watcher files"]'); return {height:t.getBoundingClientRect().height,topHeight:t.parentElement.getBoundingClientRect().height,width:t.getBoundingClientRect().width,expanded:t.getAttribute('aria-expanded')} })()`)
    assert.equal(geometry.height, 40); assert.equal(geometry.topHeight, 56); assert(geometry.width <= 360); assert.equal(geometry.expanded, 'false')
    assert(!(await evaluate(`/Details|Database-backed Configuration|Memory & charter|Show hidden|Execution setup/.test(document.body.innerText)`)))
    if (state !== 'closed') {
      await click('[aria-label="Watcher files"]')
      const pane = await evaluate(`(() => {const p=document.querySelector('aside');const r=p.getBoundingClientRect();return {width:r.width,x:r.x,y:r.y,bottom:r.bottom,role:p.getAttribute('role'),modal:p.getAttribute('aria-modal'),text:p.innerText}})()`)
      assert.equal(pane.width, viewport.width < 768 ? viewport.width : 320)
      assert(pane.x >= 0 && pane.y >= 0 && pane.bottom <= viewport.height)
      assert.equal(pane.role, viewport.width < 768 ? 'dialog' : 'complementary')
      if (viewport.width < 768) {
        assert.equal(pane.modal, 'true')
        assert(await evaluate(`!!document.querySelector('textarea').closest('[inert]') && !!document.querySelector('[aria-label="Watcher files"]').closest('[inert]')`))
        await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9, modifiers: 8 })
        await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9, modifiers: 8 })
        assert(await evaluate(`!!document.activeElement.closest('aside')`), 'Mobile focus must stay in sheet')
      }
      if (state === 'empty') assert(pane.text.includes('No files yet'))
      if (state === 'loading') { assert(pane.text.includes('Loading files')); assert(!pane.text.includes('No files yet')) }
      if (state === 'error') {
        assert(await evaluate(`document.querySelector('[title="generated/run-one/capture.png"]').disabled`))
        await evaluate(`Array.from(document.querySelectorAll('aside button')).find(b=>b.innerText==='Retry').click()`); await delay(30)
        assert(!(await evaluate(`document.querySelector('[title="generated/run-one/capture.png"]').disabled`)))
      }
      if (state === 'deleted') { assert(pane.text.includes('Files unavailable')); assert.equal(await evaluate(`document.querySelectorAll('aside [title]').length`), 0) }
      if (state === 'read-only') assert(pane.text.includes('Read-only'))
      if (['populated', 'preview', 'read-only'].includes(state)) {
        await click('[title="generated/run-one/capture.png"]')
        assert(await evaluate(`!!document.querySelector('[aria-label="Preview capture.png"]')`))
        if (viewport.width >= 768) await evaluate(`document.querySelector('textarea').focus()`)
        await escape()
        await until(() => evaluate(`!document.querySelector('[aria-label="Preview capture.png"]')`), 'Escape must return to list')
        assert(await evaluate(`!!document.querySelector('[title="generated/run-two/capture.png"]')`))
      }
      await evaluate(`document.querySelector('[aria-label="Close files"]').focus()`); await escape()
      assert(await evaluate(`!document.querySelector('aside') && document.activeElement.getAttribute('aria-label')==='Watcher files'`))
      assert(await evaluate(`!document.querySelector('textarea').closest('[inert]')`))
    }
    evidence.push({ state, viewport, theme, brand, geometry, passed: true })
    console.log(`PASS ${state} ${viewport.width}x${viewport.height} ${theme}`)
  }
  if (args.includes('--artifact-events')) {
    for (const viewport of viewports) for (const theme of themes) for (const brand of brands) {
      await cdp('Emulation.setDeviceMetricsOverride', { ...viewport, deviceScaleFactor: 1, mobile: false })
      const fixtureURL = `${base}/src/test/fixtures/bot-files-workspace.html?artifact-events=1&theme=${theme}`
      await cdp('Page.navigate', { url: fixtureURL })
      await until(() => evaluate(`!!window.artifactFixture && !!document.querySelector('[aria-label="Watcher files"]')`), 'Artifact fixture unavailable')
      if (brand === 'second') await evaluate(`document.documentElement.style.setProperty('--primary', '210 80% 45%')`)
      await evaluate(`window.artifactFixture.ready()`)
      const selector = '[data-artifact-id="55555555-5555-4555-8555-555555555555"]'
      await until(() => evaluate(`!!document.querySelector('${selector} img')?.naturalWidth`), 'Ready image must appear before final text')
      assert(!(await evaluate(`document.body.innerText.includes('Final Employee answer')`)))
      assert.equal(await evaluate(`document.querySelectorAll('${selector}').length`), 1, 'Duplicate ready delivery')
      const digest = async scope => evaluate(`(async () => {const image=document.querySelector('${scope} ${selector} img');const bytes=await (await fetch(image.src)).arrayBuffer();return Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),c=>c.toString(16).padStart(2,'0')).join('')})()`)
      const chatSHA = await digest('')
      assert.equal(chatSHA, await evaluate('window.artifactFixture.expected.sha256'))
      await click('[aria-label="Watcher files"]')
      await until(() => evaluate(`!!document.querySelector('aside [title="generated/run-one/capture.png"]')`), 'Registry list unavailable')
      await click('aside [title="generated/run-one/capture.png"]')
      await until(() => evaluate(`!!document.querySelector('aside ${selector} img')?.naturalWidth`), 'Library image unavailable')
      assert.equal(await digest('aside'), chatSHA, 'Chat/library must display exact same bytes')
      // Exercise each surface native ticket action and capture destination without downloading a host file.
      await evaluate(`window.downloadDestinations=[];HTMLAnchorElement.prototype.click=function(){window.downloadDestinations.push(this.href)}`)
      await evaluate(`Array.from(document.querySelectorAll('${selector} button')).forEach(b=>b.click())`)
      await until(() => evaluate('window.downloadDestinations.length === 2'), 'Both download actions must resolve')
      const destinations = await evaluate('window.downloadDestinations')
      assert.equal(destinations[0], destinations[1]); assert(destinations[0].includes('/artifacts/55555555-5555-4555-8555-555555555555/download'))
      await evaluate('window.artifactFixture.review()')
      await until(() => evaluate(`!!document.querySelector('aside [title="generated/run-one/capture.png"]') && !document.querySelector('aside')?.innerText.includes('Loading files')`), 'Review refresh unavailable')
      await click('aside [title="generated/run-one/capture.png"]')
      await until(() => evaluate(`document.querySelector('aside')?.innerText.includes('Review failed')`), 'Failed review must retain ready file')
      await evaluate('window.artifactFixture.revision()')
      await until(() => evaluate(`!!document.querySelector('[data-artifact-id="66666666-6666-4666-8666-666666666666"] img')?.naturalWidth`), 'Independent revision unavailable')
      assert(!(await evaluate(`document.body.innerText.includes('Final Employee answer')`)))
      if (args.includes('--restore')) {
        await cdp('Page.navigate', { url: fixtureURL + '&restore=1' })
        await until(() => evaluate(`!!document.querySelector('${selector} img')?.naturalWidth`), 'Restore ready preview unavailable')
        assert.equal(await digest(''), chatSHA, 'Restore must retain original immutable bytes')
        assert(!(await evaluate(`document.body.innerText.includes('Final Employee answer')`)))
        await click('[aria-label="Watcher files"]')
        await until(() => evaluate(`!!document.querySelector('aside [title="generated/run-one/capture.png"]')`), 'Restored registry unavailable')
        await click('aside [title="generated/run-one/capture.png"]')
        await until(() => evaluate(`!!document.querySelector('aside ${selector} img')?.naturalWidth`), 'Restored library preview unavailable')
        assert.equal(await digest('aside'), chatSHA)
      }
      await evaluate('window.artifactFixture.final()')
       await until(() => evaluate(`!!document.querySelector('[data-testid="message-area"] ${selector} img')?.naturalWidth`), 'Accepted floating thumbnail must appear before any later provider response')
       const checkThumbnail = async () => {
         assert.equal(await evaluate(`document.querySelectorAll('[data-testid="message-area"] ${selector}').length`), 1, 'One canonical accepted thumbnail')
         assert(await evaluate(`document.querySelector('[data-publication-id]')?.nextElementSibling?.querySelector('[data-testid="agent-message-bubble"]')?.innerText.includes('I captured the page so you can review its layout.')`), 'Employee summary must follow floating thumbnail in a separate text bubble')
         const compact = await evaluate(`(() => {const a=document.querySelector('[data-testid="message-area"] ${selector}');const image=a.querySelector('img');const r=image.getBoundingClientRect();const button=image.closest('button');const b=button.getBoundingClientRect();const style=getComputedStyle(button);return {width:r.width,height:r.height,buttonWidth:b.width,buttonHeight:b.height,naturalRatio:image.naturalWidth/image.naturalHeight,text:a.innerText,bubble:!!image.closest('[data-testid="agent-message-bubble"]'),border:style.borderWidth,background:style.backgroundColor,padding:style.padding}})()`)
         assert(!compact.bubble, 'Image must not have an enclosing assistant bubble')
         assert.equal(compact.border, '0px'); assert.equal(compact.background, 'rgba(0, 0, 0, 0)'); assert.equal(compact.padding, '0px')
         assert(Math.abs(compact.width - compact.buttonWidth) < 1 && Math.abs(compact.height - compact.buttonHeight) < 1, 'No empty letterbox padding')
         assert(Math.abs(compact.width / compact.height - compact.naturalRatio) < 0.01, 'Natural image aspect ratio retained')
         assert(compact.width <= 240 && compact.height <= 192, 'Thumbnail must stay compact')
         assert(!/bytes|Review|generated/.test(compact.text), 'No metadata chrome on accepted thumbnail')
         assert(await evaluate(`document.querySelector('[data-testid="message-area"]').innerText.includes('Independent Employee observation')`), 'Independent Employee text retained')
         assert.equal(await digest('[data-testid="message-area"]'), chatSHA)
         const controls = await evaluate(`(() => {const delivery=document.querySelector('[data-publication-id]');const text=delivery.nextElementSibling;return {imageControls:delivery.querySelectorAll('[title="Copy"], [title="Show raw markdown"]').length,textControls:text.querySelectorAll('[title="Copy"], [title="Show raw markdown"]').length}})()`)
         assert.equal(controls.imageControls, 0); assert.equal(controls.textControls, 2)
         await evaluate(`Object.defineProperty(navigator, 'clipboard', {configurable:true,value:{writeText:async text=>{window.copiedSummary=text}}});document.querySelector('[data-publication-id]').nextElementSibling.querySelector('[title="Copy"]').click()`)
         assert.equal(await evaluate('window.copiedSummary'), 'I captured the page so you can review its layout.')
         await evaluate(`document.querySelector('[data-publication-id]').nextElementSibling.querySelector('[title="Show raw markdown"]').click()`)
         assert(await evaluate(`document.querySelector('[data-publication-id]').nextElementSibling.querySelector('pre')?.innerText.includes('I captured the page so you can review its layout.')`))
         await evaluate(`document.querySelector('[data-publication-id]').nextElementSibling.querySelector('[title="Show formatted"]').click()`)
       }
       await checkThumbnail()
       await click('[aria-label="Close files"]')
       await click('[data-testid="message-area"] [aria-label="Open image Capture"]')
       await until(() => evaluate(`!!document.querySelector('[role="dialog"] [aria-label="Download image"]')`), 'Shared image download combobox unavailable')
       assert.equal(await evaluate(`document.querySelector('[role="dialog"] img').src === document.querySelector('[data-testid="message-area"] ${selector} img').src`), true)
       await evaluate(`window.downloadDestinations=[];HTMLAnchorElement.prototype.click=function(){window.downloadDestinations.push(this.href)}`)
       await evaluate(`(() => {const s=document.querySelector('[role="dialog"] select');s.value='original';s.dispatchEvent(new Event('change',{bubbles:true}))})()`)
       await until(() => evaluate('window.downloadDestinations.length === 1'), 'Accepted original native ticket unavailable')
       assert((await evaluate('window.downloadDestinations[0]')).includes('/reports/1/artifacts/55555555-5555-4555-8555-555555555555/download'))
       assert.equal(await evaluate(`(async()=>{const bytes=await(await fetch(window.downloadDestinations[0])).arrayBuffer();return Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),c=>c.toString(16).padStart(2,'0')).join('')})()`), chatSHA, 'Original download retains full bytes')
       await escape()
       await until(() => evaluate(`!document.querySelector('[role="dialog"] [aria-label="Download image"]')`), 'Escape closes shared image dialog')
       await evaluate('window.artifactFixture.next()')
       await until(() => evaluate(`document.body.innerText.includes('Next question')`), 'Subsequent user message unavailable')
       assert(await evaluate(`(() => {const a=document.querySelector('[data-publication-id]');const u=Array.from(document.querySelectorAll('.chat-bubble-user')).find(x=>x.innerText.includes('Next question'));return !!(a.compareDocumentPosition(u)&Node.DOCUMENT_POSITION_FOLLOWING)})()`), 'Later user bubble remains after image')
       if (args.includes('--restore')) {
         await cdp('Page.navigate', { url: fixtureURL + '&restore=1&accepted=1' })
         await until(() => evaluate(`!!document.querySelector('[data-testid="message-area"] ${selector} img')?.naturalWidth`), 'Restored accepted thumbnail unavailable')
         await checkThumbnail()
         assert(await evaluate(`document.body.innerText.includes('Next question')`))
       }
       evidence.push({ artifactEvents: true, restore: args.includes('--restore'), viewport, theme, brand, chatSHA, destinations, passed: true })
      console.log(`PASS ready/duplicate/review/revision/restore ${viewport.width}x${viewport.height} ${theme}`)
    }
  }
  assert.deepEqual(errors, [], 'Browser page errors')
  const path = option('--evidence', '/tmp/astonish-bot-files-ui-evidence.json')
  await writeFile(path, JSON.stringify({ executablePath, headed: true, url: base, checks: evidence }, null, 2))
  console.log(`Live browser acceptance passed: ${evidence.length} cases; evidence ${path}`)
} catch (error) { console.error(error); process.exitCode = 1 }
finally { socket?.close(); await stop(chrome); await stop(vite); if (profile) await rm(profile, { recursive: true, force: true }); if (args.includes('--artifact-events')) await rm(contractPath, { force: true }) }
