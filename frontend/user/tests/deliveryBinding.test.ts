import test from 'node:test'
import assert from 'node:assert/strict'
import { createDeliveryBindingAPI } from '../src/api/deliveryBindingClient.ts'

const challenge = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'
const issued = { bot_id: 123456, challenge, deep_link: 'https://t.me/Delivery_bot?start=' + challenge, expires_at: '2026-12-06T13:40:00Z' }

function fixture() {
  const calls: unknown[][] = []
  let next: unknown
  const api = createDeliveryBindingAPI({
    async get(...args) {
      calls.push(['GET', ...args])
      return { data: { status_code: 0, data: next } }
    },
    async post(...args) {
      calls.push(['POST', ...args])
      return { data: { status_code: 0, data: next } }
    },
  })
  return { api, calls, reply(value: unknown) { next = value } }
}

test('delivery identity status is server-authoritative', async () => {
  const f = fixture()
  f.reply({ telegram_user_id: 99, revocation_pending: false })
  assert.deepEqual(await f.api.status(), { telegram_user_id: 99, revocation_pending: false })
  f.reply({ telegram_user_id: 0 })
  await assert.rejects(f.api.status())
})

test('delivery challenge only accepts the exact Telegram deep link', async () => {
  const f = fixture()
  f.reply(issued)
  assert.deepEqual(await f.api.issue(), issued)
  for (const link of ['https://evil.example/Delivery_bot?start=' + challenge,
    'https://t.me/Delivery_bot?start=other', 'http://t.me/Delivery_bot?start=' + challenge]) {
    f.reply({ ...issued, deep_link: link })
    await assert.rejects(f.api.issue())
  }
})

test('delivery identity proposal and confirmation require scoped server results', async () => {
  const f = fixture()
  f.reply({ observed: true, telegram_user_id: 99 })
  assert.equal(await f.api.proposal(issued), 99)
  assert.deepEqual(f.calls.at(-1), ['POST', '/me/telegram-delivery/proposal',
    { bot_id: 123456, challenge }, { silentBusinessError: true }])
  f.reply({ ok: false })
  await assert.rejects(f.api.confirm(issued, 99))
  f.reply({ ok: true })
  await f.api.confirm(issued, 99)
  assert.deepEqual(f.calls.at(-1), ['POST', '/me/telegram-delivery/confirm',
    { bot_id: 123456, challenge, telegram_user_id: 99 }, { silentBusinessError: true }])
})
