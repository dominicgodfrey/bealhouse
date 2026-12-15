/**
 * The owner's console, gathered into one module so that `main.tsx` can load it
 * lazily as one chunk. A guest never opens the console, and it used to be about
 * a fifth of the JavaScript every guest downloaded before the home page could
 * render.
 */
export { Account } from './routes/admin/Account'
export { BookingDetail } from './routes/admin/BookingDetail'
export { Bookings } from './routes/admin/Bookings'
export { CalendarScreen } from './routes/admin/CalendarScreen'
export { Collect } from './routes/admin/Collect'
export { Console } from './routes/admin/Console'
export { EmailCopy } from './routes/admin/EmailCopy'
export { Enroll } from './routes/admin/Enroll'
export { EventsEditor, Inquiries } from './routes/admin/EventsEditor'
export { GuestFile } from './routes/admin/Guests'
export { MenuEditor } from './routes/admin/MenuEditor'
export { NewBooking } from './routes/admin/NewBooking'
export { PageCopyEditor } from './routes/admin/PageCopyEditor'
export { Rates } from './routes/admin/Rates'
export { RoomsContent } from './routes/admin/RoomsContent'
export { SettingsScreen } from './routes/admin/SettingsScreen'
export { Today } from './routes/admin/Today'
