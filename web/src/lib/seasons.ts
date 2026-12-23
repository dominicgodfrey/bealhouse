import type { RateChange, Season } from './console'

/**
 * Whether a save changed any night of the season saved. It can change none: a
 * season with a higher priority covers the same dates, or they are over, and
 * then this season's prices are not on the site however well it saved.
 *
 * The dates and not only the count, because a save also prices the days the
 * calendar has gained at its far end since it was last rebuilt.
 */
export function reaches(
  change: Pick<RateChange, 'nights' | 'firstNight' | 'lastNight'>,
  season: Pick<Season, 'startsOn' | 'endsOn'>,
): boolean {
  return (
    change.nights > 0 &&
    change.firstNight !== undefined &&
    change.lastNight !== undefined &&
    change.firstNight <= season.endsOn &&
    change.lastNight >= season.startsOn
  )
}
