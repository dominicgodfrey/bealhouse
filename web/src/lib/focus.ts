import { useEffect, useRef } from 'react'

/**
 * Where focus goes in a two-step confirmation: "Cancel this booking", then
 * "Yes, cancel" beside a way back.
 *
 * Each press replaces the buttons with others, and focus was on the one that
 * went (A11Y-1). It fell to the page: a screen reader said nothing, and the
 * keyboard started again from the top of the page. So when the question
 * appears focus goes to its last button, the way back, which is also the safe
 * place for an Enter pressed twice; and when the question is put away it goes
 * to the button that asked it.
 *
 * `root` goes on an element holding the buttons in both states, and `press()`
 * is called by the handler that changes `asking`. Nothing moves when the screen
 * first draws, or when `asking` changes for any other reason.
 */
export function useConfirmFocus(asking: boolean) {
  const root = useRef<HTMLDivElement>(null)
  const pressed = useRef(false)

  useEffect(() => {
    if (!pressed.current) return
    pressed.current = false
    const buttons = root.current?.querySelectorAll<HTMLButtonElement>('button')
    if (!buttons?.length) return
    buttons[asking ? buttons.length - 1 : 0].focus()
  }, [asking])

  return {
    root,
    press: () => {
      pressed.current = true
    },
  }
}
