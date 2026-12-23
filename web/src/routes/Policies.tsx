import { useEffect } from 'react'
import { useLocation } from 'react-router'

import { inn } from '../lib/contact'
import { fetchPageCopy, fetchPolicyTerms, paragraphs, type PolicyTerms } from '../lib/site'
import { policySections, rules, tokenize, tokenValues } from '../lib/policies'
import { useAsync } from '../lib/useAsync'
import { ErrorNote, Layout, Loading, Prose, settled } from '../components/Layout'
import { Gallery, fromPagePhotos } from '../components/Gallery'
import { inlineLink } from '../components/ui'

/**
 * The Beal House policies — the page the booking flow asks you to agree to.
 *
 * **The numbers in the rules are never typed, here or in the console.** They
 * are read from `/api/policies`, which reads settings and
 * the pricing package — the same values `pricing.Quote` and `pricing.Refund`
 * use to decide what happens to a guest's money. A deposit split typed into a
 * text box drifts from the code the first time somebody changes one and not the
 * other, and the guest has the stale one in writing, having been asked to tick
 * a box next to it.
 *
 * Every section is editable in the console (Pages): the intro slot, and one
 * slot per section below. The figures in a section are `{tokens}` filled from
 * /api/policies, so edited wording still states what the code enforces.
 */
export function Policies() {
  const copy = useAsync(() => fetchPageCopy('policies'), [])
  const terms = useAsync(fetchPolicyTerms, [])
  // Each section is a console page slot; unwritten, it shows the shipped
  // wording. Fetched here rather than by Rules, so the page waits for all three
  // answers and draws once (A11Y-5): in turn, the intro arrived over a
  // "Loading" line that the rules then replaced at a different height.
  const written = useAsync(
    () => Promise.all(policySections.map((s) => fetchPageCopy(s.slug))),
    [],
  )
  const ready = settled(copy, terms, written)
  // All of it or none. A section that could not be fetched is not one the
  // owner has left unwritten: shown as if it were, a guest read, on the page
  // they are asked to agree to, terms the inn does not have.
  const failed = copy.error ?? terms.error ?? written.error

  return (
    <Layout title="Policies">
      <div className="flex flex-col gap-10">
        <h1 className="text-center text-3xl font-semibold tracking-tight sm:text-4xl">The Beal House policies</h1>

        {ready && !failed && copy.data && (
          <>
            {/*
              The page editor offers a gallery on every page, so this renders
              one — a control in the console that quietly does nothing is worse
              than a picture nobody adds.
            */}
            <Gallery photos={fromPagePhotos(copy.data.photos)} />
            {/*
              Left-aligned, unlike the marketing pages. This is a document to be
              read down rather than a page to be looked at, and the rules below
              are left-aligned — a centred preamble on top of them read as a
              different page entirely.
            */}
            <div className="mx-auto w-full max-w-2xl">
              <Prose
                heading={copy.data.heading}
                paragraphs={paragraphs(copy.data.body)}
                align="left"
              />
            </div>
          </>
        )}

        {!ready && <Loading what="the booking rules" page />}
        {ready && failed && (
          <ErrorNote
            error={failed}
            onAgain={() => {
              copy.reload()
              terms.reload()
              written.reload()
            }}
          />
        )}
        {ready && !failed && terms.data && written.data && (
          <Rules terms={terms.data} written={written.data} />
        )}
      </div>
    </Layout>
  )
}

function Rules({
  terms,
  written,
}: {
  terms: PolicyTerms
  written: Awaited<ReturnType<typeof fetchPageCopy>>[]
}) {
  // The forms and the confirm page link to `#privacy`. The browser tries the
  // anchor when the document loads, which is before the sections exist, so the
  // jump is made again once they render.
  const { hash } = useLocation()
  useEffect(() => {
    if (!hash) return
    document.getElementById(hash.slice(1))?.scrollIntoView()
  }, [hash])

  const values = tokenValues(terms)
  return (
    <div className="mx-auto flex w-full max-w-2xl flex-col gap-8">
      {policySections.map((section, i) => {
        const copy = written[i]
        const own = copy.written ? copy : null
        return (
          <Section key={section.slug} id={section.id} title={own?.heading || section.title}>
            {rules(own ? own.body : section.body).map((rule, j) => (
              <Rule key={j} label={rule.label}>
                <Filled text={rule.text} values={values} />
              </Rule>
            ))}
          </Section>
        )
      })}
    </div>
  )
}

/** A rule's text with its {tokens} replaced; email and phone become links. */
function Filled({ text, values }: { text: string; values: Record<string, string> }) {
  return (
    <>
      {tokenize(text).map((part, i) => {
        if (!part.token) return part.text
        const value = values[part.token]
        if (part.token === 'email' || part.token === 'phone') {
          const href = part.token === 'email' ? `mailto:${inn.email}` : inn.phoneHref
          return (
            <a key={i} href={href} className={inlineLink}>
              {value}
            </a>
          )
        }
        return value
      })}
    </>
  )
}

/** `id` is an anchor: the forms and the confirm page link straight to a section. */
function Section({ id, title, children }: { id?: string; title: string; children: React.ReactNode }) {
  return (
    <section id={id} className="flex flex-col gap-4 scroll-mt-6">
      {/* Left, with the rules under it. A centred heading over left-aligned
          body copy reads as two different pages stacked. */}
      <h2 className="border-b border-sienna-line pb-2 text-2xl font-semibold tracking-tight">
        {title}
      </h2>
      <dl className="flex flex-col gap-4">{children}</dl>
    </section>
  )
}

function Rule({ label, children }: { label?: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-1">
      {label && <dt className="font-medium">{label}</dt>}
      <dd className="text-neutral-700">{children}</dd>
    </div>
  )
}
