import assert from 'node:assert/strict'
import test from 'node:test'

import { extractApiErrorMessage, getModelKind } from './mediaTesterClient.js'

test('getModelKind classifies muse-image, muse-video, and chat models', () => {
    assert.equal(getModelKind('muse-image'), 'image')
    assert.equal(getModelKind('muse/image'), 'image')
    assert.equal(getModelKind('muse-video'), 'video')
    assert.equal(getModelKind('muse/video'), 'video')
    assert.equal(getModelKind('muse-chat'), 'chat')
    assert.equal(getModelKind('deepseek-v4-flash'), 'chat')
})

test('extractApiErrorMessage parses structured and plain error bodies', async () => {
    const jsonRes = new Response(JSON.stringify({ error: { message: 'boom' } }), { status: 400 })
    assert.equal(await extractApiErrorMessage(jsonRes, 'fallback'), 'boom')

    const textRes = new Response('plain error text', { status: 502 })
    assert.equal(await extractApiErrorMessage(textRes, 'fallback'), 'plain error text')

    const emptyRes = new Response('', { status: 500 })
    assert.equal(await extractApiErrorMessage(emptyRes, 'fallback'), 'fallback')
})
