import test from 'node:test'
import assert from 'node:assert/strict'
import { isCurrentSessionAuthorization } from '../src/utils/sessionAuthorization.ts'

test('only the currently stored bearer token can trigger logout', () => {
  assert.equal(isCurrentSessionAuthorization('Bearer old', 'new'), false)
  assert.equal(isCurrentSessionAuthorization('Bearer new', 'new'), true)
  assert.equal(isCurrentSessionAuthorization('Bearer old', null), false)
  assert.equal(isCurrentSessionAuthorization(undefined, 'new'), false)
  assert.equal(isCurrentSessionAuthorization('Bearer ', ''), false)
})
