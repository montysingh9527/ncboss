import test from 'node:test'
import assert from 'node:assert/strict'
import { preferredPaymentChannelId, sortPaymentChannels } from '../src/utils/paymentChannelPreference.ts'

const channels = [
  { id: 1, channel_type: 'paypal' },
  { id: 2, channel_type: 'wxpay' },
  { id: 3, channel_type: 'usdt-trc20' },
  { id: 4, channel_type: 'alipay' },
  { id: 5, channel_type: 'gcash' },
  { id: 6, channel_type: 'unknown' },
  { id: 7, channel_type: 'epusdt' },
]
const ids = (list: typeof channels) => list.map(channel => channel.id)
const options = { required: true, disabled: () => false }

test('Chinese locales prefer Alipay, WeChat and USDT; input order stays intact', () => {
  assert.deepEqual(ids(sortPaymentChannels(channels, 'zh-CN')), [2, 3, 4, 7, 1, 5, 6])
  assert.deepEqual(ids(sortPaymentChannels(channels, 'zh-TW')), [2, 3, 4, 7, 1, 5, 6])
  assert.deepEqual(ids(channels), [1, 2, 3, 4, 5, 6, 7])
})

test('English prefers available overseas channels and does not invent gateways', () => {
  assert.deepEqual(ids(sortPaymentChannels(channels, 'en-US')), [1, 5, 6, 2, 3, 4, 7])
  const withoutGCash = channels.filter(channel => channel.id !== 5)
  assert.equal(preferredPaymentChannelId(sortPaymentChannels(withoutGCash, 'en-US'), null, options), 1)
  assert.deepEqual(ids(sortPaymentChannels(channels, 'other')), ids(channels))
})

test('English groups other enabled channels ahead of WeChat, Alipay and USDT', () => {
  const extra = [...channels, { id: 8, channel_type: 'maya' }, { id: 9, channel_type: 'stripe' }]
  assert.deepEqual(ids(sortPaymentChannels(extra, 'en-US')), [1, 5, 6, 8, 9, 2, 3, 4, 7])
})

test('manual selection is retained until language changes or the channel is unavailable', () => {
  const ranked = sortPaymentChannels(channels, 'zh-CN')
  assert.equal(preferredPaymentChannelId(ranked, 1, options), 1)
  assert.equal(preferredPaymentChannelId(ranked, 1, { ...options, reset: true }), 2)
  assert.equal(preferredPaymentChannelId(ranked, 2, { ...options, disabled: channel => channel.id === 2 }), 3)
})

test('wallet-only and all-unavailable cases do not select an online channel', () => {
  assert.equal(preferredPaymentChannelId(channels, 1, { ...options, required: false }), null)
  assert.equal(preferredPaymentChannelId(channels, 1, { ...options, disabled: () => true }), null)
  assert.equal(preferredPaymentChannelId([], null, options), null)
})

test('active payment selection is locked even when locale or eligibility changes', () => {
  assert.equal(preferredPaymentChannelId([], 1, { ...options, reset: true, locked: true }), 1)
})

test('invalid channel IDs are not selected', () => {
  assert.equal(preferredPaymentChannelId([{ id: 0 }, { id: 'bad' }, { id: -1 }, { id: 2.5 }, { id: '8' }], null, options), 8)
})

test('admin sorting inside each group is preserved for both languages', () => {
  const reordered = [...channels].reverse()
  assert.deepEqual(ids(sortPaymentChannels(reordered, 'zh-CN')), [7, 4, 3, 2, 6, 5, 1])
  assert.deepEqual(ids(sortPaymentChannels(reordered, 'en-US')), [6, 5, 1, 7, 4, 3, 2])
})
