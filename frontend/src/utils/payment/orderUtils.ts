import type { OrderStatus, PaymentOrder } from '@/api/payment.types'
import { getLocale } from '@/i18n'

/**
 * orderUtils.ts formats order timestamps and evaluates shared order document eligibility
 * across buyer and administrator order tables and dialogs.
 */

/**
 * INVOICE_ELIGIBLE_ORDER_STATUSES lists the paid and refunded order states that can open
 * a Stripe invoice or receipt document.
 */
export const INVOICE_ELIGIBLE_ORDER_STATUSES: readonly OrderStatus[] = [
  'PAID',
  'RECHARGING',
  'COMPLETED',
  'PARTIALLY_REFUNDED',
  'REFUNDED',
]

/**
 * canOpenOrderInvoice reports whether an order is a Stripe order in an invoice-eligible
 * state. Null orders, non-Stripe payment types, and unpaid or failed states return false.
 */
export function canOpenOrderInvoice(
  order: Pick<PaymentOrder, 'payment_type' | 'status'> | null | undefined,
): boolean {
  if (!order || (order.payment_type || '').trim() !== 'stripe') return false
  return INVOICE_ELIGIBLE_ORDER_STATUSES.includes(order.status)
}

/**
 * formatOrderDateTime renders an order timestamp in the active interface locale. An empty
 * timestamp displays a dash so rows and dialogs can represent an event that has not
 * occurred.
 */
export function formatOrderDateTime(dateStr: string): string {
  if (!dateStr) return '-'
  return new Date(dateStr).toLocaleString(getLocale())
}
