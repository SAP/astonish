import type { CodeSecretType } from '@/api/code'

/** Display labels of project secret types. */
export const SECRET_TYPE_LABELS: Record<CodeSecretType, string> = {
  api_key: 'API key',
  bearer: 'Bearer token',
  basic: 'Username and password (basic)',
  password: 'Username and password',
  oauth_client_credentials: 'OAuth client credentials',
  raw_content: 'File content',
}
