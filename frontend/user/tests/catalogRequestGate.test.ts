import test from 'node:test'
import assert from 'node:assert/strict'
import { createCatalogRequestGate, parseCatalogPage } from '../src/utils/catalogRequestGate.ts'

test('only the most recent request may publish out-of-order responses', async () => {
  const gate = createCatalogRequestGate()
  const published: string[] = []
  let releaseOld!: (value: string) => void
  const oldResponse = new Promise<string>(resolve => { releaseOld = resolve })
  const old = gate.begin()
  const task = oldResponse.then(value => {
    if (gate.isCurrent(old)) published.push(value)
  })
  const latest = gate.begin()
  if (gate.isCurrent(latest)) published.push('new')
  releaseOld('old')
  await task
  assert.deepEqual(published, ['new'])
})

test('filter changes invalidate in-flight work before the next debounce starts', () => {
  const gate = createCatalogRequestGate()
  const first = gate.begin()
  gate.invalidate()
  assert.equal(gate.isCurrent(first), false)
  const second = gate.begin()
  assert.equal(gate.isCurrent(second), true)
  gate.dispose()
  assert.equal(gate.isCurrent(second), false)
  assert.equal(gate.isCurrent(gate.begin()), false)
  assert.equal(gate.isDisposed(), true)
})

test('catalog pagination rejects malformed and unsafe pages', () => {
  for (const value of [undefined, null, '', '0', '-1', '1.5', '2abc', '1e6', '9007199254740992', [], [null], 2]) {
    assert.equal(parseCatalogPage(value), 1, String(value))
  }
  assert.equal(parseCatalogPage('12'), 12)
  assert.equal(parseCatalogPage(['3', '9']), 3)
})

test('same-account re-login and forced refresh cannot publish an obsolete price response', async () => {
  const gate = createCatalogRequestGate()
  const oldLogin = gate.begin()
  gate.invalidate()
  const newLogin = gate.begin()
  const refresh = gate.begin()
  assert.equal(gate.isCurrent(oldLogin), false)
  assert.equal(gate.isCurrent(newLogin), false)
  assert.equal(gate.isCurrent(refresh), true)
  gate.invalidate()
  assert.equal(gate.isCurrent(refresh), false)
})
