# axe-core, vendored

`axe.min.js` is [axe-core](https://github.com/dequelabs/axe-core) 4.14.1,
unchanged, from the npm package `axe-core@4.14.1`
(integrity `sha512-FHfa+lmNjQZfJz1q8wKqIDwC6DExcHt/pkjNQb09a3NPjCKg2rhu5qb2S4r76ASyFNNtuFooJpZe37OgudVGtQ==`).
It is the same version the web app's own axe scan uses (`@axe-core/playwright`
in `web/package.json`), so the Verifier and CI judge pages by the same rules.

browser-mcp embeds it (`go:embed`) and runs it in an isolated world of the
page, so the app under test cannot change its results; nothing is fetched at
run time. `a11y_test.go` checks the file's sha256, so a change here is
deliberate.

To update: download the new `axe-core` tarball from the npm registry, check
its `dist.integrity`, copy `axe.min.js`, `LICENSE` and
`LICENSE-3RD-PARTY.txt` here, and change `AxeVersion` and `axeSHA256` in
`a11y.go` and the version in this file. Keep it in step with
`@axe-core/playwright` in `web/package.json`.

axe-core is licensed under the Mozilla Public License 2.0 (`LICENSE`).
