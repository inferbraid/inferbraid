// Driven only by TestNodeSDKSoak. Never print payloads, headers or SDK errors.
import OpenAI from 'openai'
import { createInterface } from 'node:readline'

const origin = new URL(process.argv[2])
if (origin.hostname !== '127.0.0.1' || origin.protocol !== 'http:') throw Error('Loopback required')
let tail = ''
const client = new OpenAI({
  fetch: async (...args) => {
    const response = await fetch(...args)
    if (!response.headers.get('content-type')?.includes('text/event-stream')) return response
    const body = response.body.pipeThrough(new TransformStream({
      transform(chunk, controller) {
        tail = (tail + Buffer.from(chunk).toString()).slice(-80)
        controller.enqueue(chunk)
      },
    }))
    return new Response(body, { headers: response.headers, status: response.status })
  }, baseURL: origin.origin + '/v1', apiKey: 'caller-only', maxRetries: 0, timeout: 10000 })
for await (const command of createInterface({ input: process.stdin })) {
  const [mode, sequence] = command.split(' ')
  tail = ''
  const result = { ok: false, abortMs: 0 }
  const controller = new AbortController()
  const timeout = setTimeout(() => controller.abort(), 10000)
  try {
    const { data, response } = await client.chat.completions.create({
      model: 'test', stream: mode !== 'json', messages: [{ role: 'user', content: command }],
    }, { signal: controller.signal }).withResponse()
    if (!/^[a-f0-9]{32}$/.test(response.headers.get('x-request-id'))) throw Error('Missing request ID')
    if (mode === 'json') {
      result.ok = data.choices[0].message.content === sequence
    } else {
      let text = ''
      let finished = false
      for await (const chunk of data) {
        const choice = chunk.choices[0]
        text += choice?.delta?.content ?? ''
        if (mode === 'cancel' && text === sequence) {
          result.abortMs = Date.now()
          controller.abort()
          result.ok = true
          break
        }
        if (choice?.finish_reason === 'stop') finished = true
      }
      if (mode === 'sse') result.ok = finished && text === sequence && tail.trimEnd().endsWith('data: [DONE]')
    }
  } catch {
    result.ok = false
  } finally {
    clearTimeout(timeout)
  }
  console.log(JSON.stringify(result))
}
