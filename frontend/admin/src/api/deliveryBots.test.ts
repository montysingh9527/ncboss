import { beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from './client'
import { deliveryBotsAPI, type DeliveryBot } from './deliveryBots'

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }))

const bot: DeliveryBot = { bot_id: 123456, name: 'Delivery', version: 1, enabled: false }

beforeEach(() => vi.resetAllMocks())

describe('delivery bot admin API', () => {
  it('uses server list results without fake fallback', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { status_code: 0, data: [bot] } })
    expect(await deliveryBotsAPI.list(10)).toEqual([bot])
    expect(api.get).toHaveBeenCalledWith('/admin/telegram/bots', { params: { after_id: 10, limit: 50 } })
    vi.mocked(api.get).mockRejectedValueOnce(new Error('offline'))
    await expect(deliveryBotsAPI.list()).rejects.toThrow('offline')
  })

  it('uses versioned create and rotation requests', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status_code: 0, data: bot } })
    await deliveryBotsAPI.save('Delivery', 'fixture')
    expect(api.post).toHaveBeenCalledWith('/admin/telegram/bots', { name: 'Delivery', token: 'fixture', version: 0 })
    vi.mocked(api.put).mockResolvedValueOnce({ data: { status_code: 0, data: { ...bot, version: 2 } } })
    await deliveryBotsAPI.save('Delivery', 'replacement', bot)
    expect(api.put).toHaveBeenCalledWith('/admin/telegram/bots/123456', { name: 'Delivery', token: 'replacement', version: 1 })
  })

  it('separates test from enable and refuses fake success', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status_code: 0, data: { ok: true } } })
    await deliveryBotsAPI.action(bot, 'test')
    expect(api.post).toHaveBeenCalledWith('/admin/telegram/bots/123456/test', { version: 1 })
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status_code: 0, data: { ok: false } } })
    await expect(deliveryBotsAPI.action(bot, 'enable')).rejects.toThrow()
    vi.mocked(api.post).mockResolvedValueOnce({ data: { data: { ok: true } } })
    await expect(deliveryBotsAPI.action(bot, 'disable')).rejects.toThrow()
  })

  it('reads webhook status and refuses unconfirmed registration', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { status_code: 0, data: { state: 'manual_review' } } })
    expect(await deliveryBotsAPI.webhookState(bot)).toBe('manual_review')
    expect(api.get).toHaveBeenCalledWith('/admin/telegram/bots/123456/webhook')
    vi.mocked(api.get).mockResolvedValueOnce({ data: { status_code: 0, data: { state: 'unknown' } } })
    await expect(deliveryBotsAPI.webhookState(bot)).rejects.toThrow()
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status_code: 0, data: { state: 'registered' } } })
    await deliveryBotsAPI.registerWebhook(bot)
    expect(api.post).toHaveBeenCalledWith('/admin/telegram/bots/123456/webhook', { version: 1 })
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status_code: 0, data: { state: 'registering' } } })
    await expect(deliveryBotsAPI.registerWebhook(bot)).rejects.toThrow()
  })
})
