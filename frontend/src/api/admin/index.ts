import dashboardAPI from './dashboard'
import usersAPI from './users'
import groupsAPI from './groups'
import providersAPI from './providers'
import proxiesAPI from './proxies'
import redeemAPI from './redeem'
import promoAPI from './promo'
import announcementsAPI from './announcements'
import settingsAPI from './settings'
import subscriptionsAPI from './subscriptions'
import usageAPI from './usage'
import geminiAPI from './gemini'
import antigravityAPI from './antigravity'
import grokAPI from './grok'
import qoderAPI from './qoder'
import userAttributesAPI from './userAttributes'
import errorPassthroughAPI from './errorPassthrough'
import apiKeysAPI from './apiKeys'
import scheduledTestsAPI from './scheduledTests'
import backupAPI from './backup'
import tlsFingerprintProfileAPI from './tlsFingerprintProfile'
import tlsFingerprintRouterAPI from './tlsFingerprintRouter'
import channelsAPI from './pricing'
import adminPaymentAPI from './payment'
import riskControlAPI from './riskControl'
import auditAPI from './audit'
import teamsAPI from './teams'

/**
 * index.ts collects administrator API objects into the shared adminAPI export
 * and re-exports selected response types for consumers that use this
 * administrator entry point.
 */

/**
 * adminAPI groups administrator API module objects under a single named export.
 */
export const adminAPI = {
  dashboard: dashboardAPI,
  users: usersAPI,
  groups: groupsAPI,
  providers: providersAPI,
  proxies: proxiesAPI,
  redeem: redeemAPI,
  promo: promoAPI,
  announcements: announcementsAPI,
  settings: settingsAPI,
  subscriptions: subscriptionsAPI,
  usage: usageAPI,
  gemini: geminiAPI,
  antigravity: antigravityAPI,
  grok: grokAPI,
  qoder: qoderAPI,
  userAttributes: userAttributesAPI,
  errorPassthrough: errorPassthroughAPI,
  apiKeys: apiKeysAPI,
  scheduledTests: scheduledTestsAPI,
  backup: backupAPI,
  tlsFingerprintProfiles: tlsFingerprintProfileAPI,
  tlsFingerprintRouters: tlsFingerprintRouterAPI,
  pricing: channelsAPI,
  payment: adminPaymentAPI,
  riskControl: riskControlAPI,
  audit: auditAPI,
  teams: teamsAPI,
}

// Re-export types used by components
export type { AuditLog } from './audit'
export type { BalanceHistoryItem } from './users'
