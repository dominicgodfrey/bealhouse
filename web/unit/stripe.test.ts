import assert from 'node:assert/strict'
import { test } from 'node:test'

import './resolve.mjs'

const { alreadyTaken } = await import('../src/lib/stripe.ts')

// What a card form is told, and whether the money has moved.

type Asked = Parameters<typeof alreadyTaken>[0]
type Failed = Parameters<typeof alreadyTaken>[2]

let asked = 0
const says = (status: string) =>
  ({
    retrievePaymentIntent: async () => {
      asked += 1
      return { paymentIntent: { status } }
    },
  }) as unknown as Asked

test('a payment already through is not a refusal, however it is reported', async () => {
  const again = { type: 'invalid_request_error', payment_intent: { status: 'succeeded' } } as Failed
  assert.equal(await alreadyTaken(says('requires_payment_method'), 'secret', again), true)
  // The connection went, so the error says nothing about the payment.
  assert.equal(await alreadyTaken(says('succeeded'), 'secret', { type: 'api_connection_error' }), true)
  assert.equal(await alreadyTaken(says('succeeded'), 'secret'), true)
})

test('a refusal stays a refusal', async () => {
  asked = 0
  const declined = { type: 'card_error', payment_intent: { status: 'requires_payment_method' } } as Failed
  assert.equal(await alreadyTaken(says('succeeded'), 'secret', declined), false)
  assert.equal(await alreadyTaken(says('succeeded'), 'secret', { type: 'validation_error' }), false)
  assert.equal(asked, 0)
  assert.equal(await alreadyTaken(says('requires_payment_method'), 'secret', { type: 'api_error' }), false)
})

test('when it cannot be found out, the error stands', async () => {
  const down = { retrievePaymentIntent: async () => Promise.reject(new Error('Failed to fetch')) } as unknown as Asked
  const unknown = { retrievePaymentIntent: async () => ({ error: { type: 'api_connection_error' } }) } as unknown as Asked
  assert.equal(await alreadyTaken(down, 'secret'), false)
  assert.equal(await alreadyTaken(unknown, 'secret'), false)
})
