<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

const props = withDefaults(defineProps<{ confirm?: boolean; modelValue?: boolean; disabled?: boolean }>(), {
  confirm: false,
  modelValue: false,
  disabled: false,
})
const emit = defineEmits<{ (e: 'update:modelValue', value: boolean): void }>()
const { locale } = useI18n()
const language = computed(() => String(locale.value).toLowerCase())
const words = computed(() => {
  if (language.value.startsWith('zh-tw') || language.value.startsWith('zh-hk') || language.value.includes('hant')) {
    return { title: '購買須知', body: '數位商品及永久會員一經售出，不支援退款。請確認商品內容後再購買。重複扣款、未交付及依法應處理的情況，請聯絡客服。', confirm: '我已閱讀並同意購買須知。' }
  }
  if (language.value.startsWith('zh')) {
    return { title: '购买须知', body: '数字商品及永久会员一经售出，不支持退款。请确认商品内容后再购买。重复扣款、未交付及依法应处理的情况，请联系客服。', confirm: '我已阅读并同意购买须知。' }
  }
  return { title: 'Purchase notice', body: 'All sales of digital products and lifetime memberships are final and non-refundable. Please review the product details before purchasing. Contact support for duplicate charges, non-delivery, or remedies required by law.', confirm: 'I have read and agree to the purchase notice.' }
})
function change(event: Event) {
  emit('update:modelValue', (event.target as HTMLInputElement).checked)
}
</script>

<template>
  <div class="w-full rounded-md border border-border bg-muted/40 p-3 text-sm leading-relaxed">
    <p class="font-semibold">{{ words.title }}</p>
    <p class="mt-1 text-muted-foreground">{{ words.body }}</p>
    <label v-if="props.confirm" class="mt-3 flex cursor-pointer items-start gap-2 font-medium">
      <input type="checkbox" class="mt-1 h-4 w-4 shrink-0" :checked="props.modelValue" :disabled="props.disabled" @change="change">
      <span>{{ words.confirm }}</span>
    </label>
  </div>
</template>
