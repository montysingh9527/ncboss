<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAdminAuthStore } from '@/stores/auth'
import { deliveryChannelsAPI, mappingPermissionPath, type ChannelMapping, type DeliveryChannel } from '@/api/deliveryChannels'
import { Button } from '@/components/ui/button'
import { Card, CardHeader, CardTitle, CardContent } from '@/components/ui/card'

const auth = useAdminAuthStore()
const { locale } = useI18n()
const label = (cn: string, en: string) => String(locale.value).startsWith('zh') ? cn : en
const canRead = computed(() => auth.hasPermission('GET:' + mappingPermissionPath))
const canWrite = computed(() => auth.hasPermission('PUT:' + mappingPermissionPath))
const product = ref('')
const sku = ref('')
const current = ref<ChannelMapping | null>(null)
const rows = ref<{ chat: string; bot: string }[]>([])
const busy = ref(false)
const error = ref('')
const notice = ref('')

function invalidate() {
  current.value = null
  rows.value = []
  error.value = ''
  notice.value = ''
}

function parseID(value: string, negative = false): number {
  const pattern = negative ? /^-[1-9][0-9]*$/ : /^[1-9][0-9]*$/
  const id = Number(value)
  if (!pattern.test(value) || !Number.isSafeInteger(id) || Math.abs(id) >= 2 ** 52) throw new Error('Invalid ID')
  return id
}

async function load() {
  if (busy.value || !canRead.value) return
  invalidate()
  busy.value = true
  try {
    const m = await deliveryChannelsAPI.current(parseID(product.value), parseID(sku.value))
    current.value = m
    rows.value = m.channels.map(c => ({ chat: String(c.chat_id), bot: String(c.bot_id) }))
  } catch {
    error.value = label('无法读取配置，请核对商品与 SKU ID、权限及服务状态。', 'Unable to read configuration. Check product and SKU IDs, permissions and service.')
  } finally {
    busy.value = false
  }
}

function add() {
  if (current.value && canWrite.value && !busy.value && rows.value.length < 32) rows.value.push({ chat: '', bot: '' })
}

async function save() {
  const m = current.value
  if (!m || busy.value || !canWrite.value) return
  let items: DeliveryChannel[]
  try {
    items = rows.value.map(row => ({ chat_id: parseID(row.chat, true), bot_id: parseID(row.bot) }))
    if (!items.length || new Set(items.map(c => c.chat_id)).size !== items.length) throw new Error('Invalid channels')
  } catch {
    error.value = label('请填写有效的数字频道 ID 和 Bot ID，且频道不得重复。', 'Use valid numeric chat and bot IDs. Duplicate channels are not allowed.')
    return
  }
  if (!window.confirm(label('确认保存新版本？系统将验证真实频道权限，旧配置版本保留。', 'Save a new revision? Real channel permissions will be verified and old revisions retained.'))) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    const result = await deliveryChannelsAPI.configure(m, items)
    current.value = result
    rows.value = result.channels.map(c => ({ chat: String(c.chat_id), bot: String(c.bot_id) }))
    notice.value = label('配置版本已保存。此操作不会自动开启商品销售或交付。', 'Configuration saved. This does not activate sales or delivery.')
  } catch {
    current.value = null
    rows.value = []
    error.value = label('保存未确认。请重新查询，不要重复提交。检查 Bot 频道管理员权限。', 'Save not confirmed. Reload before retrying. Check bot channel administrator rights.')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Card v-if="canRead">
    <CardHeader><CardTitle>{{ label('商品频道交付配置', 'Product channel delivery configuration') }}</CardTitle></CardHeader>
    <CardContent class="space-y-4">
      <p class="text-sm text-muted-foreground">{{ label('按商品 ID 与 SKU ID 精确配置私密频道。请先在 Telegram 添加并启用交付 Bot，授予邀请与移除成员权限。', 'Configure private channels by exact product and SKU IDs. Add and enable the delivery bot with invite and member restriction rights first.') }}</p>
      <div class="grid gap-3 sm:grid-cols-2">
        <label class="text-sm">{{ label('商品 ID', 'Product ID') }}
          <input v-model="product" inputmode="numeric" class="mt-1 w-full rounded border bg-background p-2" :disabled="busy" @input="invalidate">
        </label>
        <label class="text-sm">SKU ID
          <input v-model="sku" inputmode="numeric" class="mt-1 w-full rounded border bg-background p-2" :disabled="busy" @input="invalidate">
        </label>
      </div>
      <Button type="button" variant="outline" :disabled="busy" @click="load">{{ label('查询配置', 'Load configuration') }}</Button>
      <p v-if="error" role="alert" class="text-sm text-red-600">{{ error }}</p>
      <p v-if="notice" role="status" class="text-sm">{{ notice }}</p>
      <div v-if="current" class="space-y-3 border-t pt-4">
        <p class="text-sm">{{ label('当前版本', 'Current revision') }}: {{ current.version }}</p>
        <div v-for="(row, i) in rows" :key="i" class="grid gap-2 sm:grid-cols-[1fr_1fr_auto] sm:items-end">
          <label class="text-sm">{{ label('私密频道 ID（负数）', 'Private channel ID (negative)') }}
            <input v-model="row.chat" class="mt-1 w-full rounded border bg-background p-2" :disabled="busy || !canWrite">
          </label>
          <label class="text-sm">Bot ID
            <input v-model="row.bot" inputmode="numeric" class="mt-1 w-full rounded border bg-background p-2" :disabled="busy || !canWrite">
          </label>
          <Button v-if="canWrite" type="button" variant="outline" :disabled="busy" @click="rows.splice(i, 1)">{{ label('移除', 'Remove') }}</Button>
        </div>
        <div v-if="canWrite" class="flex flex-wrap gap-2">
          <Button type="button" variant="outline" :disabled="busy || rows.length >= 32" @click="add">{{ label('添加频道', 'Add channel') }}</Button>
          <Button type="button" :disabled="busy || !rows.length" @click="save">{{ label('验证并保存新版本', 'Verify and save revision') }}</Button>
        </div>
      </div>
    </CardContent>
  </Card>
</template>
