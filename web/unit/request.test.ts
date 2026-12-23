// What a request that went wrong is told to the person as (lib/api.ts).
import './resolve.mjs'

import { test, type TestContext } from 'node:test'
import assert from 'node:assert/strict'

const { ApiError, request } = await import('../src/lib/api.ts')

const unreachable = 'We could not reach the inn just now. Check your connection and try again.'

function answer(t: TestContext, response: () => Response | Promise<Response>) {
  t.mock.method(globalThis, 'fetch', async () => response())
}

async function failure(): Promise<{ status: number; message: string }> {
  try {
    await request('/api/anything')
  } catch (err) {
    assert.ok(err instanceof ApiError, `not an ApiError: ${err}`)
    return { status: err.status, message: err.message }
  }
  assert.fail('taken as an answer')
}

test("the inn's own sentence is what is shown", async (t) => {
  answer(t, () => Response.json({ error: 'that room is not available' }, { status: 409 }))
  assert.deepEqual(await failure(), { status: 409, message: 'that room is not available' })
  // A 503 of the inn's own keeps its words too.
  answer(t, () => Response.json({ error: 'payments are not set up' }, { status: 503 }))
  assert.equal((await failure()).message, 'payments are not set up')
})

// In the seconds a restart takes, the proxy answers a press with a bare 502.
// A guest holding a room or cancelling read "Request failed (502)."
test('a proxy answering for the inn is a connection to try again', async (t) => {
  for (const status of [502, 503, 504]) {
    answer(t, () => new Response('<html><h1>Bad Gateway</h1></html>', { status }))
    assert.deepEqual(await failure(), { status, message: unreachable })
    answer(t, () => new Response('', { status }))
    assert.deepEqual(await failure(), { status, message: unreachable })
  }
  answer(t, () => new Response('nope', { status: 500 }))
  assert.equal((await failure()).message, 'Something went wrong. Please try again.')
})

test('an answer that did not arrive whole is not an answer', async (t) => {
  const cut = () =>
    new Response(
      new ReadableStream({
        start(controller) {
          controller.enqueue(new TextEncoder().encode('{"code":'))
          controller.error(new TypeError('network error'))
        },
      }),
    )
  for (const response of [
    cut,
    () => new Response('{"code":'),
    () => new Response(''),
    // A hotel's network, asking its guest to sign in first.
    () => new Response('<html>Welcome to the Wi-Fi</html>'),
  ]) {
    answer(t, response)
    assert.deepEqual(await failure(), { status: 0, message: unreachable })
  }
})

test('done with nothing to say is done', async (t) => {
  for (const status of [201, 202, 204]) {
    answer(t, () => new Response(null, { status }))
    assert.equal(await request('/api/anything'), undefined)
  }
  answer(t, () => Response.json([]))
  assert.deepEqual(await request('/api/anything'), [])
})
