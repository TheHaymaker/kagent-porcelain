// ESLint (flat config): the recommended JavaScript rules, React and its hooks,
// and jsx-a11y, which catches unlabeled controls and other accessibility
// mistakes before a person meets them. `npm run lint`.
import js from '@eslint/js';
import jsxA11y from 'eslint-plugin-jsx-a11y';
import react from 'eslint-plugin-react';
import reactHooks from 'eslint-plugin-react-hooks';
import globals from 'globals';

export default [
  { ignores: ['dist/', 'coverage/'] },
  js.configs.recommended,
  {
    files: ['server/**/*.js', 'test/**/*.js', '*.config.js'],
    languageOptions: { globals: globals.node },
  },
  {
    files: ['web/**/*.{js,jsx}', 'test/**/*.jsx'],
    ...react.configs.flat.recommended,
    languageOptions: {
      ...react.configs.flat.recommended.languageOptions,
      globals: globals.browser,
    },
    settings: { react: { version: 'detect' } },
  },
  { files: ['web/**/*.{js,jsx}', 'test/**/*.jsx'], ...react.configs.flat['jsx-runtime'] },
  { files: ['web/**/*.{js,jsx}', 'test/**/*.jsx'], ...reactHooks.configs.flat.recommended },
  { files: ['web/**/*.{js,jsx}', 'test/**/*.jsx'], ...jsxA11y.flatConfigs.recommended },
  {
    // This app has no TypeScript or PropTypes; props are checked by the tests.
    files: ['web/**/*.{js,jsx}', 'test/**/*.jsx'],
    rules: { 'react/prop-types': 'off' },
  },
];
