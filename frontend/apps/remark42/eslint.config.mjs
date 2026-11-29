import tsParser from '@typescript-eslint/parser';
import tsPlugin from '@typescript-eslint/eslint-plugin';
import js from '@eslint/js';
import globals from 'globals';
import prettierRecommended from 'eslint-plugin-prettier/recommended';
import importPlugin from 'eslint-plugin-import';
import confusingBrowserGlobals from 'confusing-browser-globals';

const config = [
  {
    ignores: ['node_modules/**', 'public/**', 'coverage/**', 'dist/**'],
  },

  js.configs.recommended,

  // the general rules eslint-config-preact set, kept when the widget left preact; its React, hooks
  // and JSX rules went with the components they were for
  {
    languageOptions: {
      ecmaVersion: 2022,
      sourceType: 'module',
      globals: {
        ...globals.browser,
        ...globals.es2015,
        ...globals.node,
        expect: true,
        browser: true,
        global: true,
      },
    },
    rules: {
      'constructor-super': 'error',
      'no-caller': 'error',
      'no-const-assign': 'error',
      'no-delete-var': 'error',
      'no-dupe-class-members': 'error',
      'no-dupe-keys': 'error',
      'no-duplicate-imports': 'error',
      'no-else-return': 'warn',
      'no-empty-pattern': 'off',
      'no-empty': 'off',
      'no-iterator': 'error',
      'no-lonely-if': 'error',
      'no-multi-str': 'warn',
      'no-new-wrappers': 'error',
      'no-proto': 'error',
      'no-redeclare': 'error',
      'no-shadow-restricted-names': 'error',
      'no-shadow': 'off',
      'no-this-before-super': 'error',
      'no-undef-init': 'error',
      'no-unneeded-ternary': 'error',
      'no-unused-vars': ['error', { args: 'after-used', ignoreRestSiblings: true }],
      'no-useless-call': 'warn',
      'no-useless-computed-key': 'warn',
      'no-useless-concat': 'warn',
      'no-useless-constructor': 'warn',
      'no-useless-escape': 'warn',
      'no-useless-rename': 'warn',
      'no-var': 'warn',
      'no-with': 'error',
      strict: ['error', 'never'],
      'object-shorthand': 'warn',
      'prefer-arrow-callback': 'warn',
      'prefer-rest-params': 'warn',
      'prefer-spread': 'warn',
      'prefer-template': 'warn',
      radix: 'warn',
      'unicode-bom': 'error',
    },
  },

  {
    plugins: { import: importPlugin },
    rules: {
      'import/first': 'error',
      'import/no-amd': 'error',
      'import/no-anonymous-default-export': 'warn',
      'import/no-webpack-loader-syntax': 'error',
    },
  },

  {
    files: ['**/*.ts', '**/*.tsx'],
    languageOptions: {
      parser: tsParser,
    },
    plugins: { '@typescript-eslint': tsPlugin },
    rules: {
      'no-undef': 'off',
      'no-redeclare': 'off',
      'no-unused-vars': 'off',
      '@typescript-eslint/no-unused-vars': [
        'error',
        { argsIgnorePattern: '^_', varsIgnorePattern: '^_', caughtErrors: 'none', ignoreRestSiblings: true },
      ],
      '@typescript-eslint/no-explicit-any': 'error',
      '@typescript-eslint/no-unused-expressions': [
        'error',
        { allowShortCircuit: true, allowTernary: true, allowTaggedTemplates: true },
      ],
      '@typescript-eslint/no-use-before-define': ['error', { functions: false, classes: false, variables: false }],
      '@typescript-eslint/no-redeclare': 'error',
      '@typescript-eslint/no-array-constructor': 'error',
      '@typescript-eslint/no-useless-constructor': 'error',
      '@typescript-eslint/consistent-type-assertions': 'warn',
      // a ts-ignore comment hides whatever error turns up on its line later, not only the one it
      // was written for. An error that is expected is stated with ts-expect-error and a reason,
      // and that comment fails the type check once the error is gone
      '@typescript-eslint/ban-ts-comment': [
        'error',
        { 'ts-ignore': true, 'ts-nocheck': true, 'ts-expect-error': 'allow-with-description' },
      ],
      // esbuild and node strip types one file at a time without a type checker, so an unmarked
      // type-only import keeps its module in the bundle; marking them is what lets
      // `verbatimModuleSyntax` hold
      '@typescript-eslint/consistent-type-imports': ['error', { disallowTypeAnnotations: false }],
      'no-array-constructor': 'off',
      'no-useless-constructor': 'off',
      'no-use-before-define': 'off',
      'no-unused-expressions': 'off',
    },
  },

  {
    files: ['**/*.d.ts'],
    rules: {
      '@typescript-eslint/no-unused-vars': 'off',
      '@typescript-eslint/no-explicit-any': 'off',
    },
  },

  {
    files: ['**/*.@(test|spec).ts?(x)'],
    rules: {
      'import/first': 'off',
    },
  },

  prettierRecommended,

  // project rules that none of the shared configs above turn on. last in the array on purpose:
  // eslint-config-prettier, which prettierRecommended pulls in, switches several of them off
  {
    rules: {
      'prefer-arrow-callback': 'error',
      'no-restricted-globals': ['error', ...confusingBrowserGlobals],
      'no-restricted-properties': [
        'error',
        { object: 'require', property: 'ensure', message: 'Use import() instead.' },
        { object: 'System', property: 'import', message: 'Use import() instead.' },
      ],
      'no-restricted-syntax': ['warn', 'WithStatement'],
      // type imports are a separate statement by design here, so a module legitimately
      // appears twice: once for values and once for types
      'no-duplicate-imports': ['error', { allowSeparateTypeImports: true }],
      'array-callback-return': 'warn',
      'no-array-constructor': 'warn',
      eqeqeq: ['warn', 'smart'],
      'no-eval': 'warn',
      'no-extend-native': 'warn',
      'no-implied-eval': 'warn',
      'no-inner-declarations': 'error',
      'no-loop-func': 'warn',
      'no-new-func': 'warn',
      'no-script-url': 'warn',
      'no-self-compare': 'warn',
      'no-sequences': 'warn',
      'no-template-curly-in-string': 'warn',
      'no-throw-literal': 'warn',
      'no-extra-bind': 'warn',
      'no-extra-label': 'warn',
      'no-label-var': 'warn',
      'no-labels': ['warn', { allowLoop: true, allowSwitch: false }],
      'no-lone-blocks': 'warn',
      'no-object-constructor': 'warn',
      'no-octal-escape': 'warn',
      'no-unused-expressions': ['error', { allowShortCircuit: true, allowTernary: true, allowTaggedTemplates: true }],
      'no-use-before-define': ['warn', { functions: false, classes: false, variables: false }],
      'default-case': ['warn', { commentPattern: '^no default$' }],
    },
  },

  // the base rules above are the typescript-eslint versions' business on TS files
  {
    files: ['**/*.ts', '**/*.tsx'],
    rules: {
      'no-unused-expressions': 'off',
      'no-use-before-define': 'off',
      'default-case': 'off',
      'no-array-constructor': 'off',
    },
  },
];

export default config;
