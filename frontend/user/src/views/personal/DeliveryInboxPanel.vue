<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useUserAuthStore } from '../../stores/userAuth'
import { useAppStore } from '../../stores/app'
import { listDeliveryMessages, type DeliveryMessage } from '../../api/deliveryInvites'
import TelegramOrderInvites from '../../components/TelegramOrderInvites.vue'
const { locale } = useI18n()
const label = (cn: string, en: string) => String(locale.value).startsWith('zh') ? cn : en
const auth = useUserAuthStore()
const app = useAppStore()
const messages = ref<DeliveryMessage[]>([])
const nextBefore = ref(0)
const selected = ref(0)
const busy = ref(false)
const error = ref(false)
const enabled = ref(false)
let generation = 0

function reset() {
  generation++
  messages.value = []
  selected.value = 0
  nextBefore.value = 0
  busy.value = false
  error.value = false
  enabled.value = false
}

async function load(more = false) {
  if (!auth.isAuthenticated || app.isResellerTenant || busy.value) return
  const version = generation
  const before = more ? nextBefore.value : 0
  if (more && !before) return
  busy.value = true
  error.value = false
  try {
    const result = await listDeliveryMessages(before)
    if (version !== generation) return
    enabled.value = result.enabled
    messages.value = result.enabled ? (more ? [...messages.value, ...result.messages] : result.messages) : []
    nextBefore.value = result.next_before
  } catch {
    if (version === generation) error.value = true
  } finally {
    if (version === generation) busy.value = false
  }
}

watch(() => [auth.token, auth.user?.id, auth.isAuthenticated, app.isResellerTenant], () => {
  reset()
  void load()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(reset)
</script>

<template>
  <section class="space-y-4 rounded-xl border bg-card p-5">
    <div class="flex items-center justify-between gap-3">
      <h2 class="text-lg font-bold">{{ label('站内信', 'Inbox') }}</h2>
      <button type="button" class="text-sm underline" :disabled="busy" @click="reset(); load()">{{ label('刷新', 'Refresh') }}</button>
    </div>
    <p v-if="busy && !messages.length" class="text-sm text-muted-foreground">{{ label('正在加载…', 'Loading…') }}</p>
    <p v-else-if="error" role="alert" class="text-sm text-red-600">{{ label('消息读取失败，请重试。', 'Unable to load messages. Please retry.') }}</p>
    <p v-else-if="!enabled" class="text-sm text-muted-foreground">{{ label('交付消息暂未开放。', 'Delivery messages are not available yet.') }}</p>
    <p v-else-if="!messages.length" class="text-sm text-muted-foreground">{{ label('暂无发货通知。', 'No delivery messages.') }}</p>
    <article v-for="message in messages" :key="message.order_id" class="space-y-3 rounded-lg border p-4">
      <button type="button" class="flex w-full flex-wrap items-center justify-between gap-2 text-left" :aria-expanded="selected === message.order_id" @click="selected = selected === message.order_id ? 0 : message.order_id">
        <span>
          <strong class="block">{{ label('商品已自动发货', 'Your purchase has been delivered') }}</strong>
          <span class="text-xs text-muted-foreground">{{ label('订单：', 'Order: ') }}{{ message.order_no }}</span>
        </span>
        <span class="text-xs text-muted-foreground">{{ new Date(message.delivered_at).toLocaleString() }}</span>
      </button>
      <template v-if="selected === message.order_id">
        <TelegramOrderInvites :key="message.order_id" :order-id="message.order_id" status="completed" />
        <RouterLink :to="{ name: 'order-detail', params: { order_no: message.order_no } }" class="text-xs underline">{{ label('订单详情', 'Order details') }}</RouterLink>
      </template>
    </article>
    <button v-if="nextBefore" type="button" :disabled="busy" class="text-sm underline" @click="load(true)">{{ label('加载更多', 'Load more') }}</button>
  </section>
</template>
