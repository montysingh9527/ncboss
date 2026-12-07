const base = '/me/telegram-delivery'

export interface DeliveryBindingStatus {
  telegram_user_id: number
  revocation_pending: boolean
}

export interface DeliveryChallenge {
  bot_id: number
  challenge: string
  deep_link: string
  expires_at: string
}

const validID = (id: unknown): id is number =>
  typeof id === 'number' && Number.isSafeInteger(id) && id > 0 && id < 2 ** 52

function data<T>(response: { data: any }): T {
  if (response.data?.status_code !== 0 || response.data?.data == null) {
    throw new Error('Invalid delivery binding response')
  }
  return response.data.data as T
}

export interface DeliveryBindingClient {
  get(path: string, options?: { silentBusinessError?: boolean }): Promise<{ data: any }>
  post(path: string, body?: any, options?: { silentBusinessError?: boolean }): Promise<{ data: any }>
}

export const createDeliveryBindingAPI = (userApi: DeliveryBindingClient) => ({
  async status(): Promise<DeliveryBindingStatus> {
    const result = data<DeliveryBindingStatus>(await userApi.get(base + '/status', { silentBusinessError: true }))
    if ((result.telegram_user_id !== 0 && !validID(result.telegram_user_id)) ||
        typeof result.revocation_pending !== 'boolean' ||
        (result.telegram_user_id === 0 && result.revocation_pending)) {
      throw new Error('Invalid binding status')
    }
    return result
  },
  async issue(): Promise<DeliveryChallenge> {
    const result = data<DeliveryChallenge>(await userApi.post(base + '/issue', {}, { silentBusinessError: true }))
    if (!validID(result.bot_id) || typeof result.challenge !== 'string' ||
        !/^[A-Za-z0-9_-]{43}$/.test(result.challenge) ||
        typeof result.deep_link !== 'string' || typeof result.expires_at !== 'string' ||
        !Number.isFinite(Date.parse(result.expires_at))) throw new Error('Invalid delivery challenge')
    const url = new URL(result.deep_link)
    if (url.origin !== 'https://t.me' || url.username || url.password || url.hash ||
        !/^\/[A-Za-z][A-Za-z0-9_]{4,31}$/.test(url.pathname) ||
        url.search !== '?start=' + result.challenge) throw new Error('Invalid Telegram destination')
    return result
  },
  async proposal(challenge: DeliveryChallenge): Promise<number> {
    const result = data<{ observed: boolean; telegram_user_id: number }>(await userApi.post(base + '/proposal',
      { bot_id: challenge.bot_id, challenge: challenge.challenge }, { silentBusinessError: true }))
    if (result.observed === false && result.telegram_user_id === 0) return 0
    if (result.observed !== true || !validID(result.telegram_user_id)) throw new Error('Invalid identity proposal')
    return result.telegram_user_id
  },
  async confirm(challenge: DeliveryChallenge, senderID: number): Promise<void> {
    if (!validID(senderID)) throw new Error('Invalid Telegram identity')
    const result = data<{ ok: boolean }>(await userApi.post(base + '/confirm',
      { bot_id: challenge.bot_id, challenge: challenge.challenge, telegram_user_id: senderID }, { silentBusinessError: true }))
    if (result.ok !== true) throw new Error('Binding not confirmed')
  },
})
