import test from 'node:test'
import assert from 'node:assert/strict'
import { membershipDraftOverrides } from '../src/utils/membershipDraft.ts'

test('lifetime draft cannot submit guest purchases, multiple units or activation', () => {
  const payload = {
    purchase_type: 'guest',
    min_purchase_quantity: 3,
    max_purchase_quantity: 9,
    is_active: true,
    ...membershipDraftOverrides('lifetime'),
  }
  assert.deepEqual(payload, {
    membership_plan: 'lifetime',
    purchase_type: 'member',
    min_purchase_quantity: 1,
    max_purchase_quantity: 1,
    is_active: false,
  })
})

test('ordinary product keeps its configured purchasing settings', () => {
  assert.deepEqual(membershipDraftOverrides('ordinary'), {})
})
