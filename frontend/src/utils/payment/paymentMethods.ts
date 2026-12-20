import type { IconName } from '@/components/icons/registry'
import alipayIcon from '@/assets/icons/alipay.svg'
import wxpayIcon from '@/assets/icons/wxpay.svg'
import stripeIcon from '@/assets/icons/stripe.svg'
import airwallexIcon from '@/assets/icons/airwallex.svg'
import infiniIcon from '@/assets/icons/infini.svg'
import paymentIcon from '@/assets/icons/payment.svg'

/**
 * paymentMethods.ts defines shared visible method ordering, built-in aliases, method
 * artwork, launch modes, and popup geometry. User checkout and administrator controls
 * import these browser-facing rules without needing provider credential schemas or
 * editable configuration fields.
 */
// METHOD_ORDER places built-in wallet methods before card gateways while callers retain custom
// methods after known entries.
export const METHOD_ORDER = [
  'alipay',
  'alipay_direct',
  'wxpay',
  'wxpay_direct',
  'stripe',
  'airwallex',
  'infini',
  'epusdt',
] as const

/**
 * isBuiltInAlipayMethod reports whether a method is an exact built-in Alipay alias.
 */
export function isBuiltInAlipayMethod(type: string): boolean {
  return type === 'alipay' || type === 'alipay_direct'
}

/**
 * isBuiltInWxpayMethod reports whether a method is an exact built-in WeChat alias.
 */
export function isBuiltInWxpayMethod(type: string): boolean {
  return type === 'wxpay' || type === 'wxpay_direct'
}

// Each method has either a local logo or a semantic icon for compact badges.
type PaymentMethodAppearance = {
  badgeClass: string // Background, foreground and inset edge for both themes.
} & ({ logo: string } | { icon: IconName })

const METHOD_APPEARANCES = new Map<string, PaymentMethodAppearance>([
  [
    'alipay',
    {
      logo: alipayIcon,
      badgeClass:
        'bg-sky-50 text-sky-800 ring-sky-600/15 dark:bg-sky-500/10 dark:text-sky-300 dark:ring-sky-400/20',
    },
  ],
  [
    'wxpay',
    {
      logo: wxpayIcon,
      badgeClass:
        'bg-emerald-50 text-emerald-800 ring-emerald-600/15 dark:bg-emerald-500/10 dark:text-emerald-300 dark:ring-emerald-400/20',
    },
  ],
  [
    'stripe',
    {
      logo: stripeIcon,
      badgeClass:
        'bg-violet-50 text-violet-800 ring-violet-600/15 dark:bg-violet-500/10 dark:text-violet-300 dark:ring-violet-400/20',
    },
  ],
  [
    'airwallex',
    {
      logo: airwallexIcon,
      badgeClass:
        'bg-orange-50 text-orange-800 ring-orange-600/15 dark:bg-orange-500/10 dark:text-orange-300 dark:ring-orange-400/20',
    },
  ],
  [
    'infini',
    {
      logo: infiniIcon,
      badgeClass:
        'bg-cyan-50 text-cyan-800 ring-cyan-600/15 dark:bg-cyan-500/10 dark:text-cyan-300 dark:ring-cyan-400/20',
    },
  ],
  [
    'epusdt',
    {
      icon: 'recharge',
      badgeClass:
        'bg-amber-50 text-amber-800 ring-amber-600/15 dark:bg-amber-500/10 dark:text-amber-300 dark:ring-amber-400/20',
    },
  ],
  [
    'easypay',
    {
      logo: paymentIcon,
      badgeClass:
        'bg-indigo-50 text-indigo-800 ring-indigo-600/15 dark:bg-indigo-500/10 dark:text-indigo-300 dark:ring-indigo-400/20',
    },
  ],
  [
    'card',
    {
      icon: 'creditCard',
      badgeClass:
        'bg-blue-50 text-blue-800 ring-blue-600/15 dark:bg-blue-500/10 dark:text-blue-300 dark:ring-blue-400/20',
    },
  ],
  [
    'link',
    {
      icon: 'link',
      badgeClass:
        'bg-teal-50 text-teal-800 ring-teal-600/15 dark:bg-teal-500/10 dark:text-teal-300 dark:ring-teal-400/20',
    },
  ],
])
const customMethod: PaymentMethodAppearance = {
  logo: paymentIcon,
  badgeClass: 'badge-gray ring-black/5 dark:ring-dark-500',
}

// Direct orders share their wallet's artwork. Keep the original method code
// for labels and filtering, and never match custom methods by substring.
export function paymentMethodAppearance(type: string): PaymentMethodAppearance {
  if (isBuiltInAlipayMethod(type)) type = 'alipay'
  if (isBuiltInWxpayMethod(type)) type = 'wxpay'
  return METHOD_APPEARANCES.get(type) ?? customMethod
}

// Image-only controls use the generic payment asset when no logo is available.
export function paymentMethodIconUrl(type: string): string {
  const appearance = paymentMethodAppearance(type)
  return 'logo' in appearance ? appearance.logo : paymentIcon
}

// Payment modes distinguish QR waiting, hosted popup launch, and the official Alipay redirect
// checkout configuration.
export const PAYMENT_MODE_QRCODE = 'qrcode'
export const PAYMENT_MODE_POPUP = 'popup'
export const PAYMENT_MODE_REDIRECT = 'redirect'

// Preferred dimensions leave room for the Alipay QR and account panels before available-screen
// bounds are applied.
const PAYMENT_POPUP_PREFERRED_WIDTH = 1250
const PAYMENT_POPUP_PREFERRED_HEIGHT = 900

/**
 * getPaymentPopupFeatures sizes and centers a checkout popup within available screen
 * dimensions. Environments without window use the preferred dimensions; callers pass the
 * returned string directly to window.open for payment launch.
 */
export function getPaymentPopupFeatures(): string {
  const screen = typeof window !== 'undefined' ? window.screen : null
  const availW = screen?.availWidth ?? PAYMENT_POPUP_PREFERRED_WIDTH
  const availH = screen?.availHeight ?? PAYMENT_POPUP_PREFERRED_HEIGHT
  // Leave space around the popup for window controls when the available desktop is smaller
  // than the preferred checkout size.
  const width = Math.min(PAYMENT_POPUP_PREFERRED_WIDTH, availW - 40)
  const height = Math.min(PAYMENT_POPUP_PREFERRED_HEIGHT, availH - 40)
  const left = Math.max(0, Math.floor((availW - width) / 2))
  const top = Math.max(0, Math.floor((availH - height) / 2))
  return `width=${width},height=${height},left=${left},top=${top},scrollbars=yes,resizable=yes`
}
