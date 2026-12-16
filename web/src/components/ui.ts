/**
 * The public site's controls, written once.
 *
 * Every page used to spell its own buttons out, and they had drifted: a primary
 * action was 36px tall on one page and 44px on the next, three pages had no
 * hover, the disabled state was half opacity in one place, 60% in another and a
 * pale fill in a third, and no button had a focus ring of its own. These are the
 * one copy. A page that needs a button takes one of these and adds only what is
 * about where it sits (`self-start`, `w-full`), never how it looks.
 *
 * Plain class strings rather than components, so a `<Link>`, an `<a>` and a
 * `<button>` all take the same look without a wrapper that has to forward
 * every prop each of them accepts.
 *
 * The console does not use these: it has its own controls in
 * `routes/admin/ui.tsx`, in its own palette, for the reason index.css gives.
 */

/**
 * What every button shares. `min-h-11` is 44px, the smallest thing a thumb
 * reliably hits; the text is 14px, as it was everywhere already. The ring is
 * drawn outside the button, so it shows on the dark fill and on the light one
 * alike, and only for the keyboard.
 */
const control =
  'inline-flex min-h-11 items-center justify-center rounded-lg px-5 py-2.5 text-center text-sm font-medium transition-colors ' +
  'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-900 ' +
  'disabled:cursor-not-allowed disabled:opacity-50'

/** The one thing a screen is for: Search, Book, Hold, Pay, Send. */
export const buttonPrimary = `${control} bg-neutral-900 text-white hover:bg-neutral-700 disabled:hover:bg-neutral-900`

/**
 * The other choice beside a primary one, or a choice that should not be the
 * loud one (cancelling a booking). An outline rather than a fill, so it reads
 * as a button on the paper and inside a sienna panel alike; `neutral-400` is
 * the same edge every field has.
 */
export const buttonSecondary = `${control} border border-neutral-400 text-neutral-900 hover:border-neutral-600 hover:bg-black/5`

/** The confirming press of something that cannot be undone. */
export const buttonDanger = `${control} bg-red-700 text-white hover:bg-red-800 disabled:hover:bg-red-700`

/** A link inside a sentence: it takes the sentence's size and colour. */
export const inlineLink = 'underline underline-offset-4 hover:text-neutral-900'

/**
 * A link that stands on its own line — "Back to the inn", "See the room".
 *
 * Its text is 20px tall, so an invisible box is hung off it to make the target
 * 44px without moving anything around it, the same way the header's links do.
 */
export const quietLink =
  `relative text-sm text-neutral-600 ${inlineLink} ` +
  "after:absolute after:-inset-x-1 after:-inset-y-3 after:content-['']"

/**
 * A text field, a date, a number or a textarea.
 *
 * text-base and not text-sm: iOS zooms the whole page in when a focused
 * field's text is under 16px, and it does not zoom back out. Paper fill with a
 * `neutral-400` edge, so it reads as a field on the page and inside a sienna
 * panel (3:1 or better on either). py-3 makes it 48px.
 */
export const fieldInput =
  'w-full rounded-lg border border-neutral-400 bg-white px-3 py-3 text-base outline-none ' +
  'focus:border-neutral-900 focus:ring-2 focus:ring-neutral-900'

/**
 * A booking reference in a sentence: "BH-8GFGFN".
 *
 * Set in the site's own face, not the browser's monospace, which on most
 * machines is a different typeface at a different height and spaced the
 * hyphen out into "BH - 8GFGFN". The alphabet has no I, O, 0 or 1, so nothing
 * in it needs a slashed zero to be read out over the phone.
 */
export const reference = 'font-medium tracking-wide text-neutral-900 tabular-nums'

/**
 * A list run into a line — "Wifi · Shower · Bathtub" — that never starts a
 * line with its separator: the space before each dot does not break, so a
 * wrap comes after it instead.
 */
export function joinList(items: readonly string[]): string {
  return items.join(' · ')
}
