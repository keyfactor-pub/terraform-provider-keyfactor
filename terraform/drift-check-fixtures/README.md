# drift-check fixtures

Synthetic, hand-written `terraform show -json <plan>` documents (and known-drift lists) that
`../drift-check-selftest.sh` feeds to `../drift-check.sh`. They are NOT recorded lab output and
contain no real data: every "secret" is the obvious fake `SUPERSECRET-...`, which the selftest
asserts is never printed. Run them with `make -C terraform drift-check-selftest`.

| File | What it models |
|---|---|
| `noop.json` | nothing to change (a no-op managed resource, a data-source read) |
| `writeonly-only.json` | in-place updates that touch only write-only attributes, incl. `(known after apply)` ones |
| `known-store.json` | the post-import store gap: `server_use_ssl`, `server_username` (+ write-only `store_password`) |
| `drift.json` | a non-allowlisted change (`key_retention`) next to a write-only one |
| `unknown-leaf.json` | before == after, but an `after_unknown` leaf is true (top level and nested) |
| `replace-allowlisted.json` | a replace (`delete`+`create`) whose only changed attribute is write-only |
| `create.json` | a resource that would be created (state lost it) |
| `sensitive.json` | a non-allowlisted change whose before/after values are sensitive |
| `update-no-attr.json` | an `update` action in which no attribute difference is visible |
| `not-a-plan.json` | a `terraform show -json` STATE document, which must be rejected |
| `known-ok.txt` | a valid known-drift list (both scopes, GH- and UNFILED: references) |
| `known-no-ref.txt`, `known-bad-ref.txt`, `known-bad-scope.txt`, `known-extra-text.txt` | invalid lists, each of which must be rejected |
