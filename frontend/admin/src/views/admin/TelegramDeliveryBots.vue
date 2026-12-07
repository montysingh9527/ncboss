<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAdminAuthStore } from '@/stores/auth'
import TelegramDeliveryChannels from './TelegramDeliveryChannels.vue'
import TelegramDeliveryReview from './TelegramDeliveryReview.vue'
import { deliveryBotsAPI, type DeliveryBot, type BotAction, type WebhookState } from '@/api/deliveryBots'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'

const auth = useAdminAuthStore()
const { locale } = useI18n()
const zh = computed(() => String(locale.value).startsWith('zh'))
const label = (cn: string, en: string) => zh.value ? cn : en
const rows = ref<DeliveryBot[]>([])
const busy = ref(false)
const ready = ref(false)
const error = ref('')
const notice = ref('')
const webhookStates = ref<Record<number, WebhookState | undefined>>({})
const cursor = ref(0)
const previous = ref<number[]>([])
const editing = ref<DeliveryBot | undefined>()
const showForm = ref(false)
const name = ref('')
const token = ref('')
const permitted = (method: string, path = '') => auth.hasPermission(method + ':/admin/telegram/bots' + path)

async function load(after = cursor.value): Promise<boolean> {
  busy.value = true
  error.value = ''
  try {
    webhookStates.value = {}
    rows.value = await deliveryBotsAPI.list(after)
    cursor.value = after
    ready.value = true
    return true
  } catch {
    ready.value = false
    rows.value = []
    error.value = label('无法读取机器人配置，请检查后台接口、权限和服务状态。', 'Unable to load bots. Check API, permissions and service status.')
    return false
  } finally {
    busy.value = false
  }
}

function openForm(bot?: DeliveryBot) {
  editing.value = bot
  name.value = bot?.name ?? ''
  token.value = ''
  notice.value = ''
  showForm.value = true
}

function closeForm() {
  token.value = ''
  name.value = ''
  editing.value = undefined
  showForm.value = false
}

async function save() {
  if (busy.value || !ready.value || !name.value.trim() || !token.value.trim()) return
  if (editing.value ? !permitted('PUT', '/' + editing.value.bot_id) : !permitted('POST')) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    await deliveryBotsAPI.save(name.value.trim(), token.value.trim(), editing.value)
    closeForm()
    notice.value = label('配置已保存，机器人保持停用，需测试后启用。', 'Saved. Bot remains disabled until explicitly enabled.')
    previous.value = []
    await load(0)
  } catch {
    error.value = label('保存未确认，请刷新核对后再操作。', 'Save not confirmed. Refresh before retrying.')
  } finally {
    token.value = ''
    busy.value = false
  }
}

async function act(bot: DeliveryBot, action: BotAction) {
  if (busy.value || !ready.value || !permitted('POST', '/' + bot.bot_id + '/' + action)) return
  if (action !== 'test' && !window.confirm(action === 'enable'
    ? label('确认启用此机器人？', 'Enable this bot?')
    : label('确认停用此机器人？', 'Disable this bot?'))) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    delete webhookStates.value[bot.bot_id]
    await deliveryBotsAPI.action(bot, action)
    notice.value = action === 'test'
      ? label('连接测试通过，启用状态未改变。', 'Connection verified. Activation unchanged.')
      : label('操作已确认。', 'Operation confirmed.')
    await load()
  } catch {
    error.value = label('操作未确认，请刷新核对状态，不要重复提交。', 'Operation not confirmed. Refresh status before retrying.')
  } finally {
    busy.value = false
  }
}

async function inspectWebhook(bot: DeliveryBot) {
  if (busy.value || !ready.value || !permitted('GET', '/' + bot.bot_id + '/webhook')) return
  busy.value = true
  error.value = ''
  delete webhookStates.value[bot.bot_id]
  try {
    webhookStates.value[bot.bot_id] = await deliveryBotsAPI.webhookState(bot)
  } catch {
    error.value = label('无法核对回调状态，请检查部署配置。', 'Webhook state unavailable. Check deployment configuration.')
  } finally {
    busy.value = false
  }
}

async function registerWebhook(bot: DeliveryBot) {
  if (busy.value || !ready.value || !bot.enabled || webhookStates.value[bot.bot_id] !== 'unregistered' ||
      !permitted('POST', '/' + bot.bot_id + '/webhook')) return
  if (!window.confirm(label('确认注册真实 Telegram 回调？已有远端回调将阻止注册。', 'Register the real Telegram webhook? An existing remote webhook blocks registration.'))) return
  busy.value = true
  error.value = ''
  notice.value = ''
  delete webhookStates.value[bot.bot_id]
  let registrationFailed = false
  try {
    await deliveryBotsAPI.registerWebhook(bot)
    notice.value = label('注册已确认，尚需真实回调联调。', 'Registration confirmed. Live callback acceptance still required.')
  } catch {
    registrationFailed = true
  } finally {
    busy.value = false
  }
  await inspectWebhook(bot)
  if (registrationFailed) {
    error.value = label('注册未确认，请查询状态并人工复核，不要盲目重试。', 'Registration not confirmed. Inspect status and reconcile before retrying.')
  }
}

function webhookLabel(state?: WebhookState) {
  switch (state) {
    case 'unregistered': return label('未注册', 'Unregistered')
    case 'registering': return label('注册结果待核对', 'Registration pending review')
    case 'registered': return label('已注册（待真实联调）', 'Registered (live check pending)')
    case 'manual_review': return label('需人工复核', 'Manual review required')
    default: return label('未查询', 'Not checked')
  }
}

