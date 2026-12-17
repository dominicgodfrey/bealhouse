import { createHash, randomBytes } from 'node:crypto'

import type { BrowserContext } from '@playwright/test'
import { Client } from 'pg'

/**
 * The console, signed in, for a test that has to look at its screens.
 *
 * Signing in takes a passkey, which a headless browser does not have. So the
 * session row is written the way a finished sign-in writes it, and the browser
 * is handed the cookie. Everything after that is the real gate: the server
 * hashes the cookie and looks the row up on every request, as it would for a
 * phone.
 *
 * The account is the one already there, or a new one when the database has
 * none (CI's never does). The session is deleted again by close().
 */
export async function openConsole(): Promise<{
  signIn: (context: BrowserContext, origin: string) => Promise<void>
  close: () => Promise<void>
}> {
  const client = new Client({ connectionString: databaseURL() })
  await client.connect()

  let { rows } = await client.query<{ id: string }>('SELECT id FROM users ORDER BY id LIMIT 1')
  if (rows.length === 0) {
    ;({ rows } = await client.query<{ id: string }>(
      'INSERT INTO users (handle, name) VALUES ($1, $2) RETURNING id',
      [randomBytes(64), 'The Beal House'],
    ))
  }

  // The cookie carries the bytes in base64url and the row keeps their hash,
  // which is internal/admin's newToken.
  const bytes = randomBytes(32)
  const raw = bytes.toString('base64url')
  const hash = createHash('sha256').update(bytes).digest()
  await client.query(
    `INSERT INTO user_sessions (token_hash, user_id, expires_at, user_agent)
     VALUES ($1, $2, now() + interval '1 hour', 'e2e')`,
    [hash, rows[0].id],
  )

  return {
    async signIn(context, origin) {
      await context.addCookies([
        {
          name: 'bh_admin',
          value: raw,
          domain: new URL(origin).hostname,
          path: '/api/admin',
          httpOnly: true,
          secure: false,
          sameSite: 'Strict',
        },
      ])
    },
    async close() {
      await client.query('DELETE FROM user_sessions WHERE token_hash = $1', [hash]).catch(() => {})
      await client.end().catch(() => {})
    },
  }
}

/** The same database the server under test was started on (playwright.config.ts). */
export function databaseURL(): string {
  return (
    process.env.DATABASE_URL ??
    'postgres://bealhouse:bealhouse@localhost:5432/bealhouse?sslmode=disable'
  )
}
