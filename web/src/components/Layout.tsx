import { useEffect, type ReactElement, type ReactNode } from 'react'
import { Link } from 'react-router'

import { ApiError } from '../lib/api'
import { inn, innAddressTown, tabBrand } from '../lib/contact'
import { buttonPrimary, inlineLink } from './ui'

/**
 * The header's and footer's links, with a tap area taller than their text.
 *
 * The text is 20px (header) and 16px (footer) tall, which is all a thumb had
 * to hit — the telephone number in the footer is the button on a phone, and it
 * was the smallest target on the site (SWEEPWEB-13). An invisible box hung off
 * each link takes the target to 36px and 40px without moving a pixel of the
 * layout; padding would have spread the rows apart where the nav wraps.
 */
const headerLink = "relative hover:text-neutral-900 after:absolute after:-inset-x-1 after:-inset-y-2 after:content-['']"
const footerLink = "relative hover:text-neutral-900 after:absolute after:-inset-x-1 after:-inset-y-3 after:content-['']"

/**
 * The site shell.
 *
 * Still deliberately plain: the words on every page come out of the console
 * rather than out of this repository. What this carries is the navigation — the
 * things the site is for besides booking a room — so a visitor who lands on a
 * room page from a search engine can find the restaurant.
 */
export function Layout({
  children,
  title,
  fills = false,
  backdrop,
}: {
  children: ReactNode
  /**
   * The page's name in the browser tab, after the inn's: "Rooms" makes
   * "Beal House · Rooms". The server writes the same title into the document
   * for the first load (`internal/httpx/meta.go`), and this keeps it true as
   * the visitor moves around without a reload. Undefined leaves the tab as it
   * is, for a page still loading its own name.
   */
  title?: string
  /**
   * Locks the page to the viewport: nothing scrolls. The home page and only the
   * home page — every other page is a document of unknown length, and `h-dvh`
   * on one of those hides whatever did not fit.
   */
  fills?: boolean
  /** Rendered edge to edge behind <main>. Only meaningful with `fills`. */
  backdrop?: ReactNode
}) {
  useEffect(() => {
    if (title) document.title = `${tabBrand} · ${title}`
  }, [title])

  return (
    // `site` is not a utility: it is where index.css redefines the neutral ramp
    // and `white` to the menu's paper and ink, for everything underneath. The
    // console renders no Layout, which is what keeps it out of the repaint.
    <div
      className={`site flex flex-col bg-white text-neutral-900 ${
        fills ? 'h-dvh overflow-hidden' : 'min-h-dvh'
      }`}
    >
      {/* shrink-0 on both bars: in a fixed-height column it is main that has
          room to give, not a header whose nav has wrapped.

          The rule under it is the menu's masthead rule, and the one place the
          accent appears on the site's chrome. The footer keeps the plain line,
          exactly as the colophon does on the sheet. */}
      <header className="shrink-0 border-b-2 border-barn">
        {/*
          gap-x-6 with a smaller gap-y: when the nav wraps under the wordmark on
          a narrow screen, a uniform gap-4 leaves it floating in the middle of
          nowhere. px-4 on a phone, px-6 from sm — six is a lot of a 375px
          screen to spend on margin.
        */}
        <div className="mx-auto flex max-w-5xl flex-wrap items-center justify-between gap-x-6 gap-y-2 px-4 py-4 sm:px-6">
          {/*
            The mark carries no words, so the name stays beside it and the image
            takes an empty alt rather than repeating what the link already says.

            Set as the menu sets its wordmark: Fraunces, light, uppercased and
            opened up. The uppercase is CSS and not the string — `inn.name` is
            "The Beal House" everywhere else and a screen reader should still
            hear it that way. `text-indent` matches the tracking, or the trailing
            letter-space pushes the whole thing left of where it looks centred.
          */}
          <Link
            to="/"
            className="flex items-center gap-3 font-serif text-base font-semibold tracking-[0.15em] uppercase [text-indent:0.15em]"
          >
            {/* width and height are the mark's own 211 × 58, for the ratio:
                without them the wordmark sat at the left edge and jumped right
                once the file arrived (SWEEPWEB-20). */}
            <img src="/logo.svg" alt="" width={211} height={58} className="h-6 w-auto" />
            {inn.name}
          </Link>

          {/* Named, both of them, so a screen reader's list of landmarks
              says which is which rather than "navigation" twice (A11Y-4). */}
          <nav aria-label="Main" className="flex flex-wrap gap-x-5 gap-y-1 text-sm text-neutral-600">
            <Link to="/rooms" className={headerLink}>
              Rooms
            </Link>
            <Link to="/restaurant" className={headerLink}>
              Restaurant
            </Link>
            <Link to="/events" className={headerLink}>
              Events
            </Link>
            <Link to="/local-area" className={headerLink}>
              Local area
            </Link>
            <Link to="/about" className={headerLink}>
              About
            </Link>
          </nav>
        </div>
      </header>

      {/* Focusable from script only: a client-side navigation puts focus here
          (main.tsx), so a screen reader starts reading the new page. No ring —
          nothing was activated, and a frame round the whole page would look
          like a fault.

          break-words: a web address in the owner's words can be longer than a
          phone is wide, and with nowhere to break it pushed the page sideways. */}
      <main
        tabIndex={-1}
        className={`break-words outline-none ${
          fills
            ? // isolate, or the backdrop's -z-10 stacks against the page and
              // disappears behind the white body. z-10, or the footer's links
              // lie over the open calendar where it reaches down to them: on a
              // phone, a tap on a day there rang the inn instead.
              'relative isolate z-10 min-h-0 flex-1'
            : 'mx-auto w-full max-w-5xl flex-1 px-4 py-8 sm:px-6'
        }`}
      >
        {backdrop && <div className="absolute inset-0 -z-10 overflow-hidden">{backdrop}</div>}
        {children}
      </main>

      {/* The address and telephone are on every page: somebody looking up how
          to reach the inn is on whichever page they happen to be on. */}
      <footer className="shrink-0 border-t border-neutral-200 bg-white">
        {/* text-sm on a phone too: at 12px the address and the number were the
            smallest words on the site, on the screen where the number is the
            button. */}
        <div className="mx-auto flex max-w-5xl flex-wrap items-center justify-between gap-x-6 gap-y-1 px-4 py-3 text-sm text-neutral-500 sm:px-6 sm:py-4">
          <p className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
            <span className="font-medium text-neutral-700">{inn.name}</span>
            {/* Only where the address follows on the same line. On a phone the
                address wraps under the name and the dot was left hanging at
                the end of the first line. */}
            <span aria-hidden="true" className="hidden sm:inline">
              ·
            </span>
            {/* Breaks only after the street, never inside the street or the
                town. Held as one unbroken line it was wider than a 320px
                phone, and every page but the home page scrolled sideways by
                the end of the postcode (P7-WEB-5). */}
            <span>
              <span className="whitespace-nowrap">{inn.street},</span>{' '}
              <span className="whitespace-nowrap">{innAddressTown}</span>
            </span>
          </p>

          <nav aria-label="Contact and policies" className="flex flex-wrap items-center gap-x-4 gap-y-0.5">
            {/* On the device most of this site is read on, the number is the
                button. */}
            <a href={inn.phoneHref} className={`whitespace-nowrap ${footerLink}`}>
              {inn.phone}
            </a>
            <Link to="/about" className={footerLink}>
              Contact us
            </Link>
            {/*
              The policies are linked from every page, not only from the box a
              guest ticks on the way to paying. Terms you can only reach at the
              moment you are asked to accept them are terms nobody can check
              afterwards.
            */}
            <Link to="/policies" className={footerLink}>
              Policies
            </Link>
          </nav>
        </div>
      </footer>
    </div>
  )
}

