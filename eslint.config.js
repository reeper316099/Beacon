import js from '@eslint/js'
import tseslint from 'typescript-eslint'
import globals from 'globals'

// Lints the UI (frontend/) and the extension SDK helpers. The app itself is Go (go vet).
export default tseslint.config(
  { ignores: ['**/dist/**', '**/node_modules/**', 'coverage/**'] },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  { languageOptions: { globals: { ...globals.node, ...globals.browser } } },
  {
    files: ['frontend/src/**'],
    rules: { '@typescript-eslint/no-explicit-any': 'off' },
  },
  {
    rules: {
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_' }],
      // Never execute shell strings or dynamic code anywhere in Beacon.
      'no-eval': 'error',
      'no-new-func': 'error',
    },
  },
)
