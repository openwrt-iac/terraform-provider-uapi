# terraform-provider-uapi

Terraform / OpenTofu provider for [uapi](https://github.com/openwrt-iac/uapi), the native HTTP REST API for OpenWrt. It manages OpenWrt configuration through uapi's curated endpoints.

## Code and documentation style

- **Priorities, in order:** simplicity, maintainability, modularity, readability.
- **No em-dashes.** Applies to code, comments, docs, and commit messages.
- **Comments are rare.** Default to none. Naming and structure carry the meaning.
- **When a comment is necessary, explain why, not what.** The non-obvious constraint or gotcha, not a restatement of the code.
- **Commit messages are one line.**

### Branch + PR workflow

All code changes land via a PR, never via direct push to `main`. Cut a branch (`release/v<version>` for releases, `feat/<topic>` or `fix/<topic>` otherwise), push the branch, open the PR with `gh pr create --base main`, wait for CI to pass on the branch, then merge only when explicitly told. The PR is the reviewable diff; direct-pushing bypasses that gate even when CI passes locally. Force-with-lease is permitted on the branch, never on `main`. Tag-creation discipline is unchanged: signed annotated tag after merge, only when explicitly told to tag. Applies to every repo under the `openwrt-iac` org.

## Non-negotiable design decisions

1. **No `/raw`.** The provider only wraps uapi's curated endpoints. The `/raw/<package>/<id>` passthrough follows uci field names with no cross-release stability promise, which does not belong in managed Terraform state. Do not add resources or data sources backed by `/raw`.
2. **uapi is the source of truth.** After every write the provider reads the full response back into state, so server-side normalization (booleans, enum fallbacks, dropped empty lists) never drifts.
3. **The HTTP layer lives in one place.** `internal/client` owns auth, JSON, retry, and error decoding. Resources never build URLs by hand beyond the collection constant plus id, and never touch `net/http`.

## Architecture

```
main.go                       providerserver entry; address registry.terraform.io/openwrt-iac/uapi
internal/client/client.go     transport: bearer auth, 423/429 retry, idempotency key, cursor pagination, error envelope -> *APIError
internal/gen/                  code generator: openapi.json + descriptors.go overlay -> the <type>_*.go files below
internal/provider/
  provider.go                 schema (endpoint/token/insecure), Configure, registration (incl. ephemeral)
  helpers.go                  map<->tfsdk conversion (strVal/boolVal/int64Val/listVal, putStr/putBool/putInt64/putList), resolveImportID
  schema_helpers.go           shared attribute builders, diagsink
  ds_helpers.go               data-source attribute builders
  zz_generated_registration.go  (generated) the generated*() constructor slices
  <type>_resource.go          (generated) one CRUD resource per curated type, plus the system singleton
  <type>_data_source.go       (generated) lookup-by-id data sources
  token_ephemeral.go          uapi_token ephemeral resource (mint on Open, revoke on Close)
  field_scope.go              ModifyPlan/ValidateConfig logic behind the generated per-proto field table, and the PUT-or-PATCH choice
  whoami/healthz/diagnostics_data_source.go, dhcp_leases*_data_source.go, package*/authorized_key/cron_job/system_password   hand-written specials (not generated)
```

Each resource is a typed model with `tfsdk` tags, a `body()` (model -> request map) and a `read()` (response map -> model). Data sources reuse the resource model and its `read()`.

## Code generation

The curated CRUD/singleton resources and their data sources are **generated** by `internal/gen`
(`make gen`, or `go generate ./...` which runs it before tfplugindocs). Inputs:

- `internal/gen/openapi.json`: a vendored copy of uapi's spec. Field **names, types, `readOnly`,
  `writeOnly`** are read from here, so strict-int and snake_case changes within a uapi minor are
  picked up automatically by re-vendoring the spec and re-running `make gen`.
- The null-only `allOf` entries of a request schema (`if proto is one of [...] then these fields
  are null`) become a generated `fieldScope` table plus `ModifyPlan`/`ValidateConfig` methods
  (`internal/gen/scope.go`). Entries that only constrain, such as a field one proto requires, are
  left to uapi. The generator also appends "Applies only to proto ..." to each scoped field's
  description.
- `internal/gen/descriptors.go`: the hand-maintained overlay supplying what the spec cannot express:
  required-ness, nested `match` structure, the `runtime` sub-shape, and Optional-vs-Optional+Computed.
  A data source reuses the `Descs` text of its resource, so a sentence about the configuration, a
  plan or an apply goes in `WriteDescs`, which only the resource gives. Advice to the reader, such
  as "set it to `[]`", goes there too, and a field of a nested block takes its own `WriteDesc`. The
  generator fails only when such a text puts `the`, `a`, `an`, `next`, `each` or `every` before
  `configuration`, `plan` or `apply`, so no check finds the other cases.

The generator is **idempotent** (CI fails if committed output drifts from a fresh run) and must stay
that way: no `Date.now()`/random/map-iteration-order in emitted output. Do not hand-edit the
generated `<type>_resource.go`, `<type>_data_source.go`, `zz_generated_registration.go`, or the
generated `examples/` snippets; change `descriptors.go` (or the spec) and regenerate. The
hand-written specials are skipped by the generator and edited directly.

## Conventions that prevent bugs

- **Server-defaulted fields are `Optional + Computed`** with `UseStateForUnknown` (see the `optionalComputed*` helpers). Omitting them must not produce a perpetual diff against the value uapi fills in. New fields that the API defaults or normalizes follow this pattern; only genuinely caller-owned fields are plain `Required`/`Optional`.
- **Clear-on-omit fields are plain `Optional`** (the `optclear` kind -> `optionalString`, `optionalStringList`, `optionalInt64` or `optionalBool`, no Computed). Driven solely by the spec's `x-uapi-clear-on-omit` flag (uapi >= 2.2.3), which uapi sets only on caller-owned fields whose `fromUci` reads back null when absent (`section.X ?? null`, nullable type). Removing such a field from config clears the uci option: the value plans to null, the collection PUT drops it, and `mergeDelta` sends null. A singleton sends null through `clearOmitted` only for a key that the router or the prior state holds, because an older uapi refuses a key that it does not know, even as null. A field of the nested `match` takes its kind from `descriptors.go`, and the generator fails when that kind and the spec flag disagree. Do NOT make a server-defaulted field clear-on-omit (perpetual non-converging diff); the spec flag and uapi's lint enforce the split. Today: on `network_interface`, `netmask`, `gateway`, `broadcast`, `ip6gw`, `ip6prefix`, `username` and most of the proto `openvpn` options (its ports and timers are the integer ones); on `firewall_zone`, `input`, `output_policy` and `forward` (uapi 4.0); `instance` on `dhcp_host`, `dhcp_domain` and `dhcp_cname` (uapi 4.1); the rate and log options of the firewall rules, redirects and NAT rules with the dates and times of their `match`, `log_limit` of a zone, the odhcpd numbers of `dhcp_server`, five numbers of `dhcp_dnsmasq`, and `ieee80211w`, `time_zone` and the two `rrm_*` bools of `wireless_interface` (uapi 4.2).
- **A nullable field with a non-null spec `default` reads null for a refused value.** uapi 4.0 reads a firewall bool that fw4 cannot parse (`enabled 'YES'`), or an sqm integer that is no integer, as null, while an absent one reads the default. On a resource that updates with a PUT, the generator gives such an `optcomp` field `optionalComputed{Bool,Int64,String}NonNullState`, which plans unknown instead of copying a null prior: the PUT leaves the field out, uapi removes the refused value, and the read gives the default. With `UseStateForUnknown` the plan says null and Terraform reports "inconsistent result after apply". A merge PATCH leaves the field alone, so the singletons keep `UseStateForUnknown`.
- **A configured `[]` must survive a null read.** uci cannot store an empty list, so uapi drops `[]` on write and reads null back, while Terraform requires the applied value to equal the configured `[]`. Generated `read()` uses `listValKeepEmpty` with the planned or prior value (the nested `match` block starts from a copy of it for the same reason). A hand-written list attribute needs the same. Cost of missing this: from 3.0.0 to 3.0.1, `[]` failed every apply, and it was the only way to clear an Optional+Computed list.
- **A field that the planned proto does not take plans as null.** uapi (>= 3.2.0) refuses a value for such a field with 422 and leaves it out of a read. The generated `ModifyPlan` nulls each one that the configuration does not set, makes a field that enters scope on a proto switch unknown (`UseStateForUnknown` copies a null prior too, and the new proto can read a default: `nohostroute` is false on wireguard), and makes them all unknown when `proto` is unknown. `ValidateConfig` reports a configured one at plan time; both read the table the generator takes from the spec (see `field_scope.go`). Cost of missing this: an Optional+Computed field keeps its prior value through `UseStateForUnknown`, so provider 3.1 sent the old proto's fields on every proto switch and uapi 3.2 refused the PUT.
- **`body()` sends only known, non-null attributes.** Unknown computed values are omitted so the server applies its default. The `putX` helpers enforce this.
- **Updates use `PUT` (full replace),** matching Terraform's "plan is the complete desired state", except where the update is a merge `PATCH` (RFC 7396 through `mergeDelta`, so Terraform owns only the modelled footprint): the singletons; `network_interface` when `proto` stays the same (`fieldScope.patches`, see `field_scope.go`), so the pppoe `service`, a dhcp `reqopts` or the options of a 6in4 handler survive, while a proto switch stays a PUT; and since 3.3.0 the two wireless resources (`PatchUpdates` in the descriptor), where a PUT removes every uci option that the resource does not model and that LuCI wrote, such as a radio's `num_global_macaddr` or the 802.11k/v options, and a merge keeps them. Write-only secrets are safe under both methods: uapi keeps the stored secret for an absent key and for null, so `r0kh = []` stays the only way to remove the key holders.
- **A type change that crosses the list/scalar boundary needs a `SchemaVersion` bump and a `StateUpgrader`.** That boundary is the test, not "the type changed": Terraform's passthrough decoder coerces between JSON scalars (a stored `true` reads back as `"true"`, `"64"` as a number), so bool->string and string->number need nothing, while list<->string makes prior state undecodable and `plan` aborts naming a schema mismatch rather than the attribute. Verify with `tfprotov6.RawState.Unmarshal` before deciding. Set `SchemaVersion` on the descriptor (the generator emits the schema `Version`) and add the migration to `internal/provider/state_upgrades.go`; adding or removing an attribute needs neither. Because nothing stamped a version before 3.0.1, version-0 state is ambiguous, so upgraders normalize rather than convert and must be no-ops on the new shape. A scalar -> list upgrader must also accept what the old provider wrote after a refresh against the new uapi: `strVal` formats an unexpected array with `%v`, so `ip6prefix` arrived as `"[a b]"`. Cost of missing this: 3.0.0 could not read any 2.x state holding a `uapi_firewall_redirect`.
- **`id` is settable at create on collections (uapi >= 2.2.0).** `optionalComputedIDAttribute` makes it `Optional + Computed` with `RequiresReplace` + `UseStateForUnknown`: set it to choose the uci section name, omit it for a server ULID. It is sent create-only (`if create { putStr(out, "id", ...) }`, never on PUT/PATCH). Singletons keep the plain computed `id` (`computedIDAttribute`).

## Forward compatibility (the uapi major contract)

uapi keeps a major additive: within `/api/v4/` it may add response fields, optional request fields,
resources, error codes, and enum values, and only bumps the major for breaking changes (its own
`docs/versioning.md` enumerates what counts, with named carve-outs). One installation serves exactly
one major, so a provider major talks to exactly one uapi major. The
provider depends on that, so preserve these invariants:

- **Read responses into a map and pick known keys.** Never switch to strict struct decoding that
  errors on unknown fields; uapi adds response fields within a major and they must be ignored.
- **No client-side enum validation.** `target`, `proto`, `encryption`, and friends are plain
  strings validated server-side, so uapi can add allowed values within a major without a provider
  release. Schema descriptions list current values for humans only; do not add enum validators.
- **Branch on HTTP status, not the error `code` string.** `code`/`message` are surfaced in
  diagnostics, but control flow (e.g. 404 -> RemoveResource) keys off the status only.
- **Keep the client API-version-agnostic.** The major version lives in the user-supplied
  `endpoint` path; do not hardcode `/api/v4`.

**Version numbering:** the provider mirrors uapi. Provider `x.y.*` covers exactly the surface of
uapi `x.y.*` (major and minor track uapi; patch is the provider's own bugfix line). Tag releases
accordingly: a release covering uapi `1.2` is `v1.2.<patch>`. When uapi ships a new minor with new
resources or fields, the matching provider minor adds them; a breaking uapi major maps to a
provider major.

## Resource-specific gotchas

- **`uapi_system` is a singleton.** No id segment, no create/delete on the wire. Create and Update both `PATCH /system`; Delete is a no-op that only drops state.
- **`uapi_wireless_interface.key`, `r0kh` and `r1kh` are write-only.** uapi never returns them, so `read()` must leave the model's values untouched (preserving the planned value) and rely on the computed `has_key`, `has_r0kh` and `has_r1kh`. Do not map them out of the response. A PUT that leaves them out keeps them on the router, so only `r0kh = []` or `r1kh = []` removes the entries.
- **Import adopts (adopt-keep-name since uapi 2.2.0).** `importByID` (in `helpers.go`) wraps `resolveImportID`, which checks `managed` and `POST .../adopt`s an unmanaged section. A *named* section is adopted in place (the id is unchanged, no router mutation); only an *anonymous* `cfgXXXX` section is renamed to a stable id. `importByID` warns only when the id actually changed (`adopted && id != req.ID`). All resource `ImportState` methods are one-liners delegating to `importByID`. `name` on `uapi_network_interface` is deprecated in favour of the settable `id`; the generator emits a `DeprecationMessage` from the spec's `deprecated: true`.
- **423 locked is retried in the client,** honoring `Retry-After`. Do not add retry logic in resources.

## Testing

- `make test` runs unit tests: client behavior against `httptest` (423 retry, error envelope, 404, list) and the value-conversion helpers.
- `TestProviderSchema` drives the protocol server's `GetProviderSchema`, which validates every resource and data source schema at once. Run it after any schema change; it catches `Required`+`Computed` conflicts and nested-type mistakes.
- `make testacc` runs the `terraform-plugin-testing` acceptance suite (`TestAcc*`): it serves the provider in-process and drives a real terraform binary against an **in-process fake uapi** (`mock_uapi_test.go`), so it needs no router and runs in CI (the `acceptance` job). The fake is JSON-native and covers the curated CRUD/adopt/ETag/singleton/specials surface; extend it when a new pattern needs coverage. The suite tests *patterns* (flat CRUD + import, nested match, write-only secret, singleton, import-adopt, list + runtime data sources, the 1.2 resources), not every resource one by one.
- With `UAPI_ACC_ENDPOINT` and `UAPI_ACC_TOKEN` set, the `accTarget` tests run against that router instead. There, `TestAccAllResources` skips a case that uapi answers with `503 config_missing` or `init_script_missing`: the box does not have the package's config file or daemon. `accErrorCheck` does it through the framework's `ErrorCheck`, which runs before the step fails, and the deferred destroy still runs after the skip. It matches the code string, which is acceptable in a test helper only. Provider code branches on status. The network cases reconfigure the link that the run arrives over, so read `.github/workflows/live-acceptance.yml` before a run against a box that you reach only over the network.
- Quick end-to-end without acceptance tests: `make install`, point `TF_CLI_CONFIG_FILE` at `examples/dev.tfrc`, then `terraform validate` / `plan` in `examples/`.

## Docs

`docs/` is generated by `tfplugindocs` (`make docs` / `go generate ./...`) from the schema
attribute `Description`s and the snippets under `examples/` (`examples/provider/provider.tf`,
`examples/resources/<type>/{resource.tf,import.sh}`, `examples/data-sources/<type>/data-source.tf`).
Never hand-edit `docs/`; change the schema description or the example and regenerate. Give every new
attribute a `Description` (resources and data sources both) or its doc row will be blank. Commit the
regenerated `docs/` alongside the code change.

**Narrative guides** (the "Guides" section on the registry, e.g. the v1->v2 migration note) live in
`templates/guides/<name>.md.tmpl` and are rendered to `docs/guides/<name>.md` by tfplugindocs. Do
NOT write them directly into `docs/guides/`: tfplugindocs deletes any guide file that has no
`templates/guides/` source on the next `make docs`. Edit the `.md.tmpl` and regenerate.

## Source of truth for the API

The uapi contract is `build/openapi.json` in the uapi repo, with field defaults visible in its `src/resources/*.uc` (`fromUci`/`validate`) and write semantics in `src/lib/handler.uc`. When adding a resource, read those before writing the schema.
