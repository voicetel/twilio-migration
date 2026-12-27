# Development guide — twilio-migration

How the tool is built, what each migrator covers, and how to add one. Every
migratable VoiceV1/Conversations/Assistants resource has a migrator;
`twilio-migration --coverage` shows the live matrix. See "Extending the tool"
below if a new create-capable resource appears in a future SDK release.

---

## What this tool is

A CLI that copies **account configuration** from a Twilio account to a VoiceML
account. It **reads** from Twilio with the official
[`twilio-go`](https://github.com/twilio/twilio-go) SDK and **writes** to VoiceML
with the official [`voiceml-go-sdk`](https://github.com/voicetel/voiceml-go-sdk)
(`github.com/voicetel/voiceml-go-sdk`). VoiceML's REST API is Twilio-compatible,
so field shapes line up.

It does **not** migrate historical usage records (call/message logs) — those are
Twilio Bulk Export's domain and are not importable configuration.

- Module: `github.com/voicetel/twilio-migration`
- Repo: `github.com/voicetel/twilio-migration` (PUBLIC)
- Go: 1.26+
- Version policy: the tool version (`internal/version.Version`) tracks the
  VoiceML OpenAPI/SDK version; a test fails the build if it drifts from the
  linked `voiceml-go-sdk` `Version`. Currently **0.9.22**.

## Architecture

```
Twilio ──(twilio-go: read)──▶ migrate.Migrator ──(voiceml-go-sdk: write)──▶ VoiceML
```

- `internal/config` — resolve credentials from env, else prompt (injectable
  `Prompter`; secrets read no-echo).
- `internal/migrate` — the `Migrator` interface, the runner, one file per
  resource, and the **coverage gate** (`coverage.go` + `coverage_test.go`).
- `cmd/twilio-migration` — CLI (`--dry-run`, `--only`, `--coverage`,
  `--version`, `--yes`, `--voiceml-base-url`).

`internal/migrate/clients.go` holds `Clients`: one source sub-client per
twilio-go package (2010 API, Messaging v1, Voice v1 and v2, Conversations v1,
Routes v2), the in-repo Assistants reader, and the VoiceML client. Add new source
sub-clients there, and to `newWiringTestClients` in `wiring_test.go`, if a
resource lives in yet another twilio-go package.

## Current status (implemented ✅)

In run order. The README's table says what each one copies; each type's comment
lists the fields and what is left out, with the reason.

| Migrator name | File | Matched by | Notes |
|---|---|---|---|
| `applications` | `applications.go` | friendly name | also provides `applicationBindings`, which `phone-numbers` re-points bindings with |
| `phone-numbers` | `phonenumbers.go` | number | home of `deref` and `nonEmpty` |
| `sip-trunking` | `sip.go`, `domainname.go`, `password.go` | domain name, list name, username, IP address | `voiceMLDomainName` translates domain names; lists and mappings are bridged by the list's SID, which is also the mapping's SID on both platforms |
| `messaging` | `messaging.go` | friendly name; pool entries by number | the pool of a service that exists is completed too |
| `queues` | `queues.go` | friendly name | |
| `ip-records` | `iprecords.go` | IP address and prefix length | VoiceML 0.9.22 refuses every create with 403/20003; home of `listAllVoiceV1`, which reads all pages of a Voice v1 list |
| `connection-policies` | `connectionpolicies.go` | friendly name; targets by SIP URI | |
| `byoc-trunks` | `byoctrunks.go` | friendly name | sets each SIP domain's `ByocTrunkSid` afterwards, since domains are created before trunks; home of `bridgedSID` |
| `source-ip-mappings` | `sourceipmappings.go` | IP record and domain | |
| `inbound-regions` | `inboundregions.go` | number, domain name | updates only; a 404 from Routes v2 means the default region |
| `dialing-permissions` | `dialingpermissions.go` | country code | one bulk update with the countries that differ |
| `recording-configurations` | `recordingconfigs.go` | unique name | reads Twilio with its own response type, because twilio-go's leaves out `id` and `unique_name` |
| `conversations` | `conversations.go` | unique or friendly name, identity, address | the unscoped API is a view of the account's default Service, so the Configuration is applied before roles, users and conversations |
| `conversation-services` | `conversations_services.go` | as `conversations` | runs the steps of `conversations` on each Service through adapters |
| `assistants` | `assistants.go`, `assistants_source.go` | name | see "The Assistants reader" |
| `api-keys` | `apikeys.go` | friendly name and count | in `OptIn()`, not in `Default()` |

The coverage gate is `coverage.go` with `coverage_test.go`: `Inventory()` is the
authoritative status list, and the test fails when it and the registered
migrators disagree.

- All four packages (`cmd/twilio-migration`, `internal/config`,
  `internal/migrate`, `internal/version`) are at literal 100% statement
  coverage (`go test -race -covermode=atomic`), including the `Migrate()` /
  `NewClients` SDK-wiring adapters — via local httptest/fake-transport doubles
  (`wiring_test.go`, `clients_test.go`) and two test-only seams in
  `clients.go` (`SetTestTwilioTransport`, `SetTestVoiceMLClientFactory`). There
  are no coverage exceptions; `make quality` fails below 100%.
- CI green: gosec, govulncheck, CodeQL, dependency-submission; Dependabot on.

Run `twilio-migration --coverage` to see the live status of every resource.

### The Assistants reader

twilio-go removed `rest/assistants/v1` in v1.31.0, so `assistants_source.go`
reads that API directly through Twilio's HTTP client. It decodes only the fields
that the migrator uses and follows `meta.next_page_url`. Twilio has withdrawn the
product: `assistants.twilio.com` redirects to the website, which the reader
reports as `errAssistantsNotServed` and the migrator as one skipped item.

### Messages and SMS

VoiceML sends an SMS for every message created in a conversation that has a
participant with a phone address. No request parameter turns that off.
`conversations.go` therefore reads VoiceML's participants again right before it
copies messages, and copies none if any participant on either side has a messaging
binding. Keep it that way, and never test a change to it against an account with
real people's numbers.

## Extending the tool

The `[roadmap]` section of `twilio-migration --coverage` is empty. If a later
voiceml-go-sdk or twilio-go release adds a way to write one of the resources
listed as unmigratable, or a new Twilio product gains VoiceML parity, add a
migrator following the pattern below.

---

## The pattern — how to add a migrator

Each resource is one file with (1) a thin `Migrator` type, (2) narrow
reader/writer interfaces so the core logic is unit-tested against fakes, and
(3) a `migrateX(ctx, src, dst, opts)` function. Copy `queues.go` as the
template. Skeleton:

```go
type xSource interface {
    ListX(params *twapi.ListXParams) ([]twapi.ApiV2010X, error) // twilio-go
}
type xDest interface {
    List(ctx context.Context, params voiceml.ListPageParams) (*voiceml.XList, error)
    Create(ctx context.Context, params voiceml.CreateXParams) (*voiceml.X, error)
}

type X struct{}
func (X) Name() string { return "x-name" }
func (X) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
    return migrateX(ctx, c.Twilio /*or c.TwilioVoice etc*/, c.VoiceML.SomeService, opts)
}

func migrateX(ctx context.Context, src xSource, dst xDest, opts Options) (Result, error) {
    res := Result{Resource: "x-name"}
    items, err := src.ListX(&twapi.ListXParams{})
    if err != nil { return res, fmt.Errorf("list Twilio x: %w", err) }
    existing, err := allX(ctx, dst) // EVERY page, see the rules below
    if err != nil { return res, fmt.Errorf("list VoiceML x: %w", err) }
    have := map[string]bool{}
    for _, e := range existing { have[deref(e.Key)] = true }
    for _, it := range items {
        key := deref(it.Key)               // SDK fields are *string — use deref()
        r := ItemResult{ID: key}
        switch {
        case key == "":        r.Status, r.Detail = StatusFailed, "no key"
        case have[key]:        r.Status, r.Detail = StatusSkipped, "already present on VoiceML"
        case opts.DryRun:      r.Status = StatusPlanned
        default:
            if _, e := dst.Create(ctx, voiceml.CreateXParams{...}); e != nil {
                r.Status, r.Detail = StatusFailed, e.Error()
            } else { r.Status = StatusCreated }
        }
        res.Items = append(res.Items, r)
    }
    return res, nil
}
```

Then:
1. Register `X{}` in `migrate.Default()` (`migrate.go`) **in dependency order**.
   `--only` keeps that order too. If it does more than copy configuration, put it
   in `OptIn()`.
2. Add a `CovMigrated` row to `Inventory()` (`coverage.go`), or change the
   resource's row and drop its `Reason`. The coverage test enforces this.
3. Add table-driven tests against fakes (`x_test.go`): create / skip-existing /
   dry-run / create-error / list-errors. See `queues_test.go` or
   `iprecords_test.go`.
4. Wire `Migrate()` into `internal/migrate/wiring_test.go`'s
   `newWiringTestClients` if it needs a new `*Clients` field (see
   `TwilioVoice`) — the quality gate requires 100% coverage, and a missing wire-up there will panic on a nil
   sub-client rather than just under-cover.

### Non-negotiable rules

- **Never copy or store secrets.** Twilio does not expose SIP credential
  passwords, API key secrets, Conversations push-notification Credentials
  (Certificate/PrivateKey/ApiKey/Secret), or Assistants' SegmentCredential
  (analytics API key/write key) — the read side never returns them. For SIP,
  generate a new one with `generatePassword()` (`password.go`) and REPORT it
  (set `ItemResult.Detail`, status `StatusCreated`; the CLI surfaces
  created-item details). Never write a password to disk. For the others,
  there's no way to mint a valid substitute (they're issued by Apple/Google/
  Segment, not this tool) — exclude the sub-resource entirely and document
  why, like `conversations.go` / `assistants.go` do.
- **Fields of both SDKs are mostly `*string`** — always `deref()`. Twilio reports
  an unset value as an empty string: leave it out of the request with
  `nonEmpty()`.
- **Idempotency**: list the destination first, skip by a stable natural key
  (number / friendly name / IP / domain name), never by SID.
- **Read every destination page** before deciding what exists, or a second run
  duplicates whatever is on page two. Use the SDK's `Iterate(...).All()` where
  there is one. Otherwise use `completeList` (`pages.go`) or `listAllVoiceV1`
  (`iprecords.go`).
- **Shared names**: friendly names need not be unique. Use `sharedNames`
  (`assistants.go`) on both sides, and fail the item when nothing else tells two
  of them apart. A wrong guess sends someone's calls to the wrong place.
- **Cross-migrator SID remap**: a resource that references another must re-point
  the reference at the **new** VoiceML SID. The Twilio side gives the OLD SID;
  resolve it to a natural key on the Twilio side, then look up the NEW VoiceML
  SID by that key via the destination `List`. `byoctrunks.go` is the worked
  example.
- **A reference that does not resolve fails the item.** Do not create it without
  the reference: later runs skip it as present, so it would stay wrong.
- **Dry-run must not write.** Every create path checks `opts.DryRun`. It plans
  what waits only for an earlier migrator, including the children of what it
  plans, and fails what a real run would fail for good.
- Run migrators that produce SIDs others need EARLIER in `Default()`.

---

## Quality gate & repo conventions (mandatory before every push)

```sh
make fmt
make quality                               # gofmt, vet, golangci-lint, race tests, 100% coverage
go run ./cmd/twilio-migration --coverage   # sanity-check the matrix
```

- Add/keep tests for changed behavior, with assertions that fail without it.
  Total statement coverage stays at 100%.
- **When you add a migrator, flip its `Inventory()` row** — the coverage test
  will fail otherwise, which is the point (no silent gaps).
- Versioning: keep `internal/version.Version` == the linked `voiceml-go-sdk`
  `Version`. Bumping the SDK dep requires bumping the const + re-tagging.
  Never move a published tag: the Go module proxy keeps what it saw first.

## Key files

- `internal/migrate/migrate.go` — `Migrator`, `Default()`, `OptIn()`, `Select`, `Run`, `Result`/`ItemStatus`.
- `internal/migrate/clients.go` — source/dest client wiring (add sub-clients here).
- `internal/migrate/coverage.go` — `Inventory()` (authoritative status list).
- `internal/migrate/coverage_test.go` — the gate.
- `internal/migrate/queues.go` — the simplest migrator; `byoctrunks.go` for cross-ref remap.
- `internal/migrate/pages.go` — reading all pages of a list without `Iterate`.
- `internal/migrate/password.go` — `generatePassword()` (never store secrets).
- `cmd/twilio-migration/main.go` — CLI, report printing, coverage/version flags.
- `README.md` — user-facing docs + the ⚠️ "credentials are never copied" section.
