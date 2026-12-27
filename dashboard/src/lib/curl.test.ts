/// <reference types="node" />
import { execFileSync } from 'node:child_process'
import { expect, it } from 'vitest'
import { buildConnectSnippet } from './codeSnippets'
import { buildCurlCommand } from './dataPlane'

const literal = "demo'$CALLER_API_KEY"
const baseUrl = 'http://gateway.example.test/$CALLER_API_KEY'

it.each(['playground', 'connect'])('expands only the fixed authorization variable for %s', source => {
  const command = source === 'connect'
    ? buildConnectSnippet('curl', { model: literal, baseUrl, operationId: 'openai.chat' })
    : buildCurlCommand({ model: literal, baseUrl, apiKey: 'fake-private', headers: { 'X-Example': literal } })
  expect(command).not.toContain('fake-private')
  const args = execFileSync('/bin/sh', ['-c', `curl() { printf '%s\\0' "$@"; }\n${command}`], {
    env: { CALLER_API_KEY: 'fake example' }, encoding: 'utf8',
  }).split('\0')
  expect(args).toContain('Authorization: Bearer fake example')
  expect(args).toContain(baseUrl + '/v1/chat/completions')
  expect(JSON.parse(args[args.indexOf('-d') + 1]).model).toBe(literal)
  if (source === 'playground') expect(args).toContain('X-Example: ' + literal)
})
