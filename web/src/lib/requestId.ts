/**
 * A name for one request, random enough that two can never share one and nobody
 * can guess it.
 *
 * getRandomValues rather than randomUUID, which a browser offers only on a
 * secure page: the site is served over HTTPS, but a laptop reaching a
 * development server by its address on the network is not.
 */
export function newRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}
