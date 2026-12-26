// Isolated merged Core drill. Run from a fresh private installation.
import assert from 'node:assert/strict'
import { spawn, execFileSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { cpSync, mkdirSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { resolve } from 'node:path'
import { setTimeout as sleep } from 'node:timers/promises'
import OpenAI from 'openai'

process.umask(0o077)
function binary(version) {
  const file = resolve('inferbraid-' + version + '-linux-amd64')
  assert.equal(execFileSync(file, ['version'], { encoding: 'utf8' }).trim(), version)
  return file
}
const rc = binary('v1.0.0-rc.1')
const beta = binary('v0.1.0-beta.2')
mkdirSync('state')
const token = randomBytes(32).toString('hex')
const key = randomBytes(32).toString('hex')
writeFileSync('state/admin', token)
const calls = []
let fault = false
const mock = createServer(async (req, res) => {
  let body = ''
  for await (const chunk of req) body += chunk
  const { model } = JSON.parse(body)
  calls.push(model)
  res.setHeader('Content-Type', 'application/json')
  if (fault && model === 'B') {
    res.writeHead(503).end(JSON.stringify({ error: { message: 'synthetic outage' } }))
    return
  }
  res.end(JSON.stringify({ id: 'chatcmpl-local', created: 1, object: 'chat.completion', model,
    choices: [{ index: 0, message: { role: 'assistant', content: model }, finish_reason: 'stop' }] }))
})
const local = '127.0.0.1'
mock.listen(18081, local)
await once(mock, 'listening')
const sdk = new OpenAI({ baseURL: 'http://127.0.0.1:18080/v1', apiKey: key, maxRetries: 0, timeout: 5000 })
async function chat(expected) {
  const before = calls.length
  const result = await sdk.chat.completions.create({
    model: 'demo', messages: [{ role: 'user', content: 'Hello' }],
  }).withResponse().catch(error => {
    if (!fault || !(error instanceof OpenAI.APIError) || !(error.status >= 500)) throw error
    return { response: error }
  })
  assert.deepEqual(calls.slice(before), [expected])
  if (fault) assert.equal(result.response.status, 503)
  else {
    assert.equal(result.response.status, 200)
    assert.equal(result.data.choices[0].message.content, expected)
  }
  console.log('SDK', result.response.status, expected, 'calls=1')
}
async function admin(path, body, method = 'POST', revision) {
  const response = await fetch('http://127.0.0.1:19090/admin/v1/' + path, {
    method: body ? method : 'GET', signal: AbortSignal.timeout(5000),
    headers: { ...(revision ? { 'If-Match': revision } : {}), Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  assert.ok(response.ok, path + ' HTTP ' + response.status)
  return response.json()
}
async function admitted(revision) {
  for (let i = 0; i < 150; i++) {
    const status = await admin('status')
    if (status.admitted && status.appliedRevision === revision && status.committedRevision === revision) {
      console.log('admitted', revision)
      return
    }
    await sleep(100)
  }
  throw Error('Admission timeout')
}
async function put(kind, path, name, body, revision) {
  const draft = await admin('namespaces/default/' + path + name, body, 'PUT', revision)
  return { namespace: 'default', kind, name, revision: draft.meta.revision }
}
async function publish(requestId, selections, baseRevision) {
  const input = { baseRevision, requestId, releaseGroup: 'default', selections }
  const { previewRef } = await admin('releases/preview', input)
  const { candidateRevision } = await admin('releases', { ...input, previewRef })
  assert.ok(candidateRevision)
  await admitted(candidateRevision)
  return candidateRevision
}
async function configure(change) {
  const protocol = { active: 'openai-chat@builtin' }
  const entry = await put('Entry', 'entries/', 'chat', {
    releaseGroup: 'default', listener: 'data', host: local, pathPrefix: '/', matchMode: 'by_model',
    protocol, primaryAuth: { active: 'api-key@builtin', config: { keys: { [key]: 'demo' } } },
  })
  const route = (pool, revision) => put('ModelRoute', 'entries/chat/routes/', 'demo', {
    model: 'demo', operationId: 'openai.chat', targets: [{ pool, weight: 100 }],
  }, revision)
  const pool = name => put('BackendPool', 'pools/', name, {
    kind: 'self_hosted', protocol, upstreamModel: name.toUpperCase(), upstreamAuth: 'none',
    capabilities: { operation: 'openai.chat', streaming: 'true' },
    staticEndpoints: [{ id: name, generation: '1', address: 'http://127.0.0.1:18081', selectable: true }],
  })
  const fixed = [entry, await pool('a'), await pool('b')]
  const first = await route('a')
  const a = await publish('initial', [...fixed, first])
  await chat('A')
  if (!change) return a
  const next = await route('b', first.revision)
  await chat('A')
  const b = await publish('switch', [...fixed, next], a)
  assert.notEqual(a, b)
  await chat('B')
  fault = true
  await chat('B')
  const restored = await publish('restore', [...fixed, await route('a', next.revision)], b)
  assert.ok(restored !== a && restored !== b)
  fault = false
  await chat('A')
}
async function run(file, dir, action) {
  console.log(dir)
  const child = spawn(file, ['serve', '--allow-loopback', '--admin-token-file', 'state/admin',
    '--listen', local + ':18080', '--admin-listen', local + ':19090',
    '--store', 'sqlite://' + resolve('state', dir, 'core.db')], { stdio: 'ignore' })
  const closed = once(child, 'close')
  try {
    for (let i = 0; ; i++) {
      assert.equal(child.exitCode, null, 'Core exited during startup')
      try { await admin('status'); break } catch (error) { if (i >= 100) throw error }
      await sleep(100)
    }
    return await action()
  } finally {
    child.kill('SIGTERM')
    assert.equal((await closed)[0], 0, 'Unclean shutdown')
  }
}
try {
  mkdirSync('state/clean')
  await run(rc, 'clean', () => configure(true))
  mkdirSync('state/source')
  const revision = await run(beta, 'source', () => configure(false))
  for (const [file, dir] of [[rc, 'upgrade'], [beta, 'fallback']]) {
    cpSync('state/source', 'state/' + dir, { recursive: true })
    await run(file, dir, async () => { await admitted(revision); await chat('A') })
  }
  console.log('PASS')
} finally {
  mock.close()
}
