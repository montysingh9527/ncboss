<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAdminAuthStore } from '@/stores/auth'
import { listDeliveryReview, reviewPermission, reviewWritePermission, canTriage, recordDeliveryReview, type ReviewDecision, type ReviewRow } from '@/api/deliveryReview'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'

const auth = useAdminAuthStore()
const { locale } = useI18n()
const label = (cn: string, en: string) => String(locale.value).startsWith('zh') ? cn : en
const permitted = computed(() => auth.hasPermission(reviewPermission))
const writable = computed(() => auth.hasPermission(reviewWritePermission))
const root = ref('')
const activeRoot = ref(0)
const rows = ref<ReviewRow[]>([])
const loaded = ref(false)
const busy = ref(false)
const error = ref('')
const previous = ref<Array<ReviewRow | undefined>>([])
const cursor = ref<ReviewRow>()
let generation = 0
function clear() {
  generation++
  rows.value = []
  previous.value = []
  cursor.value = undefined
  loaded.value = false
  busy.value = false
  error.value = ''
}
async function load(order: number, after?: ReviewRow): Promise<boolean> {
  if (!permitted.value || busy.value) return false
  const version = ++generation
  busy.value = true
  loaded.value = false
  rows.value = []
  error.value = ''
  try {
    const result = await listDeliveryReview(order, after)
    if (version !== generation || !permitted.value) return false
    activeRoot.value = order
    cursor.value = after
    rows.value = result
    loaded.value = true
    return true
  } catch {
    if (version === generation) error.value = label('查询未确认，请检查后台接口及权限。', 'Query not confirmed. Check service and permissions.')
    return false
  } finally {
    if (version === generation) busy.value = false
  }
}
async function search() {
  const input = root.value.trim()
  const id = input === '' ? 0 : Number(input)
  if (input && (!/^[1-9][0-9]*$/.test(input) || !Number.isSafeInteger(id) || id >= 2 ** 52)) {
    clear()
    error.value = label('请输入有效的根订单 ID。', 'Enter a valid root order ID.')
    return
  }
  previous.value = []
  await load(id)
}
async function nextPage() {
  const last = rows.value[rows.value.length - 1]
  const old = cursor.value
  if (last && await load(activeRoot.value, last)) previous.value.push(old)
}
async function prevPage() {
  if (!previous.value.length) return
  const target = previous.value[previous.value.length - 1]
  if (await load(activeRoot.value, target)) previous.value.pop()
}
const decision = ref<ReviewDecision>('needs_remote_check')
const decisionLabel = (value: string) => {
  switch (value) {
    case 'needs_remote_check': return label('待核对远端', 'Remote check needed')
    case 'escalate_finance': return label('转财务复核', 'Finance review')
    case 'escalate_security': return label('转安全复核', 'Security review')
    default: return value
  }
}
async function triage(row: ReviewRow) {
  if (!permitted.value || !writable.value || busy.value || !canTriage(row)) return
  if (!window.confirm(label('仅记录复核分类，不会退款、重试或移除成员。确认记录？', 'Record triage only, without refund, retry or removal. Continue?'))) return
  const version = ++generation
  busy.value = true
  error.value = ''
  try {
    await recordDeliveryReview(row, decision.value)
    if (version !== generation || !permitted.value || !writable.value) return
    busy.value = false
    await load(activeRoot.value, cursor.value)
  } catch {
    if (version === generation) {
      loaded.value = false
      rows.value = []
      error.value = label('记录未确认，请重新查询，不要重复提交。', 'Record not confirmed. Refresh before any further action.')
    }
  } finally {
    if (version === generation) busy.value = false
  }
}
watch([permitted, writable], clear, { flush: 'sync' })
onBeforeUnmount(clear)
</script>

<template>
  <Card v-if="permitted">
    <CardHeader>
      <CardTitle>{{ label('交付任务审核中心', 'Delivery review center') }}</CardTitle>
      <p class="text-sm text-muted-foreground">{{ label('查询处理中、待复核及撤权任务。复核分类不改变业务状态，不得直接重试。', 'Inspect in-flight, review and revocation tasks. Triage does not change workflow state; do not retry blindly.') }}</p>
    </CardHeader>
    <CardContent class="space-y-3">
      <form class="flex flex-wrap items-end gap-2" @submit.prevent="search">
        <label class="text-sm">{{ label('根订单 ID（留空查询全部）', 'Root order ID (blank for all)') }}
          <input v-model="root" inputmode="numeric" maxlength="16" :disabled="busy" class="mt-1 block rounded border bg-background p-2">
        </label>
        <Button type="submit" :disabled="busy">{{ label('查询 / 刷新', 'Search / refresh') }}</Button>
      </form>
      <p v-if="error" role="alert" class="text-sm text-red-600">{{ error }}</p>
      <p v-if="busy" role="status">{{ label('查询中…', 'Loading…') }}</p>
      <p v-else-if="loaded && !rows.length" class="text-sm text-muted-foreground">{{ label('本页没有待关注任务。', 'No attention tasks on this page.') }}</p>
      <label v-if="writable" class="block text-sm">{{ label('复核分类', 'Triage decision') }}
        <select v-model="decision" :disabled="busy" class="ml-2 rounded border bg-background p-2">
          <option v-for="v in ['needs_remote_check', 'escalate_finance', 'escalate_security']" :key="v" :value="v">{{ decisionLabel(v) }}</option>
        </select>
      </label>
      <div v-if="loaded && rows.length" class="overflow-x-auto">
        <table class="w-full text-left text-sm">
          <thead><tr class="border-b">
            <th class="p-2">{{ label('订单 / 商品项', 'Order / item') }}</th>
            <th class="p-2">{{ label('频道 / Bot', 'Channel / bot') }}</th>
            <th class="p-2">{{ label('授权 / 任务', 'Settlement / task') }}</th>
            <th class="p-2">{{ label('链接 / 成员回收', 'Invite / member cleanup') }}</th>
            <th class="p-2">{{ label('复核记录', 'Review record') }}</th>
          </tr></thead>
          <tbody><tr v-for="r in rows" :key="r.order_item_id + ':' + r.chat_id" class="border-b">
            <td class="p-2">{{ r.root_order_id }} / {{ r.child_order_id }}<div class="text-xs text-muted-foreground">{{ r.order_item_id }}</div></td>
            <td class="p-2">{{ r.chat_id }}<div class="text-xs text-muted-foreground">{{ r.bot_id }}</div></td>
            <td class="p-2">{{ r.settlement_state }}<div>{{ r.task_state }}</div></td>
            <td class="p-2">{{ r.invite_action || '—' }}<div>{{ r.member_action || '—' }}</div></td>
            <td class="p-2"><span v-if="r.review_decision">{{ decisionLabel(r.review_decision) }}</span><Button v-else-if="writable && canTriage(r)" size="sm" variant="outline" :disabled="busy" @click="triage(r)">{{ label('记录复核', 'Record review') }}</Button><span v-else>—</span></td>
          </tr></tbody>
        </table>
      </div>
      <div v-if="loaded" class="flex gap-2">
        <Button variant="outline" :disabled="busy || !previous.length" @click="prevPage">{{ label('上一页', 'Previous') }}</Button>
        <Button variant="outline" :disabled="busy || rows.length < 50" @click="nextPage">{{ label('下一页', 'Next') }}</Button>
      </div>
    </CardContent>
  </Card>
</template>
