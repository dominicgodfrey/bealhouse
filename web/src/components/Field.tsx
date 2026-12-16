import { cloneElement, useId, type ReactElement } from 'react'

/**
 * A labelled form field, the same on every form on the site.
 *
 * The three forms had three ways of saying which fields could be left empty:
 * a red star on the required ones (contact), "Optional." under the field
 * (events) and "(optional)" beside the label (booking). This is the booking
 * form's, everywhere: it is said once, beside the label where the eye already
 * is, and it marks the exception rather than the rule — most fields here are
 * required. The input's own `required` is what enforces it and what a screen
 * reader announces.
 *
 * The hint is read with the field, not only seen under it, through
 * `aria-describedby` on the control it is given.
 */
export function Field({
  label,
  hint,
  optional = false,
  children,
}: {
  label: string
  hint?: string
  /** Says "(optional)" after the label. */
  optional?: boolean
  /** The one control: an input, a select or a textarea. */
  children: ReactElement<{ 'aria-describedby'?: string }>
}) {
  const hintId = useId()

  return (
    <label className="flex flex-col gap-1">
      <span className="text-sm font-medium">
        {label}
        {optional && <span className="font-normal text-neutral-500"> (optional)</span>}
      </span>
      {hint ? cloneElement(children, { 'aria-describedby': hintId }) : children}
      {hint && (
        <span id={hintId} className="text-xs text-neutral-500">
          {hint}
        </span>
      )}
    </label>
  )
}
