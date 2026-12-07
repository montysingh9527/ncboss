import { api } from './client'

export interface DeliveryBot {
  bot_id: number
  name: string
  version: number
  enabled: boolean
  verified_at?: string
}

export type WebhookState = 'unregistered' | 'registering' | 'registered' | 'manual_review'

export type BotAction = 'test' | 'enable' | 'disable'
const base = '/admin/telegram/bots'

function payload<T>(result: { data: any }): T {
  if (result.data?.status_code !== 0 || result.data?.data == null) {
    throw new Error('Invalid bot API response')
  }
  return result.data.data as T
}

export const deliveryBotsAPI = {
  async list(afterID = 0): Promise<DeliveryBot[]> {
    const result = payload<DeliveryBot[]>(await api.get(base, { params: { after_id: afterID, limit: 50 } }))
    if (!Array.isArray(result)) throw new Error('Invalid bot list')
    return result
  },
  async save(name: string, token: string, current?: DeliveryBot): Promise<DeliveryBot> {
    const data = { name, token, version: current?.version ?? 0 }
    return payload<DeliveryBot>(current
      ? await api.put(base + '/' + current.bot_id, data)
      : await api.post(base, data))
  },
  async webhookState(bot: DeliveryBot): Promise<WebhookState> {
    const result = payload<{ state: WebhookState }>(await api.get(base + '/' + bot.bot_id + '/webhook'))
    if (!['unregistered', 'registering', 'registered', 'manual_review'].includes(result.state)) {
      throw new Error('Invalid webhook state')
    }
    return result.state
  },
  async registerWebhook(bot: DeliveryBot): Promise<void> {
    const result = payload<{ state: string }>(await api.post(base + '/' + bot.bot_id + '/webhook', { version: bot.version }))
    if (result.state !== 'registered') throw new Error('Webhook registration not confirmed')
  },
  async action(bot: DeliveryBot, action: BotAction): Promise<void> {
    const result = payload<{ ok: boolean }>(await api.post(base + '/' + bot.bot_id + '/' + action, { version: bot.version }))
    if (result.ok !== true) throw new Error('Bot action not confirmed')
  },
}
