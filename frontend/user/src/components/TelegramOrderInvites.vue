<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useUserAuthStore } from '../stores/userAuth'
import { useAppStore } from '../stores/app'
import { readAllOrderInvites, type InviteOption } from '../api/deliveryInvites'

const props = defineProps<{ orderId: number; status: string; paymentReturn?: boolean }>()
const auth = useUserAuthStore()
const app = useAppStore()
const { locale } = useI18n()
const label = (cn: string, en: string) => String(locale.value).startsWith('zh') ? cn : en
function productTitle(item: InviteOption) {
  const chinese = String(locale.value).startsWith('zh')
  return (chinese ? item.title_zh || item.title_en : item.title_en || item.title_zh) ||
    label('订单商品 #' + item.order_item_id, 'Order item #' + item.order_item_id)
}
const eligible = computed(() => auth.isAuthenticated && !app.isResellerTenant && props.status === 'completed')
const enabled = ref(false)
const busy = ref(false)
const error = ref(false)
const invites = ref<Array<InviteOption & { link: string }>>([])
let generation = 0
const dialog = ref<HTMLDialogElement | null>(null)
let shownKey = ''

function closePopup() {
  if (dialog.value?.open) dialog.value.close()
}

async function showPopup(version: number) {
  if (!props.paymentReturn || !invites.value.length) return
  const key = String(auth.user?.id ?? '') + ':' + props.orderId
  if (shownKey === key) return
  await nextTick()
  if (version !== generation || !eligible.value || !props.paymentReturn || !dialog.value || !invites.value.length) return
  if (!dialog.value.open) {
    dialog.value.showModal()
    shownKey = key
  }
}

function reset() {
  generation++
  closePopup()
  enabled.value = false
  invites.value = []
  busy.value = false
  error.value = false
}

async function refresh() {
  reset()
  if (!eligible.value) return
  const version = generation
  const orderId = props.orderId
  busy.value = true
  try {
    const result = await readAllOrderInvites(orderId)
    if (version !== generation || !eligible.value) return
    enabled.value = result.enabled
    if (!result.enabled || !result.invites.length) return
    invites.value = result.invites
    await showPopup(version)
  } catch {
    if (version === generation && eligible.value) {
      enabled.value = true
      error.value = true
    }
  } finally {
    if (version === generation) busy.value = false
  }
}

watch(() => [props.orderId, props.status, auth.token, auth.user?.id, eligible.value, props.paymentReturn], () => { void refresh() }, { immediate: true, flush: 'sync' })
onBeforeUnmount(reset)
</script>

<template>
  <section v-if="eligible && enabled && (busy || error || invites.length)" class="space-y-3 rounded-xl border bg-card p-5">
    <h2 class="text-base font-bold">{{ label('购买成功', 'Purchase successful') }}</h2>
    <p v-if="busy" class="text-sm text-muted-foreground">{{ label('正在读取专属邀请链接…', 'Loading your invitation…') }}</p>
    <p v-else-if="error" role="alert" class="text-sm text-red-600">{{ label('暂时无法读取链接，请刷新订单或联系客服。', 'Unable to load your invitation. Refresh the order or contact support.') }}</p>
    <template v-else-if="invites.length">
      <p class="text-sm text-success">{{ label('您的商品已自动发货', 'Your purchase has been delivered automatically') }}</p>
      <div v-for="(invite, i) in invites" :key="invite.order_item_id + ':' + invite.chat_id" class="space-y-2 border-t pt-3">
        <h3 class="break-words text-sm font-semibold">{{ productTitle(invite) }}</h3>
        <p class="text-sm text-muted-foreground">{{ label('您的专属邀请链接', 'Your exclusive invitation') }}<span v-if="invites.length > 1"> {{ i + 1 }}</span></p>
        <p class="break-all text-sm">{{ invite.link }}</p>
        <a :href="invite.link" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer" class="flex w-full items-center justify-center rounded-lg bg-[#142438] px-4 py-3 text-center text-sm font-medium text-white focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2">
          {{ label('点击加入会员群', 'Join the members group') }}
        </a>
      </div>
      <p class="text-xs text-muted-foreground">{{ label('请妥善保管您的邀请链接，不要转发。', 'Keep your invitation private and do not share it.') }}</p>
    </template>
  </section>
  <Teleport to="body">
    <dialog ref="dialog" class="m-auto max-h-[90vh] w-[calc(100%-2rem)] max-w-xl overflow-y-auto rounded-xl border bg-card p-6 text-foreground shadow-xl backdrop:bg-black/50" aria-labelledby="delivery-success-title">
      <div v-if="eligible && enabled && invites.length && !error" class="space-y-4 text-center">
        <div aria-hidden="true" class="mx-auto flex h-9 w-9 items-center justify-center rounded-full bg-green-700 text-xl text-white">✓</div>
        <h2 id="delivery-success-title" class="text-xl font-bold">{{ label('购买成功', 'Purchase successful') }}</h2>
        <p class="text-sm text-success">{{ label('您的商品已自动发货', 'Your purchase has been delivered automatically') }}</p>
        <div v-for="(invite, i) in invites" :key="invite.order_item_id + ':' + invite.chat_id" class="space-y-3 border-t pt-4">
          <h3 class="break-words text-sm font-semibold">{{ productTitle(invite) }}</h3>
          <p class="text-sm text-muted-foreground">{{ label('您的专属邀请链接', 'Your exclusive invitation') }}<span v-if="invites.length > 1"> {{ i + 1 }}</span></p>
          <p class="break-all text-sm">{{ invite.link }}</p>
          <a :href="invite.link" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer" class="flex w-full items-center justify-center rounded-lg bg-[#142438] px-4 py-3 text-sm font-medium text-white">
            {{ label('点击加入会员群', 'Join the members group') }}
          </a>
        </div>
        <p class="text-xs text-muted-foreground">{{ label('邀请链接已保存至站内信及我的订单。', 'Your invitation is available in Inbox and My Orders.') }}</p>
        <RouterLink to="/me/inbox" class="block text-xs underline" @click="closePopup">{{ label('查看站内信', 'Open inbox') }}</RouterLink>
        <button type="button" class="text-sm underline" @click="closePopup">{{ label('关闭', 'Close') }}</button>
      </div>
    </dialog>
  </Teleport>
</template>