/**
 * The owner's prose for a page, rendered where it belongs.
 *
 * Nothing at all when nothing has been written — not a placeholder, not an
 * empty heading. A page with no copy shows its structure and its live data
 * (the rooms, the menu, the dates you can book) and simply does not have a
 * paragraph, which is honest and looks deliberate. A placeholder sentence about
 * the inn would be on the public internet until somebody remembered it.
 */
export function Prose({
  heading,
  paragraphs,
  align = 'center',
}: {
  heading?: string
  paragraphs?: string[]
  /**
   * Centred by default, which is what the marketing pages want. The policies
   * page asks for 'left': it is a document to be read down rather than a page
   * to be looked at, and its own sections are left-aligned, so a centred
   * preamble above them read as a different page.
   */
  align?: 'center' | 'left'
}) {
  if (!heading && !paragraphs?.length) return null

  // Each paragraph stays max-w-prose either way, which is what keeps the line
  // length readable. Left-aligned, the block starts where its container does
  // rather than centring itself inside it: on the policies page a centred
  // 65ch block began a few pixels right of the sections under it, and read as
  // a second column that did not quite line up.
  return (
    <div
      className={`flex flex-col gap-3 ${
        align === 'center' ? 'items-center text-center' : 'w-full text-left'
      }`}
    >
      {heading && <h2 className="text-2xl font-semibold tracking-tight">{heading}</h2>}
      {paragraphs?.map((paragraph, i) => (
        // whitespace-pre-line, so a single newline inside a paragraph is a line
        // break and a blank line is still a new paragraph. That is what lets the
        // owner type a list — the local area's eleven attractions and their
        // distances — without a markdown parser in this bundle.
        // w-full, or a centred paragraph is as wide as its longest word.
        <p key={i} className="w-full max-w-prose whitespace-pre-line text-neutral-700">
          {linkify(paragraph)}
        </p>
      ))}
    </div>
  )
}

/**
 * Turns bare URLs in the owner's prose into links, and nothing else.
 *
 * This is deliberately not the thin end of a markdown parser. It returns React
 * nodes — never HTML, never `dangerouslySetInnerHTML` — so every other
 * character in the copy is still text that React escapes, and the console
 * remains unable to put markup of its choosing on the public site. The only
 * element it can produce is an `<a>` whose href is built from the matched text
 * itself.
 *
 * The pattern matches `https://…`, `http://…` and `www.…` only, which is also
 * what excludes `javascript:` — the one scheme that would make a link an attack
 * rather than a link.
 */
