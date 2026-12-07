import { api } from './client'

export interface DeliveryChannel {
  chat_id: number
  bot_id: number
}

export interface ChannelMapping {
  product_id: number
  sku_id: number
  version: number
  channels: DeliveryChannel[]
}

export const mappingPermissionPath = '/admin/telegram/channel-mappings/:product_id/:sku_id'
const validID = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n > 0 && n < 2 ** 52
const validVersion = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n >= 0 && n < 2 ** 52
function validateChannels(items: unknown, allowEmpty: boolean): items is DeliveryChannel[] {
  if (!Array.isArray(items) || (!allowEmpty && !items.length) || items.length > 32) return false
  const seen = new Set<number>()
  for (const item of items) {
    if (!item || !validID(-item.chat_id) || typeof item.chat_id !== 'number' || !validID(item.bot_id) || seen.has(item.chat_id)) return false
    seen.add(item.chat_id)
  }
  return true
}

function path(product: number, sku: number): string {
  if (!validID(product) || !validID(sku)) throw new Error('Invalid product or SKU')
  return '/admin/telegram/channel-mappings/' + product + '/' + sku
}

function decode(result: { data: any }, product: number, sku: number): ChannelMapping {
  const m = result.data?.data
  if (result.data?.status_code !== 0 || !m || m.product_id !== product || m.sku_id !== sku ||
      !validVersion(m.version) || !validateChannels(m.channels, m.version === 0) ||
      (m.version === 0 && m.channels.length !== 0)) throw new Error('Unconfirmed mapping')
  return m
}

export const deliveryChannelsAPI = {
  async current(product: number, sku: number): Promise<ChannelMapping> {
    return decode(await api.get(path(product, sku)), product, sku)
  },
  async configure(current: ChannelMapping, channels: DeliveryChannel[]): Promise<ChannelMapping> {
    if (!validVersion(current.version) || !validateChannels(channels, false)) throw new Error('Invalid channel configuration')
    const result = decode(await api.put(path(current.product_id, current.sku_id),
      { version: current.version, channels }), current.product_id, current.sku_id)
    if (result.version !== current.version + 1) throw new Error('Unconfirmed revision')
    const canonical = (items: DeliveryChannel[]) => [...items].sort((a, b) => a.chat_id - b.chat_id).map(item => [item.chat_id, item.bot_id])
    if (JSON.stringify(canonical(result.channels)) !== JSON.stringify(canonical(channels))) throw new Error('Unconfirmed channels')
    return result
  },
}
