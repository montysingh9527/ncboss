<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useUserAuthStore } from '../../stores/userAuth'
import { useAppStore } from '../../stores/app'
import { deliveryBindingAPI, type DeliveryBindingStatus, type DeliveryChallenge } from '../../api/deliveryBinding'
import { Button } from '@/components/ui/button'

const auth = useUserAuthStore()
const app = useAppStore()
const { locale } = useI18n()
const label = (cn: string, en: string) => String(locale.value).startsWith('zh') ? cn : en
const visible = computed(() => auth.isAuthenticated && !app.isResellerTenant)
const status = ref<DeliveryBindingStatus | null>(null)
const challenge = ref<DeliveryChallenge | null>(null)
const sender = ref(0)
const busy = ref(false)
const error = ref('')
const notice = ref('')
let generation = 0

function reset() {
  generation++
  status.value = null
  challenge.value = null
  sender.value = 0
  busy.value = false
  error.value = ''
  notice.value = ''
}

async function run(action: (current: () => boolean) => Promise<void>) {
  if (busy.value || !visible.value) return
  const version = ++generation
  const token = auth.token
  const owner = auth.user?.id
  const current = () => version === generation && visible.value && auth.token === token && auth.user?.id === owner
  busy.value = true
  error.value = ''
  try {
    await action(current)
  } catch {
    if (current()) error.value = label('操作未确认，请刷新状态或重新申请。', 'Operation not confirmed. Refresh status or request a new link.')
  } finally {
    if (current()) busy.value = false
  }
}

async function refresh() {
  await run(async current => {
    status.value = null
    challenge.value = null
    sender.value = 0
    notice.value = ''
    const result = await deliveryBindingAPI.status()
    if (current()) status.value = result
  })
}

async function issue() {
  if (status.value?.telegram_user_id !== 0) return
  await run(async current => {
    challenge.value = null
    sender.value = 0
    notice.value = ''
    const result = await deliveryBindingAPI.issue()
    if (current()) challenge.value = result
  })
}

async function poll() {
  const issued = challenge.value
  if (!issued) return
  await run(async current => {
    sender.value = 0
    notice.value = ''
    const result = await deliveryBindingAPI.proposal(issued)
    if (!current()) return
    sender.value = result
    if (!result) notice.value = label('尚未收到身份确认，请启动 Bot 后再次查询。', 'No verified identity yet. Start the bot, then check again.')
  })
}

async function confirm() {
  const issued = challenge.value
  const id = sender.value
  if (!issued || !id || busy.value || !visible.value || status.value?.telegram_user_id !== 0) return
  if (!window.confirm(label('确认永久绑定 Telegram ID ', 'Permanently bind Telegram ID ') + id + label('？绑定后不可解绑或更换账号。', '? This binding cannot be removed or changed.'))) return
  await run(async current => {
    await deliveryBindingAPI.confirm(issued, id)
    if (!current()) return
    challenge.value = null
    sender.value = 0
    status.value = null
    const result = await deliveryBindingAPI.status()
    if (!current()) return
    status.value = result
    if (result.telegram_user_id === id && !result.revocation_pending) {
      notice.value = label('交付身份已绑定。', 'Delivery identity linked.')
    }
  })
}

watch(() => [auth.token, auth.user?.id, visible.value], () => {
  reset()
  if (visible.value) void refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(reset)
</script>

<template>
  <section v-if="visible" class="mt-6 space-y-3 rounded-xl border p-4">
    <h3 class="font-bold">{{ label('Telegram 订单交付身份', 'Telegram delivery identity') }}</h3>
    <p class="text-sm text-muted-foreground">{{ label('此绑定用于订单交付，与登录账号绑定独立。首次确认后永久锁定，不支持解绑或更换账号。请勿转发申请链接。', 'This identity is for order delivery, separate from login. The first confirmed binding is permanent and cannot be removed or changed. Do not share your binding link.') }}</p>
    <p v-if="error" role="alert" class="text-sm text-red-600">{{ error }}</p>
    <p v-if="notice" role="status" class="text-sm">{{ notice }}</p>
    <p v-if="status && status.telegram_user_id > 0" class="text-sm">
      {{ status.revocation_pending ? label('交付权限暂停（绑定保留）', 'Delivery suspended (binding retained)') : label('已永久绑定', 'Permanently linked') }} · Telegram ID {{ status.telegram_user_id }}
    </p>
    <p v-else-if="status" class="text-sm">{{ label('尚未绑定', 'Not linked') }}</p>
    <p v-else class="text-sm">{{ busy ? label('读取中…', 'Loading…') : label('状态未确认', 'Status unconfirmed') }}</p>
    <div class="flex flex-wrap gap-2">
      <Button type="button" variant="outline" :disabled="busy" @click="refresh">{{ label('刷新状态', 'Refresh status') }}</Button>
      <Button v-if="status?.telegram_user_id === 0" type="button" :disabled="busy" @click="issue">{{ label('申请绑定链接', 'Request binding link') }}</Button>
    </div>
    <div v-if="challenge" class="space-y-3 rounded border p-3">
      <p class="text-sm">{{ label('请使用自己的 Telegram 账户打开链接并启动 Bot，随后返回此页面查询。链接有效期10分钟。', 'Open the link with your own Telegram account and start the bot. Return here to check. The link expires in 10 minutes.') }}</p>
      <a :href="challenge.deep_link" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer" class="break-all text-sm underline">{{ label('打开 Telegram Bot', 'Open Telegram bot') }}</a>
      <Button type="button" variant="outline" :disabled="busy" @click="poll">{{ label('查询身份', 'Check identity') }}</Button>
      <div v-if="sender > 0" class="space-y-2">
        <p class="text-sm">{{ label('已收到身份：', 'Verified identity: ') }} {{ sender }}</p>
        <p class="text-sm">{{ label('确认这个 ID 属于你自己的 Telegram 账号，再完成绑定。', 'Confirm that this ID belongs to your Telegram account before linking.') }}</p>
        <Button type="button" :disabled="busy" @click="confirm">{{ label('确认绑定', 'Confirm binding') }}</Button>
      </div>
    </div>
  </section>
</template>
