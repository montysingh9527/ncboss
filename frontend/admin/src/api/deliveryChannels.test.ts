import { beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from './client'
import { deliveryChannelsAPI } from './deliveryChannels'

vi.mock('./client', () => ({ api: { get: vi.fn(), put: vi.fn() } }))
const empty = { product_id: 10, sku_id: 20, version: 0, channels: [] }
const channels = [{ chat_id: -100, bot_id: 5 }, { chat_id: -200, bot_id: 6 }]
const ok = (data: unknown) => ({ data: { status_code: 0, data } })

beforeEach(() => vi.resetAllMocks())

describe('delivery channel mapping API', () => {
  it('requires exact catalog identity and known empty configuration', async () => {
    vi.mocked(api.get).mockResolvedValueOnce(ok(empty))
    expect(await deliveryChannelsAPI.current(10, 20)).toEqual(empty)
    expect(api.get).toHaveBeenCalledWith('/admin/telegram/channel-mappings/10/20')
    vi.mocked(api.get).mockResolvedValueOnce(ok({ ...empty, sku_id: 21 }))
    await expect(deliveryChannelsAPI.current(10, 20)).rejects.toThrow()
  })

  it('requires a confirmed new revision and exact channel set', async () => {
    vi.mocked(api.put).mockResolvedValueOnce(ok({ ...empty, version: 1, channels: [...channels].reverse() }))
    expect((await deliveryChannelsAPI.configure(empty, channels)).version).toBe(1)
    expect(api.put).toHaveBeenCalledWith('/admin/telegram/channel-mappings/10/20', { version: 0, channels })
    vi.mocked(api.put).mockResolvedValueOnce(ok({ ...empty, version: 1, channels: [channels[0]] }))
    await expect(deliveryChannelsAPI.configure(empty, channels)).rejects.toThrow()
    await expect(deliveryChannelsAPI.configure(empty, [channels[0]!, channels[0]!])).rejects.toThrow()
  })
})