const urlPattern = /\b(?:https?:\/\/|www\.)[^\s<>()]+[^\s<>().,;:!?]/gi

function linkify(text: string) {
  const out: (string | ReactElement)[] = []
  let last = 0

  for (const match of text.matchAll(urlPattern)) {
    const start = match.index
    if (start > last) out.push(text.slice(last, start))

    const shown = match[0]
    const href = shown.startsWith('www.') ? `https://${shown}` : shown
    out.push(
      <a
        key={start}
        href={href}
        target="_blank"
        // noreferrer as well as noopener: the target page has no business
        // knowing which page of the inn's site somebody left from.
        rel="noopener noreferrer"
        className={inlineLink}
      >
        {shown}
      </a>,
    )
    last = start + shown.length
  }

  if (last < text.length) out.push(text.slice(last))
  return out
}

/**
 * A consistent place for "we could not load this", so no screen invents one.
 *
 * An alert, so a screen reader says it the moment it appears — it usually
 * replaces the button that was just pressed, and silence there reads as nothing
 * having happened. The server's messages are written as clauses ("no such
 * room"); they are shown as sentences.
 *
 * `onAgain` asks for the same thing again, for something that failed to load:
 * the sentence for a lost connection says to try again, and there has to be
 * something on the page that does. Shown only where asking again could go
 * better, so not under "no such room".
 */
export function ErrorNote({ error, onAgain }: { error: Error; onAgain?: () => void }) {
  const note = (
    <p role="alert" className="rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-800">
      {sentence(error.message)}
    </p>
  )
  if (!onAgain || !mayPass(error)) return note
  return (
    <div className="flex flex-col gap-4">
      {note}
      <TryAgain onPress={onAgain} />
    </div>
  )
}

/** Whether a failure may be gone the next time: anything but a refusal of what was asked. */
function mayPass(error: Error): boolean {
  if (!(error instanceof ApiError)) return true
  return error.status === 0 || error.status === 429 || error.status >= 500
}

/** As wide as its words, wherever its column puts it. */
export function TryAgain({ onPress }: { onPress: () => void }) {
  return (
    <button type="button" onClick={onPress} className={`w-fit ${buttonPrimary}`}>
      Try again
    </button>
  )
}

/** "no such room" → "No such room." Leaves a finished sentence alone. */
function sentence(message: string): string {
  const text = message.trim()
  if (!text) return 'Something went wrong. Please try again.'
  const first = text[0].toUpperCase() + text.slice(1)
  return /[.!?…)]$/.test(first) ? first : `${first}.`
}

/**
 * "Loading the rooms…" while a screen's data is on its way.
 *
 * `page` is for the one that stands in for a whole page's body (A11Y-5). It
 * reserves a screen's height, so the footer starts below the fold and stays
 * there when the body arrives. Left at its own height, the footer sat at the
 * bottom of the screen and was thrown off it the moment the rooms or the menu
 * rendered, which is most of what a phone measured as layout shift.
 */
export function Loading({ what, page = false }: { what: string; page?: boolean }) {
  return (
    <p
      role="status"
      className={`py-12 text-center text-sm text-neutral-500 ${page ? 'min-h-dvh' : ''}`}
    >
      Loading {what}…
    </p>
  )
}

/**
 * Whether every load a page waits on has finished, one way or the other.
 *
 * The marketing pages fetch the owner's words and their own data separately,
 * and used to show each as it landed: the paragraphs arrived over the rooms
 * that had already drawn, or the events list over the inquiry form somebody
 * had started reading, and everything under them jumped down the screen
 * (A11Y-5). Waiting for all of them costs the few milliseconds between the
 * two answers and draws the page once, where it will stay.
 */
export function settled(...loads: { loading: boolean }[]): boolean {
  return loads.every((load) => !load.loading)
}

/**
 * A booking page that could not show the booking: an expired manage link, a
 * payment that cannot be opened, a server that did not answer.
 *
 * It used to be the red note on its own under the header — no heading, no
 * number to ring, no way on — which on the expired-link page (the one a guest
 * reaches from an old confirmation email) looked like the site had failed
 * rather than told them something. The heading is the page's own, so a
 * screen reader lands where it would on the working page.
 */
export function ErrorPage({
  heading,
  error,
  onAgain,
  children,
}: {
  heading: string
  error: Error
  /** Asks for the page again (ErrorNote). */
  onAgain?: () => void
  /** The way on: a link back to the booking, or to the front page. */
  children?: ReactNode
}) {
  return (
    <div className="flex max-w-2xl flex-col gap-4">
      <h1 className="text-2xl font-semibold tracking-tight">{heading}</h1>
      <ErrorNote error={error} onAgain={onAgain} />
      <p className="text-sm text-neutral-600">
        If you need a hand, call the inn at{' '}
        <a href={inn.phoneHref} className={`whitespace-nowrap ${inlineLink}`}>
          {inn.phone}
        </a>{' '}
        or email{' '}
        <a href={`mailto:${inn.email}`} className={inlineLink}>
          {inn.email}
        </a>
        .
      </p>
      {children}
    </div>
  )
}
