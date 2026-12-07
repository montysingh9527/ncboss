// The paid content membership is independent from account pricing levels.
// Until entitlement fulfillment is wired, it must remain an inactive draft.
export function membershipDraftOverrides(plan: 'ordinary' | 'lifetime') {
  if (plan !== 'lifetime') return {}
  return {
    membership_plan: 'lifetime' as const,
    purchase_type: 'member',
    min_purchase_quantity: 1,
    max_purchase_quantity: 1,
    is_active: false,
  }
}
