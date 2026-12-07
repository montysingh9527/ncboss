import { api } from './client'

export const reviewPermission = 'GET:/admin/telegram/delivery-review'
export interface ReviewRow {
  root_order_id: number
  child_order_id: number
  order_item_id: number
  chat_id: number
  bot_id: number
  settlement_state: string
  task_state: string
  invite_action: string
  member_action: string
  review_decision: string
}
const validID = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n > 0 && n < 2 ** 52
const validChat = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n < 0 && n > -(2 ** 52)
const safeState = (v: unknown): v is string => typeof v === 'string' && /^[a-z_]{0,24}$/.test(v)

export async function listDeliveryReview(root = 0, after?: ReviewRow): Promise<ReviewRow[]> {
  if ((root !== 0 && !validID(root)) || (after && (!validID(after.order_item_id) || !validChat(after.chat_id)))) {
    throw new Error('Invalid review filter')
  }
  const response = await api.get('/admin/telegram/delivery-review', { params: {
    root_order_id: root, after_item_id: after?.order_item_id ?? 0, after_chat_id: after?.chat_id ?? 0, limit: 50,
  } })
  const rows = response.data?.data
  if (response.data?.status_code !== 0 || !Array.isArray(rows) || rows.length > 50) throw new Error('Unconfirmed review list')
  let item = after?.order_item_id ?? 0
  let chat = after?.chat_id ?? 0
  for (const r of rows) {
    if (!r || !validID(r.root_order_id) || !validID(r.child_order_id) || !validID(r.order_item_id) ||
        !validChat(r.chat_id) || !validID(r.bot_id) || (root !== 0 && r.root_order_id !== root) ||
        !safeState(r.settlement_state) || !r.settlement_state || !safeState(r.task_state) || !r.task_state ||
        !safeState(r.invite_action) || !safeState(r.member_action) || !safeState(r.review_decision) ||
        r.order_item_id < item || (r.order_item_id === item && r.chat_id <= chat)) throw new Error('Invalid review row')
    item = r.order_item_id
    chat = r.chat_id
  }
  return rows
}

export const reviewWritePermission = 'POST:/admin/telegram/delivery-review'
export type ReviewDecision = 'needs_remote_check' | 'escalate_finance' | 'escalate_security'

export function canTriage(r: ReviewRow): boolean {
  return !r.review_decision &&
    (['manual_review', 'admission_review'].includes(r.task_state) || r.invite_action === 'revoke_review' || r.member_action === 'member_review') &&
    !['dispatching', 'admission_dispatching'].includes(r.task_state) && r.invite_action !== 'revoke_dispatching' &&
    !['member_dispatching', 'member_banned', 'member_unbanning'].includes(r.member_action)
}

export async function recordDeliveryReview(r: ReviewRow, decision: ReviewDecision): Promise<void> {
  if (!canTriage(r) || !validID(r.order_item_id) || !validChat(r.chat_id) ||
      !['needs_remote_check', 'escalate_finance', 'escalate_security'].includes(decision)) throw new Error('Invalid review')
  const response = await api.post('/admin/telegram/delivery-review', {
    order_item_id: r.order_item_id, chat_id: r.chat_id, settlement_state: r.settlement_state,
    task_state: r.task_state, invite_action: r.invite_action, member_action: r.member_action, decision,
  })
  if (response.data?.status_code !== 0 || response.data?.data?.ok !== true) throw new Error('Review not confirmed')
}
