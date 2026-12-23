// The site's modules import each other without an extension, which Vite resolves
// and Node does not. So do the Stripe package's directories. Import this before
// importing one that does.
import { registerHooks } from 'node:module'

registerHooks({
  resolve(specifier, context, next) {
    try {
      return next(specifier, context)
    } catch (err) {
      if (err.code === 'ERR_UNSUPPORTED_DIR_IMPORT') return next(`${specifier}/index.mjs`, context)
      if (!specifier.startsWith('.')) throw err
      return next(`${specifier}.ts`, context)
    }
  },
})
