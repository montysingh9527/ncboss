import { userApi } from './client'

export interface InviteOption {
  order_item_id: number
  chat_id: number
  title_zh?: string
  title_en?: string
}
const base = '/me/telegram-delivery'
const validID = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n > 0 && n < 2 ** 52
const validChat = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n < 0 && n > -(2 ** 52)
function data(response: { data: any }): any {
  if (response.data?.status_code !== 0 || response.data?.data == null) throw new Error('Unconfirmed delivery result')
  return response.data.data
}

function validateInviteList(r: any): { enabled: boolean; invites: InviteOption[] } {
  if (typeof r.enabled !== 'boolean' || !Array.isArray(r.invites) || r.invites.length > 128 ||
      (!r.enabled && r.invites.length)) throw new Error('Invalid delivery list')
  const seen = new Set<string>()
  for (const item of r.invites) {
    if (!item || !validID(item.order_item_id) || !validChat(item.chat_id)) throw new Error('Invalid invite option')
    for (const title of [item.title_zh, item.title_en]) {
      if (title !== undefined && (typeof title !== 'string' || [...title].length > 200)) throw new Error('Invalid product title')
    }
    const key = item.order_item_id + ':' + item.chat_id
    if (seen.has(key)) throw new Error('Duplicate invite option')
    seen.add(key)
  }
  return r
}

export async function listOrderInvites(order: number): Promise<{ enabled: boolean; invites: InviteOption[] }> {
  if (!validID(order)) throw new Error('Invalid order')
  return validateInviteList(data(await userApi.get(base + '/invites/' + order, { silentBusinessError: true })))
}

export async function readAllOrderInvites(order: number): Promise<{ enabled: boolean; invites: Array<InviteOption & { link: string }> }> {
  if (!validID(order)) throw new Error('Invalid order')
  const r = data(await userApi.get(base + '/links/' + order, { silentBusinessError: true }))
  if (r.order_id !== order) throw new Error('Invitation does not match this order')
  validateInviteList(r)
  for (const item of r.invites) {
    if (typeof item.link !== 'string' || !/^https:\/\/t[.]me\/(\+|joinchat\/)[A-Za-z0-9_-]{8,128}$/.test(item.link)) throw new Error('Invalid invitation result')
  }
  return r
}

// Owner-only read contract for the completed direct-link delivery flow.
// The server route must be updated before this feature can be enabled.
export async function readOrderInvite(order: number, item: InviteOption): Promise<{ link: string }> {
  if (!validID(order) || !validID(item.order_item_id) || !validChat(item.chat_id)) throw new Error('Invalid invitation')
  const r = data(await userApi.post(base + '/claim-invite', {
    order_id: order, order_item_id: item.order_item_id, chat_id: item.chat_id,
  }, { silentBusinessError: true }))
  // Fail closed if the server response belongs to a different purchase.
  // The new owner-only endpoint must echo the authorized order/item/channel.
  if (r.order_id !== order || r.order_item_id !== item.order_item_id || r.chat_id !== item.chat_id) {
    throw new Error('Invitation does not match this order')
  }
  if (typeof r.link !== 'string' || !/^https:\/\/t[.]me\/(\+|joinchat\/)[A-Za-z0-9_-]{8,128}$/.test(r.link)) throw new Error('Invalid invitation result')
  return { link: r.link }
}

export interface DeliveryMessage {
  order_id: number
  order_no: string
  delivered_at: string
}

export async function listDeliveryMessages(before = 0): Promise<{ enabled: boolean; messages: DeliveryMessage[]; next_before: number }> {
  if (before !== 0 && !validID(before)) throw new Error('Invalid inbox cursor')
  const r = data(await userApi.get(base + '/inbox', {
    params: before ? { before } : {}, silentBusinessError: true,
  }))
  if (typeof r.enabled !== 'boolean' || !Array.isArray(r.messages) || r.messages.length > 20 ||
      (r.next_before !== 0 && !validID(r.next_before)) ||
      (!r.enabled && (r.messages.length || r.next_before))) throw new Error('Invalid delivery inbox')
  let previous = before || 2 ** 52
  for (const m of r.messages) {
    if (!m || !validID(m.order_id) || m.order_id >= previous ||
        typeof m.order_no !== 'string' || !m.order_no || m.order_no.length > 128 ||
        typeof m.delivered_at !== 'string' || !Number.isFinite(Date.parse(m.delivered_at))) throw new Error('Invalid delivery message')
    previous = m.order_id
  }
  if (r.next_before !== 0 && (r.messages.length !== 20 || r.next_before !== previous)) throw new Error('Invalid inbox cursor')
  return r
}
