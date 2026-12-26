import OpenAI from 'openai'

const { INFERBRAID_BASE_URL: baseURL, INFERBRAID_KEY: apiKey, INFERBRAID_MODEL: model } = process.env
if (!baseURL || !apiKey || !model) throw Error('Set INFERBRAID_BASE_URL, INFERBRAID_KEY and INFERBRAID_MODEL')
const client = new OpenAI({ baseURL, apiKey, maxRetries: 0, timeout: 15000 })
const stream = process.argv.includes('--stream')
const controller = new AbortController()
let readingStream = false
try {
  const { data, response } = await client.chat.completions.create({
    model, stream, messages: [{ role: 'user', content: 'Hello' }],
  }, { signal: controller.signal }).withResponse()
  console.log(response.status, response.headers.get('x-request-id'))
  if (stream) {
    readingStream = true
    for await (const chunk of data) {
      if (chunk.choices?.[0]?.delta?.content && process.argv.includes('--cancel')) {
        controller.abort()
        break
      }
    }
  }
} catch (error) {
  if (readingStream) console.error('Stream interrupted. Discard the partial answer and check the request ID before retrying.')
  else if (error instanceof OpenAI.APIError) console.log(error.status, error.headers?.get('x-request-id'))
  else console.error('Check DNS, listener, TLS and proxy settings')
  process.exitCode = 1
}
