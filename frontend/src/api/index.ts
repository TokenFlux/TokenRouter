/**
 * index.ts exports browser API modules from one entry point. Domain API objects
 * retain their runtime exports, and selected local types remain available
 * alongside them.
 */

// Auth API
export { authAPI, isTotp2FARequired, type LoginResponse } from './auth'

// User APIs
export { keysAPI } from './keys'
export { usageAPI } from './usage'
export { userAPI } from './user'
export { redeemAPI, type RedeemHistoryItem } from './redeem'
export { userGroupsAPI } from './groups'
export { totpAPI } from './totp'
export * from './creative'
export { passkeyAPI, type PasskeyCredentialSummary } from './passkey'
export { default as announcementsAPI } from './announcements'

// Admin APIs
export { adminAPI } from './admin'
