import { userApi } from './client'
import { createDeliveryBindingAPI } from './deliveryBindingClient'

export type { DeliveryBindingStatus, DeliveryChallenge } from './deliveryBindingClient'
export const deliveryBindingAPI = createDeliveryBindingAPI(userApi)
