import { StrictMode, Suspense, lazy, type ComponentType } from 'react'
import { createRoot } from 'react-dom/client'
import { BrowserRouter, Navigate, Route, Routes } from 'react-router'

import './index.css'
import { Loading } from './components/Layout'
import { About } from './routes/About'
import { Confirm } from './routes/Confirm'
import { Events } from './routes/Events'
import { Held } from './routes/Held'
import { Home } from './routes/Home'
import { LocalArea } from './routes/LocalArea'
import { Manage } from './routes/Manage'
import { NotFound } from './routes/NotFound'
import { Policies } from './routes/Policies'
import { Restaurant } from './routes/Restaurant'
import { Room } from './routes/Room'
import { Rooms } from './routes/Rooms'
import { Search } from './routes/Search'

/**
 * A route that loads its code when it is first visited, for the parts of the
 * app a guest browsing the inn never opens: the owner's console (one chunk, see
 * adminConsole.ts), the payment page with Stripe's components, and /health.
 * Everything a guest sees on the way to a booking stays in the entry bundle.
 *
 * A tab left open across a deploy asks for a chunk that no longer exists (the
 * server answers 404 for it). Reloading once fetches the new document and its
 * new chunks; the flag stops a chunk that is genuinely missing from reloading
 * forever.
 */
function deferred<M, K extends keyof M>(load: () => Promise<M>, name: K) {
  const flag = 'bh-chunk-reload'
  return lazy(() =>
    load().then(
      (module) => {
        sessionStorage.removeItem(flag)
        return { default: module[name] as ComponentType }
      },
      (error: unknown) => {
        if (!sessionStorage.getItem(flag)) {
          sessionStorage.setItem(flag, '1')
          window.location.reload()
          return new Promise<never>(() => {})
        }
        throw error
      },
    ),
  )
}

const adminConsole = () => import('./adminConsole')
const Account = deferred(adminConsole, 'Account')
const BookingDetail = deferred(adminConsole, 'BookingDetail')
const Bookings = deferred(adminConsole, 'Bookings')
const CalendarScreen = deferred(adminConsole, 'CalendarScreen')
const Collect = deferred(adminConsole, 'Collect')
const Console = deferred(adminConsole, 'Console')
const EmailCopy = deferred(adminConsole, 'EmailCopy')
const Enroll = deferred(adminConsole, 'Enroll')
const EventsEditor = deferred(adminConsole, 'EventsEditor')
const Inquiries = deferred(adminConsole, 'Inquiries')
const GuestFile = deferred(adminConsole, 'GuestFile')
const MenuEditor = deferred(adminConsole, 'MenuEditor')
const NewBooking = deferred(adminConsole, 'NewBooking')
const PageCopyEditor = deferred(adminConsole, 'PageCopyEditor')
const Rates = deferred(adminConsole, 'Rates')
const RoomsContent = deferred(adminConsole, 'RoomsContent')
const SettingsScreen = deferred(adminConsole, 'SettingsScreen')
const Today = deferred(adminConsole, 'Today')
const Pay = deferred(() => import('./routes/Pay'), 'Pay')
const Health = deferred(() => import('./routes/Health'), 'Health')

const root = document.getElementById('root')
if (!root) throw new Error('#root is missing from index.html')

createRoot(root).render(
  <StrictMode>
    <BrowserRouter>
      {/* Only the deferred routes above ever suspend. */}
      <Suspense fallback={<Loading what="the page" />}>
        <Routes>
          {/* The booking flow: search → results → room → confirm → hold. */}
          <Route path="/" element={<Home />} />
          <Route path="/search" element={<Search />} />
          <Route path="/rooms" element={<Rooms />} />
          <Route path="/rooms/:slug" element={<Room />} />
          <Route path="/book/:slug" element={<Confirm />} />

          {/*
            The rest of the marketing site. Every word on these comes out of the
            console rather than out of this repository, so they are structure with
            the owner's content in it — and structure that says "not yet" rather
            than inventing a sentence when there is none.
          */}
          <Route path="/restaurant" element={<Restaurant />} />
          <Route path="/events" element={<Events />} />
          <Route path="/local-area" element={<LocalArea />} />
          {/*
            The inn's own page: who runs it, where it is, and the form. The home
            page carried the first of those until it became a single screenful
            that does not scroll; the other two were only ever in the footer.
          */}
          <Route path="/about" element={<About />} />

          {/*
            Indexable, unlike the booking flow it belongs to: a guest looking for
            the cancellation terms after they have booked must be able to find
            them, and being asked to agree to something unfindable is what this
            page exists to stop.
          */}
          <Route path="/policies" element={<Policies />} />

          {/*
            Both keyed by booking code, unlike /book/:slug above, which is keyed
            by room. Paying is a step in the life of a booking, so it belongs
            beside the booking rather than beside the room that started it.
          */}
          <Route path="/bookings/:code" element={<Held />} />
          <Route path="/bookings/:code/pay" element={<Pay />} />

          {/*
            The manage-booking link from decision #19, and the one route a guest
            arrives at from outside the site. Singular "booking" so the address in
            an email reads as one stay rather than as a listing, and separate from
            /bookings/:code above because that one is the hold countdown and this
            one is a capability the token in the URL has to authorise.
          */}
          <Route path="/booking/:code" element={<Manage />} />

          {/*
            The owner's console (decision #15).

            /admin/enroll sits outside the gate on purpose: a phone accepting an
            invitation is by definition not signed in yet, and the single-use
            token in the fragment is what authorises it.

            Everything else is nested under <Console>, which gates on the session
            and renders the sign-in in place of the screen that was asked for
            rather than redirecting — so signing in lands where you were going.
          */}
          <Route path="/admin/enroll" element={<Enroll />} />
          <Route path="/admin" element={<Console />}>
            {/* What is happening at the inn today, which is what anybody opening
                the console without a specific reason came to find out. */}
            <Route index element={<Navigate to="/admin/today" replace />} />
            <Route path="today" element={<Today />} />

            {/* Operations. */}
            <Route path="bookings" element={<Bookings />} />
            <Route path="bookings/new" element={<NewBooking />} />
            <Route path="bookings/:code" element={<BookingDetail />} />
            {/* Keying in a card the guest is reading out over the telephone. */}
            <Route path="bookings/:code/collect" element={<Collect />} />
            <Route path="calendar" element={<CalendarScreen />} />
            {/*
              The guest list is the reservations search now — one box returning
              people and stays together. The address stays alive rather than
              404ing, because it is in the history of every phone that has used
              the console.
            */}
            <Route path="guests" element={<Navigate to="/admin/bookings" replace />} />
            <Route path="guests/:id" element={<GuestFile />} />
            <Route path="rates" element={<Rates />} />

            {/* Content — all of it the owner's. */}
            <Route path="rooms" element={<RoomsContent />} />
            <Route path="menu" element={<MenuEditor />} />
            <Route path="events" element={<EventsEditor />} />
            <Route path="inquiries" element={<Inquiries />} />
            <Route path="pages" element={<PageCopyEditor />} />
            <Route path="email" element={<EmailCopy />} />

            <Route path="settings" element={<SettingsScreen />} />
            <Route path="account" element={<Account />} />
          </Route>

          <Route path="/health" element={<Health />} />

          {/*
            Anything else. The server answers it with a 404 and this same
            document (internal/httpx/spa.go), so the guest gets the header and a
            way on, and a crawler gets a status that says there is nothing here.
          */}
          <Route path="*" element={<NotFound />} />
        </Routes>
      </Suspense>
    </BrowserRouter>
  </StrictMode>,
)
