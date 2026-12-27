import { vitePreprocess } from '@sveltejs/vite-plugin-svelte'

// Deprecated Svelte syntax that many components still use. It keeps working in
// Svelte 5, so its warnings are hidden to keep the others readable. New uses are
// hidden too: remove a code from the list once its last use is migrated.
const PENDING_DEPRECATIONS = new Set([
  'action_deprecated',
  'class_directive_deprecated',
  'const_tag_deprecated',
])

export default {
  compilerOptions: {
    warningFilter: warning => !PENDING_DEPRECATIONS.has(warning.code),
  },
  // Consult https://svelte.dev/docs#compile-time-svelte-preprocess
  // for more information about preprocessors
  preprocess: vitePreprocess(),
}
