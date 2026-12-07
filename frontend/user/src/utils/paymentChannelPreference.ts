// Channel ranking is presentation only. The server remains authoritative for eligibility.
type Channel = { id?: unknown; channel_type?: unknown }

const chinesePreferred = new Set(['alipay', 'wechat', 'usdt'])

function channelFamily(value: unknown): string {
  const type = String(value ?? '').trim().toLowerCase().replace(/_/g, '-')
  if (type === 'wxpay' || type === 'wechat-pay' || type === 'wechatpay') return 'wechat'
  if (type === 'epusdt' || type === 'bepusdt' || type === 'usdt' || type.startsWith('usdt-')) return 'usdt'
  return type
}

export function sortPaymentChannels<T extends Channel>(channels: readonly T[], locale: string): T[] {
  const language = locale.toLowerCase().split(/[-_]/)[0]
  if (language !== 'zh' && language !== 'en') return [...channels]
  const preferred: T[] = []
  const remaining: T[] = []
  for (const channel of channels) {
    const chineseGroup = chinesePreferred.has(channelFamily(channel.channel_type))
    const first = language === 'zh' ? chineseGroup : !chineseGroup
    if (first) preferred.push(channel)
    else remaining.push(channel)
  }
  // Preserve server/admin order within each group. Never add or enable a channel.
  return [...preferred, ...remaining]
}

type SelectionOptions<T> = {
  required: boolean
  locked?: boolean
  reset?: boolean
  disabled: (channel: T) => boolean
}

export function preferredPaymentChannelId<T extends Channel>(
  channels: readonly T[],
  current: number | null,
  options: SelectionOptions<T>,
): number | null {
  if (options.locked) return current
  if (!options.required) return null
  const eligible = channels.filter(channel => {
    const id = Number(channel.id)
    return Number.isSafeInteger(id) && id > 0 && !options.disabled(channel)
  })
  if (!options.reset && current !== null && eligible.some(channel => Number(channel.id) === current)) {
    return current
  }
  return eligible.length ? Number(eligible[0]?.id) : null
}
