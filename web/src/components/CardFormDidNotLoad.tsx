import { TryAgain } from './Layout'

/**
 * The card form could not be put on the page. Nothing has been charged — the
 * form is what charges — so the useful things to say are that and how to try
 * again. For both card forms, the guest's and the console's.
 */
export function CardFormDidNotLoad() {
  return (
    <div role="alert" className="flex flex-col gap-3 rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-800">
      <p>
        The card form did not load, so nothing has been charged. Check your connection, and if
        your browser blocks content from other sites, allow js.stripe.com for this page.
      </p>
      <TryAgain onPress={() => window.location.reload()} />
    </div>
  )
}
