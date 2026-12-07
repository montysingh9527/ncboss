import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { userOrderAPI } from '../api'
import { useUserAuthStore } from '../stores/userAuth'
import { debounceAsync } from '../utils/debounce'
import { useConfirmDialog } from './useConfirmDialog'
import { toast } from './useToast'
import { useOrderDisplayHelpers } from './useOrderDisplayHelpers'

/**
 * 已登录用户订单详情逻辑（classic + vault 共用）。
 */
export function useOrderDetail() {
  const route = useRoute()
  const router = useRouter()
  const auth = useUserAuthStore()
  const { confirm: showConfirm } = useConfirmDialog()
  const { t } = useI18n()

  const loading = ref(true)
  const order = ref<any>(null)
  const fulfillmentDownloading = ref(false)
  const orderNo = computed(() => String(route.params.order_no || '').trim())
  const paymentReturn = computed(() => route.query.delivery === '1' && !!order.value && String(order.value.order_no) === orderNo.value)
  let requestVersion = 0
  let refreshTimer: ReturnType<typeof setTimeout> | undefined
  let remainingRefreshes = 12
  let mounted = false

  function stopDeliveryRefresh() {
    if (refreshTimer !== undefined) clearTimeout(refreshTimer)
    refreshTimer = undefined
  }

  function scheduleDeliveryRefresh() {
    stopDeliveryRefresh()
    if (!mounted || !paymentReturn.value || !['paid', 'fulfilling', 'partially_delivered'].includes(order.value?.status) || remainingRefreshes <= 0) return
    remainingRefreshes--
    refreshTimer = setTimeout(() => { void loadOrder(true) }, 5000)
  }

  const helpers = useOrderDisplayHelpers(order)

  const handleDownloadFulfillment = async (orderNo: string) => {
    if (fulfillmentDownloading.value) return
    fulfillmentDownloading.value = true
    try {
      const res = await userOrderAPI.downloadFulfillment(orderNo)
      const blob = new Blob([res.data], { type: 'text/plain; charset=utf-8' })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `fulfillment-${orderNo}.txt`
      a.click()
      URL.revokeObjectURL(url)
    } catch {} finally {
      fulfillmentDownloading.value = false
    }
  }

  const loadOrder = async (silent = false) => {
    const version = ++requestVersion
    const requestedOrder = orderNo.value
    const token = auth.token
    const account = auth.user?.id
    const current = () => mounted && version === requestVersion && requestedOrder === orderNo.value && token === auth.token && account === auth.user?.id
    if (!silent) loading.value = true
    try {
      const response = await userOrderAPI.detail(requestedOrder)
      if (!current()) return
      const result = response.data.data
      order.value = result && String(result.order_no) === requestedOrder ? result : null
    } catch {
      if (current() && !silent) order.value = null
    } finally {
      if (current()) {
        loading.value = false
        scheduleDeliveryRefresh()
      }
    }
  }

  const debouncedLoadOrder = debounceAsync(() => loadOrder(), 300)

  const cancelOrder = async () => {
    if (!order.value) return
    const confirmed = await showConfirm({
      title: t('orderDetail.cancel'),
      message: t('orderDetail.cancelConfirm'),
      confirmText: t('common.confirm'),
      cancelText: t('common.cancel'),
      variant: 'danger',
    })
    if (!confirmed) return
    try {
      await userOrderAPI.cancel(order.value.order_no)
      await debouncedLoadOrder()
    } catch {
      toast.error(t('orderDetail.cancelFailed'))
    }
  }

  onMounted(() => {
    mounted = true
    if (!orderNo.value) {
      router.push('/me/orders')
      return
    }
    void loadOrder()
  })

  watch(() => [orderNo.value, auth.token, auth.user?.id], () => {
    requestVersion++
    stopDeliveryRefresh()
    remainingRefreshes = 12
    order.value = null
    if (mounted && orderNo.value && auth.isAuthenticated) void loadOrder()
  }, { flush: 'sync' })

  onUnmounted(() => {
    mounted = false
    requestVersion++
    stopDeliveryRefresh()
    debouncedLoadOrder.cancel()
  })

  return {
    loading,
    order,
    paymentReturn,
    debouncedLoadOrder,
    cancelOrder,
    fulfillmentDownloading,
    handleDownloadFulfillment,
    ...helpers,
  }
}
