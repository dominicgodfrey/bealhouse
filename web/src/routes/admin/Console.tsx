import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, NavLink, Outlet, useLocation, useOutletContext } from 'react-router'

import { ApiError } from '../../lib/api'
import { fetchIdentity, beginSignIn, finishSignIn, signOut, type Identity } from '../../lib/admin'
import { useAsync, type Async } from '../../lib/useAsync'
import { authenticate, explain, passkeysSupported } from '../../lib/webauthn'
import { ErrorNote, Loading } from '../../components/Layout'
import { Button } from './ui'

/**
 * The console's frame, and the gate in front of it (decision #15).
 *
 * The gate is the session cookie and nothing else. There is no client-side
 * check of who the caller is and no route that hides a screen from an
 * unauthorised one — every endpoint under /api/admin is closed on the server,
 * so the worst a forged front end can do is show empty boxes.
 *
 * A 401 renders the sign-in **in place** rather than redirecting to a login
 * address. That keeps the URL the owner was heading for intact, so signing in
 * lands them where they were going, and it means a session expiring under an
 * open console is a prompt rather than a page that navigated out from under
 * them. The screen stays there behind the prompt, hidden, so that a booking
 * half taken with the guest on the line is still filled in when they are back.
 */
export function Console() {
  const [nonce, setNonce] = useState(0)
  const refresh = () => setNonce((n) => n + 1)

  const session = useAsync<Identity | null>(async () => {
    try {
      return await fetchIdentity()
    } catch (err) {
      // Not an error to display. Nobody is signed in, which is the ordinary
      // state of a console nobody has opened yet.
      if (err instanceof ApiError && err.status === 401) return null
      throw err
    }
  }, [nonce])

  // Whose console it is, kept while the session is asked about again. Another
  // person's name draws the screens afresh, and signing out lets them go.
  const [known, setKnown] = useState<Identity | null>(null)
  if (session.data && session.data.name !== known?.name) setKnown(session.data)
  const signedIn = session.data !== null

  const leave = () => {
    setKnown(null)
    refresh()
  }

  return (
    <Shell identity={session.data ?? undefined} onSignedOut={leave}>
      {session.loading ? (
        <Loading what="the console" />
      ) : session.error ? (
        // A console with no origin to verify a passkey against answers 503 with
        // a sentence saying so, worth putting on screen unchanged.
        <ErrorNote error={session.error} onAgain={refresh} />
      ) : (
        !signedIn && <SignIn onSignedIn={refresh} />
      )}
      {known && (
        <div key={known.name} hidden={!signedIn}>
          <Outlet context={{ identity: known, signedIn, refresh, leave } satisfies ConsoleContext} />
        </div>
      )}
    </Shell>
  )
}

export type ConsoleContext = {
  identity: Identity
  /**
   * Re-checks the session. A screen that gets a 401 mid-action calls this and
   * the gate closes, rather than each screen inventing its own way to say the
   * session has gone.
   */
  refresh: () => void
  /** False while the gate is shut and the screen is waiting, hidden, behind it. */
  signedIn: boolean
  /** Closes the gate and lets the screens go, for signing out on purpose. */
  leave: () => void
}

export function useConsole(): ConsoleContext {
  return useOutletContext<ConsoleContext>()
}

/**
 * `useAsync` for a console screen's own data, with the console's one answer
 * to a 401.
 *
 * The buttons routed a lapsed session through `report` and closed the gate,
 * but a screen *loading* behind a lapsed session put "Not signed in." in a red
 * box: a phone left open past its session, or signed out from another phone
 * with "Sign out everywhere", met that on the next tab it opened rather than
 * the passkey prompt (P7-WEB-1). The error is never shown; the gate takes over,
 * and what was refused is asked for again once it opens. Only that: a form is
 * filled in over what its screen had loaded, and loading it again would put the
 * typing back.
 */
