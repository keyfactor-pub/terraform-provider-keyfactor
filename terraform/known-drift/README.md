# known-drift lists

Documented gaps that `drift-check.sh` reports as `KNOWN-DRIFT` instead of failing on. A demo opts in
through `KNOWN_DRIFT_FILES` in its GNUmakefile; the lists here are shared by every demo that hits the
same provider gap, and a demo can also keep its own `known-drift.txt` next to its GNUmakefile.

Format (the full rules are in the header of `../drift-check.sh`):

    <scope> <resource_type>.<attribute> <reference>   # why

- scope: `post-import` (import-all leaves it and reconcile settles it), `final` (still there at the
  final drift-check, i.e. the demo has no reconcile step) or `both`.
- reference: `GH-<issue number>` for an existing GitHub issue, or `UNFILED:<slug>` for a gap that has no
  issue yet. The helper rejects an entry without one. When an issue is filed, replace the slug with
  `GH-<number>` everywhere it appears (`grep -rn UNFILED:<slug> terraform`).

An entry is a statement that the provider is expected to behave this way today, so remove it when the
gap is fixed. Write-only attributes (`csr`, `key_password`, `store_password`, ...) do not belong here:
they are on the helper's global allowlist.

| List | Gap | Used by |
|---|---|---|
| `store-import.txt` | `keyfactor_certificate_store` `server_use_ssl` / `server_username` read back null after import, and (Command 26+ only) `agent_identifier`, because Command 26 returns `AgentId: null` for every store (`UNFILED:store-import-v26-agent-identifier`) | store_container_demo, k8s_orchestrator_demo, release_validation_demo |
| `cert-import.txt` | `keyfactor_certificate` enrollment parameters and SAN lists after import | certificate_pfx_demo, certificate_csr_demo, release_validation_demo |
| `ca-import-noise.txt` | `keyfactor_certificate_authority` attributes Command returns as null plan as `(known after apply)` after import, because an imported CA plans an update when its configuration declares a write-only attribute (those are never in imported state); no reconcile step. A configuration that declares none no longer plans one (ImportState imports the secrets as null), so certificate_authority_demo no longer uses this list. Cause and evidence in the file header (`UNFILED:ca-import-writeonly-forces-update`) | ca_schedule_demo, ca_dcom_demo |
| `ca-import-noise-post-import.txt` | the same gap seen at the `post-import` check of a demo that reconciles (the reconcile apply settles it, so it is absent at its final check); only the attributes observed there | ca_ejbca_demo |
