import { Link } from 'react-router'

import { Layout } from '../components/Layout'
import { buttonPrimary, buttonSecondary, inlineLink } from '../components/ui'
import { inn } from '../lib/contact'

/**
 * An address that names nothing: a typo, an old link from the inn's previous
 * site that nobody redirected, or a room that has since been renamed.
 *
 * The server answers these with a 404 and this same document
 * (`internal/httpx/spa.go`), so a crawler drops the address while a person gets
 * the header, the footer and a way on rather than a blank page. Calm and short:
 * the guest has done nothing wrong, and the rooms are what most of them were
 * looking for.
 */
export function NotFound() {
  return (
    <Layout title="Page not found">
      <NotFoundNote heading="We could not find that page" />
    </Layout>
  )
}

/**
 * The body of the page, on its own, for a page that discovers it has nothing to
 * show only after it has asked — a room slug the API does not know.
 */
export function NotFoundNote({
  heading,
  text = 'The page may have moved, or the address may have a typo in it.',
}: {
  heading: string
  text?: string
}) {
  return (
    <div className="flex flex-col items-center gap-4 py-12 text-center">
      <h1 className="text-3xl font-semibold tracking-tight">{heading}</h1>
      <p className="max-w-prose text-neutral-700">
        {text} If you need a hand, call the inn at{' '}
        <a href={inn.phoneHref} className={`whitespace-nowrap ${inlineLink}`}>
          {inn.phone}
        </a>
        .
      </p>
      <div className="flex flex-wrap justify-center gap-3 pt-2">
        <Link
          to="/rooms"
          className={buttonPrimary}
        >
          See the rooms
        </Link>
        <Link
          to="/"
          className={buttonSecondary}
        >
          Back to the front page
        </Link>
      </div>
    </div>
  )
}
