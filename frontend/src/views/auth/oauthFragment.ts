import type { OAuthTokenResponse } from '@/api/auth'

// oauthFragment.ts parses callback URL fragments and extracts legacy OAuth token
// payloads shared by provider and generic OAuth callback views.

// parseOAuthFragmentParams reads callback parameters from window.location.hash,
// stripping the leading '#' and returning an empty collection without window.
export function parseOAuthFragmentParams(): URLSearchParams {
  const raw = typeof window !== 'undefined' ? window.location.hash : ''
  const hash = raw.startsWith('#') ? raw.slice(1) : raw
  return new URLSearchParams(hash)
}

// readOAuthFragmentTokenResponse reconstructs an OAuthTokenResponse from legacy
// callback fragment fields. Missing access tokens return null; expires_in is kept
// only when it parses as a positive finite integer.
export function readOAuthFragmentTokenResponse(params: URLSearchParams): OAuthTokenResponse | null {
  const accessToken = params.get('access_token')?.trim() || ''
  if (!accessToken) {
    return null
  }

  const response: OAuthTokenResponse = { access_token: accessToken }
  const refreshToken = params.get('refresh_token')?.trim() || ''
  if (refreshToken) {
    response.refresh_token = refreshToken
  }
  const expiresIn = Number.parseInt(params.get('expires_in')?.trim() || '', 10)
  if (Number.isFinite(expiresIn) && expiresIn > 0) {
    response.expires_in = expiresIn
  }
  const tokenType = params.get('token_type')?.trim() || ''
  if (tokenType) {
    response.token_type = tokenType
  }
  return response
}
