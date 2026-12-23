// The site's modules import each other without an extension, which Vite resolves
// and Node does not. Import this before importing one that does.
import { registerHooks } from 'node:module'

registerHooks({
  resolve(specifier, context, next) {
    try {
      return next(specifier, context)
    } catch (err) {
      if (!specifier.startsWith('.')) throw err
      return next(`${specifier}.ts`, context)
    }
  },
})