async function nextPage() {
  const last = rows.value[rows.value.length - 1]
  if (!last || busy.value) return
  const old = cursor.value
  if (await load(last.bot_id)) previous.value.push(old)
}

async function prevPage() {
  const target = previous.value[previous.value.length - 1]
  if (target === undefined || busy.value) return
  if (await load(target)) previous.value.pop()
}

onMounted(() => { void load() })
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-2xl font-bold">{{ label('Telegram 交付机器人', 'Telegram delivery bots') }}</h2>
        <p class="text-sm text-muted-foreground">{{ label('独立管理自动交付 Bot，连接测试不会自动启用。', 'Manage delivery bots independently. Testing does not enable them.') }}</p>
      </div>
      <div class="flex gap-2">
        <Button variant="outline" :disabled="busy" @click="load()">{{ label('刷新', 'Refresh') }}</Button>
        <Button v-if="permitted('POST')" :disabled="busy || !ready" @click="openForm()">{{ label('新增 Bot', 'Add bot') }}</Button>
      </div>
    </div>
    <p v-if="error" role="alert" class="rounded border p-3 text-sm text-red-600">{{ error }}</p>
    <p v-if="notice" role="status" class="rounded border p-3 text-sm">{{ notice }}</p>
    <Card v-if="showForm">
      <CardHeader><CardTitle>{{ editing ? label('更换 Token', 'Rotate token') : label('新增机器人', 'Add bot') }}</CardTitle></CardHeader>
      <CardContent>
        <form class="space-y-4" @submit.prevent="save">
          <label class="block text-sm">{{ label('名称', 'Name') }}
            <input v-model="name" class="mt-1 w-full rounded border bg-background p-2" maxlength="80" required :disabled="busy">
          </label>
          <label class="block text-sm">Bot Token
            <input v-model="token" type="password" autocomplete="off" spellcheck="false" class="mt-1 w-full rounded border bg-background p-2" maxlength="150" required :disabled="busy">
          </label>
          <p class="text-xs text-muted-foreground">{{ label('Token 仅用于本次提交，保存后不可查看。更换 Token 后必须重新启用。', 'Token is write-only. Rotating it disables the bot until re-enabled.') }}</p>
          <div class="flex gap-2">
            <Button type="submit" :disabled="busy || !ready">{{ label('保存', 'Save') }}</Button>
            <Button type="button" variant="outline" :disabled="busy" @click="closeForm">{{ label('取消', 'Cancel') }}</Button>
          </div>
        </form>
      </CardContent>
    </Card>
    <Card>
      <CardContent class="pt-6">
        <p v-if="!ready">{{ busy ? label('读取中…', 'Loading…') : label('服务未就绪', 'Service unavailable') }}</p>
        <p v-else-if="!rows.length" class="text-muted-foreground">{{ label('当前没有机器人配置。', 'No configured bots on this page.') }}</p>
        <div v-else class="overflow-x-auto">
          <table class="w-full text-left text-sm">
            <thead><tr class="border-b"><th class="p-2">{{ label('名称 / ID', 'Name / ID') }}</th><th class="p-2">{{ label('状态', 'Status') }}</th><th class="p-2">{{ label('操作', 'Actions') }}</th></tr></thead>
            <tbody>
              <tr v-for="bot in rows" :key="bot.bot_id" class="border-b">
                <td class="p-2">{{ bot.name }}<div class="text-xs text-muted-foreground">{{ bot.bot_id }}</div></td>
                <td class="p-2">{{ bot.enabled ? label('已启用', 'Enabled') : label('已停用', 'Disabled') }}<div class="text-xs text-muted-foreground">Webhook: {{ webhookLabel(webhookStates[bot.bot_id]) }}</div></td>
                <td class="p-2"><div class="flex flex-wrap gap-2">
                  <Button v-if="permitted('PUT', '/' + bot.bot_id)" size="sm" variant="outline" :disabled="busy" @click="openForm(bot)">{{ label('更换 Token', 'Rotate token') }}</Button>
                  <Button v-if="permitted('POST', '/' + bot.bot_id + '/test')" size="sm" variant="outline" :disabled="busy" @click="act(bot, 'test')">{{ label('测试连接', 'Test') }}</Button>
                  <Button v-if="!bot.enabled && permitted('POST', '/' + bot.bot_id + '/enable')" size="sm" :disabled="busy" @click="act(bot, 'enable')">{{ label('启用', 'Enable') }}</Button>
                  <Button v-if="permitted('GET', '/' + bot.bot_id + '/webhook')" size="sm" variant="outline" :disabled="busy" @click="inspectWebhook(bot)">{{ label('查询回调', 'Webhook status') }}</Button>
                  <Button v-if="bot.enabled && webhookStates[bot.bot_id] === 'unregistered' && permitted('POST', '/' + bot.bot_id + '/webhook')" size="sm" variant="outline" :disabled="busy" @click="registerWebhook(bot)">{{ label('注册回调', 'Register webhook') }}</Button>
                  <Button v-if="bot.enabled && permitted('POST', '/' + bot.bot_id + '/disable')" size="sm" variant="outline" :disabled="busy" @click="act(bot, 'disable')">{{ label('停用', 'Disable') }}</Button>
                </div></td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-if="ready" class="mt-4 flex gap-2">
          <Button variant="outline" :disabled="busy || !previous.length" @click="prevPage">{{ label('上一页', 'Previous') }}</Button>
          <Button variant="outline" :disabled="busy || rows.length < 50" @click="nextPage">{{ label('下一页', 'Next') }}</Button>
        </div>
      </CardContent>
    </Card>
    <TelegramDeliveryChannels />
    <TelegramDeliveryReview />
  </div>
</template>