export function useConsoleAsync<T>(
  load: () => Promise<T>,
  deps: unknown[],
  options?: { keep?: boolean },
): Async<T> {
  const { refresh, signedIn } = useConsole()
  const answer = useAsync(load, deps, options)
  const lapsed = answer.error instanceof ApiError && answer.error.status === 401

  useEffect(() => {
    if (lapsed && signedIn) refresh()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [lapsed])

  useEffect(() => {
    if (lapsed && signedIn) answer.reload()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [signedIn])

  return lapsed ? { ...answer, error: null } : answer
}

/**
 * The frame, signed in or not.
 *
 * Phone-first because that is where it is used: one column, tap targets that
 * do not need aiming, and a header that stays put so signing out is never a
 * scroll away.
 */
function Shell({
  children,
  identity,
  onSignedOut,
}: {
  children: ReactNode
  identity?: Identity
  onSignedOut?: () => void
}) {
  return (
    <div className="flex min-h-dvh flex-col bg-neutral-50 text-neutral-900">
      <header className="sticky top-0 z-10 border-b border-neutral-200 bg-white">
        <div className="mx-auto flex max-w-4xl items-center justify-between gap-4 px-4 py-3">
          <Link to="/admin" className="flex items-center gap-2.5 font-semibold tracking-tight">
            <img src="/logo.svg" alt="" className="h-5 w-auto" />
            Console
          </Link>
          {identity && onSignedOut && <SignOutButton onSignedOut={onSignedOut} />}
        </div>

        {identity && <Nav />}
      </header>

      {/* break-words: a guest's email address or a word in a message can be
          longer than a phone is wide, and would take the page with it. Inside
          a flex row it needs min-w-0 as well. */}
      <main className="mx-auto w-full max-w-4xl flex-1 px-4 py-6 break-words">{children}</main>
    </div>
  )
}

/**
 * One scrolling row on a phone rather than a menu behind a button. There are a
 * dozen screens and a phone shows five at a time, but a hamburger costs a tap on
 * every single navigation and hides which screen you are on — which is the thing
 * a one-handed user most needs to know.
 *
 * That only holds if the screen you are on is in view, so the row scrolls its
 * tab into sight whenever the screen changes: opened on Settings, the row used
 * to show Today to Rooms and no sign of where you were. On anything wider than
 * a phone the row wraps instead, since a laptop has the room to show every tab
 * and was cutting the last one in half.
 *
 * Operations first, then content, then the account: roughly the order of how
 * often a morning needs them.
 */
function Nav() {
  const row = useRef<HTMLElement>(null)
  const { pathname } = useLocation()

  useEffect(() => {
    row.current
      ?.querySelector('[data-current]')
      ?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  }, [pathname])

  // A guest's file is reached from a booking or the search on the bookings
  // screen, so that is the tab it belongs under.
  const inBookings = pathname.startsWith('/admin/guests')

  return (
    <nav
      ref={row}
      aria-label="Console"
      className="mx-auto flex max-w-4xl gap-1 overflow-x-auto px-4 pb-2 text-sm sm:flex-wrap sm:overflow-visible"
    >
      <Tab to="/admin/today">Today</Tab>
      <Tab to="/admin/bookings" active={inBookings}>
        Bookings
      </Tab>
      <Tab to="/admin/calendar">Calendar</Tab>
      <Tab to="/admin/rates">Rates</Tab>
      <Tab to="/admin/rooms">Rooms</Tab>
      <Tab to="/admin/menu">Menu</Tab>
      <Tab to="/admin/events">Events</Tab>
      <Tab to="/admin/inquiries">Messages</Tab>
      <Tab to="/admin/pages">Pages</Tab>
      <Tab to="/admin/email">Email</Tab>
      <Tab to="/admin/settings">Settings</Tab>
      <Tab to="/admin/account">Phones</Tab>
    </nav>
  )
}

function Tab({ to, active, children }: { to: string; active?: boolean; children: ReactNode }) {
  const { pathname } = useLocation()
  const current = active || pathname === to || pathname.startsWith(`${to}/`)

  return (
    <NavLink
      to={to}
      data-current={current || undefined}
      className={`rounded-lg px-3 py-2 font-medium whitespace-nowrap ${
        current ? 'bg-neutral-900 text-white' : 'text-neutral-600 hover:bg-neutral-100'
      }`}
    >
      {children}
    </NavLink>
  )
}

function SignOutButton({ onSignedOut }: { onSignedOut: () => void }) {
  const [working, setWorking] = useState(false)

  async function submit() {
    setWorking(true)
    // Whatever happens, re-check: signing out is idempotent on the server and
    // clears the cookie either way, so there is nothing here worth reporting.
    try {
      await signOut()
    } finally {
      setWorking(false)
      onSignedOut()
    }
  }

  return (
    <button
      type="button"
      onClick={submit}
      disabled={working}
      className="rounded-lg border border-neutral-300 px-3 py-2 text-sm font-medium disabled:opacity-60"
    >
      {working ? 'Signing out…' : 'Sign out'}
    </button>
  )
}

/**
 * One button, and nothing to type.
 *
 * The credential is discoverable, so the phone already holds the account handle
 * beside the key and offers both — there is no username field here because
 * there is nothing a person could usefully put in one.
 */
function SignIn({ onSignedIn }: { onSignedIn: () => void }) {
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      // Begun and finished inside the click. Browsers require a user gesture
      // for the prompt, and one that started on mount would be refused before
      // anybody saw it.
      await finishSignIn(await authenticate(await beginSignIn()))
      onSignedIn()
    } catch (err) {
      setError(explain(err))
    } finally {
      setWorking(false)
    }
  }

  return (
    <div className="flex flex-col gap-4 rounded-lg border border-neutral-200 bg-white p-5">
      <div className="flex flex-col gap-1">
        <h1 className="text-xl font-semibold tracking-tight">The Beal House console</h1>
        <p className="text-sm text-neutral-600">
          Sign in on a phone that has been set up for the console. It will ask for Face ID, a
          fingerprint, or your passcode.
        </p>
      </div>

      {error && <ErrorNote error={error} />}

      {passkeysSupported() ? (
        <Button kind="primary" onClick={submit} disabled={working}>
          {working ? 'Waiting for your phone…' : 'Sign in'}
        </Button>
      ) : (
        <ErrorNote
          error={
            new Error(
              'This browser cannot sign in to the console. Try it on your phone, or in an up-to-date Safari, Chrome or Firefox.',
            )
          }
        />
      )}
    </div>
  )
}
