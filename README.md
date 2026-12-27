# twilio-migration

Migrate account **configuration** from Twilio to [VoiceML](https://voiceml.voicetel.com).

`twilio-migration` reads your configuration from a Twilio account with the
official [`twilio-go`](https://github.com/twilio/twilio-go) SDK and recreates it
in a VoiceML account with the official
[`voiceml-go-sdk`](https://github.com/voicetel/voiceml-go-sdk). VoiceML's REST
API is Twilio-compatible, so resources map across with the same field shapes.

## ⚠️ Credentials are never copied or stored

This tool **does not copy, read, or store secrets it cannot get back from
Twilio.** Twilio's API doesn't return them, so there is nothing to copy:

- **SIP credential passwords** — the tool creates each username on VoiceML
  with a **brand-new, randomly generated password** and prints it once so you
  can redistribute it to the affected devices. **Registered devices will not
  re-authenticate until they receive the new password.** If VoiceML's answer to
  a create is lost, the item is reported as failed but its password is printed
  all the same, because the credential may exist.
- **API keys** — `api-keys` creates a key with the same friendly name and prints
  its **new SID and secret once**. Whatever uses the Twilio key has to be given
  the new pair. The migrator runs only when you name it (see
  [below](#api-keys-are-opt-in)).
- **Conversations push-notification Credentials** (APN certificate/key, GCM/FCM
  keys) and **Assistants' SegmentCredential** (analytics API key/write key) —
  these are issued by Apple, Google and Segment, so no substitute can be
  generated. They are **not migrated**.

No password or secret — original or generated — is ever written to disk by
this tool. The generated ones appear only in its output: save them from there,
and mind where you redirect it.

## What it migrates (and what it doesn't)

This tool migrates **configuration** — the resources you set up in the console.
The migrators run in this order, because later ones refer to what earlier ones
create:

| Migrator | What it copies | References re-pointed | Left out |
|---|---|---|---|
| `applications` | TwiML applications: voice and SMS URLs with fallbacks, status callbacks, caller-ID lookup, public Connect flag | — | — |
| `phone-numbers` | Phone numbers: voice and SMS URLs with fallbacks, status callback, caller-ID lookup | TwiML applications | Friendly name (VoiceML derives it), trunk, address, bundle, identity and emergency settings: VoiceML has no fields for them |
| `sip-trunking` | SIP domains and their settings, credential lists with their usernames, IP access control lists with their addresses, and which lists guard a domain's calls and registrations | Lists; the emergency caller's phone number | Passwords (see above) |
| `messaging` | Messaging Services: webhooks, send settings and the phone numbers in the sender pool | Phone numbers | Short codes, alphanumeric and channel senders, US A2P 10DLC registration |
| `queues` | Call queues | — | Live statistics |
| `ip-records` | IP Records⁴ | — | — |
| `connection-policies` | Connection Policies and their targets | — | — |
| `byoc-trunks` | BYOC trunks, and the trunk that each SIP domain uses | Connection Policies, SIP domains | — |
| `source-ip-mappings` | Source IP Mappings⁴ | IP Records, SIP domains | — |
| `inbound-regions` | The inbound processing region of phone numbers and SIP domains | — | Regions of Elastic SIP trunks: VoiceML has no counterpart |
| `dialing-permissions` | The low-risk, high-risk special and toll-fraud flags of each country, and the inheritance setting¹ | — | Countries that VoiceML does not list |
| `recording-configurations` | Voice v2 recording configurations | — | The account's default configuration, configurations without a unique name, and names starting with `default`, which VoiceML reserves |
| `conversations` | Conversation Services, the account configuration with its webhooks, address configurations, and what the default Service holds: roles, users, and conversations with their participants, messages² and webhooks | Messaging Services, Conversation Services, roles | Push credentials, message media and dates, conversation timers |
| `conversation-services` | What each other Conversation Service holds, and every Service's roles, configuration, notification and webhook settings | Messaging Services, roles | Bindings: a device registers its own |
| `assistants` | Assistants, tools, knowledge sources and their attachments³ | Tools, knowledge | Segment credentials, access policies, sessions with their messages and feedback |
| `api-keys` | One new key per Twilio key (opt-in) | — | Secrets (see above), keys without a friendly name |

¹ On VoiceML the low-risk flag is the account's list of phone regions. Turning a
country off removes its regions, which can change the region that national-format
numbers are read in; the item says so. The toll-fraud flag is stored but not
enforced on calls, and `+1 900` numbers stay refused.<br>
² Not for conversations over SMS; see [below](#conversations-over-sms-keep-their-history-on-twilio).<br>
³ Twilio has withdrawn AI Assistants. When its API is not served, the migrator
reports one skipped item.<br>
⁴ VoiceML 0.9.22 refuses every new IP Record (HTTP 403, code 20003), whatever the
address. Records it already has are matched and their mappings copied; the others,
and the mappings that need them, are reported as failed.

Outgoing caller IDs cannot be migrated: both APIs create them only by validating
the number, so each has to be verified again on VoiceML.

**Coverage is gated, not documented-by-hand.** `internal/migrate.Inventory()` is
the authoritative list of every resource and its status; a build-failing test
(`coverage_test.go`) asserts it stays consistent with the registered migrators,
so a resource can never be silently dropped. Print the live matrix any time:

```sh
twilio-migration --coverage
```

It does **not** migrate historical usage records (call/message logs). Twilio's
[Bulk Export](https://www.twilio.com/docs/usage/bulkexport) covers those —
Messages, Calls, Conferences, Participants — but they are activity *logs*, not
importable configuration, so they are out of scope here.

## Good to know before you run it

### Phone numbers have to be ported first

VoiceML accepts a number only when it is on your own VoiceTel carrier account.
Any other number is reported as failed. Port it, then run the tool again.

### SIP domains get a new name

`<label>.sip.twilio.com` becomes `<label>.vml.voice.tel`, also when the Twilio
name contains an edge location. Point your devices and carriers at the new name.
The output shows both.

### Conversations over SMS keep their history on Twilio

Creating a message on VoiceML sends it to every SMS participant of the
conversation, and no request can prevent that. The tool therefore never copies
messages into a conversation that has a participant on SMS or another channel,
on either side. The conversation and its participants are migrated, and the
messages are reported as skipped. In other conversations the messages are
copied, but without their media and original dates.

### Names have to be unique

Most resources have nothing but their name in common on the two platforms.
Twilio lets several of them share one. For applications, Messaging Services,
connection policies, BYOC trunks, Conversation Services, conversations without a
unique name, and assistants, tools and knowledge, the tool cannot tell which is
which. It reports them as failed, together with what refers to them, instead of
guessing. Rename them on Twilio and run again. SIP lists of the same name are
paired in the order they are listed.

### References have to resolve

When something refers to a resource that is not on VoiceML, for example a phone
number bound to an application that failed, it is reported as failed and not
created. Otherwise the next run would skip it as present and leave it incomplete
for good. The exception is a SIP domain's emergency caller, which is left unset;
the item says so. Fix the cause and run again.

### API keys are opt-in

A default run never creates API keys. Ask for them by name:

```sh
twilio-migration --only api-keys
```

## Install

```sh
go install github.com/voicetel/twilio-migration/cmd/twilio-migration@latest
# or, from a clone:
make build      # produces ./twilio-migration
```

Requires Go 1.26+.

## Usage

Credentials are read from the environment, or prompted for interactively
(the auth tokens are read without echo when stdin is a TTY):

```sh
export TWILIO_ACCOUNT_SID=ACxxxxxxxx
export TWILIO_AUTH_TOKEN=xxxxxxxx
export VOICEML_ACCOUNT_SID=ACyyyyyyyy
export VOICEML_AUTH_TOKEN=yyyyyyyy
```

**Always preview first with `--dry-run`:**

```sh
twilio-migration --dry-run
```

Then run for real (you'll be asked to confirm):

```sh
twilio-migration
```

### Flags

| Flag                 | Meaning                                                        |
|----------------------|----------------------------------------------------------------|
| `--dry-run`          | Report what would be migrated without writing to VoiceML.      |
| `--only a,b`         | Run only these migrators, in the order of the table above. An unknown name is an error. Default: all but `api-keys`. |
| `--coverage`         | Print what is and is not migrated, and exit.                   |
| `--voiceml-base-url` | Override the VoiceML API host (default `voiceml.voicetel.com`).|
| `--yes`              | Skip the confirmation prompt before writing.                   |
| `--version`          | Print the version, and exit.                                   |

```sh
twilio-migration --only phone-numbers --dry-run
```

## Safety

- **Idempotent.** What is already on VoiceML is skipped (phone numbers by
  number, applications by friendly name, and so on). Every page of the account
  is read before anything is created, so a second run is safe at any account
  size. Existing resources are not updated, but missing parts are added to them,
  such as the numbers of a sender pool. Account and Service settings, which
  always exist, are applied again on every run.
- **Dry-run first.** `--dry-run` performs no writes. It plans everything a full
  run would create, but only a real run learns what VoiceML itself refuses.
- **Results as they come.** Each migrator's outcome is printed when it finishes.
  Ctrl-C stops after the current one and still prints its outcome; a second
  Ctrl-C quits at once and loses passwords that were not printed yet.
- **Exit status.** 0 when nothing failed, otherwise 1.
- **No credential storage.** Credentials come from env/prompt and are never
  written to disk. `.env` files are git-ignored.

## Architecture

```
Twilio  ──(twilio-go: read)──▶  migrate.Migrator  ──(voiceml-go-sdk: write)──▶  VoiceML
```

- `internal/config` — resolve credentials from env, else prompt (injectable
  `Prompter` for testing).
- `internal/migrate` — the `Migrator` interface, the runner, and one file per
  resource. Each resource's core logic takes small reader/writer interfaces so
  it is unit-tested against fakes (no network).

### Adding a resource

1. Add `internal/migrate/<resource>.go` with a `type X struct{}` implementing
   `Migrator` (a thin wrapper) plus a `migrateX(ctx, src, dst, opts)` function
   over narrow interfaces.
2. Add `X{}` to `migrate.Default()`, after what it refers to, and a
   `CovMigrated` row to `internal/migrate.Inventory()` (`coverage.go`). A migrator
   that does more than copy configuration belongs in `migrate.OptIn()` instead.
3. Add table-driven tests against fakes, and wire the new source sub-client
   into `wiring_test.go`'s `newWiringTestClients` if it's a new one. See
   `docs/DEVELOPMENT.md` for the full pattern and non-negotiable rules.

## Testing

```sh
make cover      # go test -race + coverage
```

The whole repo — `cmd/twilio-migration`, `internal/config`, `internal/migrate`,
`internal/version` — is held to **literal 100% statement coverage**
(`go test -race -covermode=atomic`), including `NewClients` and every one-line
`Migrate` wrapper: those are exercised against local `httptest`/fake-transport
doubles (`wiring_test.go`, `clients_test.go`), never live endpoints, so the
suite has no network dependency.

## Versioning

`twilio-migration` is versioned to **match the VoiceML OpenAPI version** — the
same version the [`voiceml-go-sdk`](https://github.com/voicetel/voiceml-go-sdk)
is generated from and tagged with (currently **0.9.22**). Because the migration
mappings target a specific VoiceML API surface, tying the tool's tag to that
surface makes upgrades mechanical:

1. Bump the `voiceml-go-sdk` dependency (`go get github.com/voicetel/voiceml-go-sdk@vX.Y.Z`).
2. Set `internal/version.Version` to the same `X.Y.Z`.
3. Review/extend the migrators for any new or changed resources.
4. `git tag vX.Y.Z`.

A unit test (`internal/version`) **fails the build if the tool version drifts
from the linked SDK's `Version`**, so a dependency bump can't silently ship
against a mismatched API surface. Check what a build targets with:

```sh
twilio-migration --version
# twilio-migration 0.9.22 (targets VoiceML OpenAPI 0.9.22; linked voiceml-go-sdk 0.9.22)
```

## License

MIT with Commons Clause Restriction — see [LICENSE](LICENSE).
