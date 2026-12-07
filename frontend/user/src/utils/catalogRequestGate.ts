// Only the latest catalog request can publish results, errors or loading state.
export function createCatalogRequestGate() {
  let generation = 0
  let disposed = false
  return {
    begin() {
      return ++generation
    },
    invalidate() {
      generation++
    },
    isCurrent(token: number) {
      return !disposed && token === generation
    },
    dispose() {
      disposed = true
      generation++
    },
    isDisposed() {
      return disposed
    },
  }
}

// Query values can be absent, repeated or malformed. Never request a
// fractional, negative, unsafe or partially parsed page number.
export function parseCatalogPage(raw: unknown): number {
  const value = Array.isArray(raw) ? raw[0] : raw
  if (typeof value !== 'string' || !/^\d+$/.test(value)) return 1
  const page = Number(value)
  return Number.isSafeInteger(page) && page >= 1 ? page : 1
}
