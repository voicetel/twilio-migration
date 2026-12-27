package migrate

// Coverage classifies a Twilio→VoiceML config resource's migration status.
type Coverage string

const (
	// CovMigrated: a registered Migrator handles this resource.
	CovMigrated Coverage = "migrated"
	// CovUnmigratable: the resource cannot be migrated by any tool; Reason says why.
	CovUnmigratable Coverage = "unmigratable"
	// CovRoadmap: migratable and planned, but not yet implemented; Reason tracks it.
	CovRoadmap Coverage = "roadmap"
)

// ResourceCoverage is one row of the migration coverage matrix.
type ResourceCoverage struct {
	// Resource matches a Migrator.Name() when Status is CovMigrated.
	Resource string
	Status   Coverage
	// Reason is required for CovUnmigratable and CovRoadmap.
	Reason string
	// Note says what else to know about a CovMigrated resource, if anything.
	Note string
}

// Inventory is the AUTHORITATIVE list of every VoiceML config resource the
// migration tool knows about, with its status. It is the tool's own
// coverage/"parity" surface: coverage_test.go asserts this stays consistent
// with the registered migrators, so a resource can never be silently dropped —
// every one is either migrated, or carries a documented reason it is not.
//
// When the VoiceML SDK gains a new create-capable config resource, add a row
// here (as CovRoadmap until a migrator lands); the test then enforces it.
func Inventory() []ResourceCoverage {
	return []ResourceCoverage{
		// Implemented, in run order.
		{Resource: "applications", Status: CovMigrated},
		{Resource: "phone-numbers", Status: CovMigrated},
		{Resource: "sip-trunking", Status: CovMigrated},
		{Resource: "messaging", Status: CovMigrated},
		{Resource: "queues", Status: CovMigrated},
		{Resource: "ip-records", Status: CovMigrated, Note: "VoiceML 0.9.22 refuses every new IP record, so only those it already has are matched"},
		{Resource: "connection-policies", Status: CovMigrated},
		{Resource: "byoc-trunks", Status: CovMigrated},
		{Resource: "source-ip-mappings", Status: CovMigrated, Note: "only for IP records that VoiceML already has; see ip-records"},
		{Resource: "inbound-regions", Status: CovMigrated},
		{Resource: "dialing-permissions", Status: CovMigrated},
		{Resource: "recording-configurations", Status: CovMigrated},
		{Resource: "conversations", Status: CovMigrated},
		{Resource: "conversation-services", Status: CovMigrated},
		{Resource: "assistants", Status: CovMigrated, Note: "Twilio has withdrawn the product; skipped when its API is no longer served"},
		{Resource: "api-keys", Status: CovMigrated, Note: "opt-in: runs only when named with --only, because it issues new keys and secrets"},

		// Cannot be migrated by any tool.
		{Resource: "outgoing-caller-ids", Status: CovUnmigratable, Reason: "neither API can create one directly: POST /OutgoingCallerIds is a validation request, so each number must be verified again on VoiceML"},
		{Resource: "messaging-senders", Status: CovUnmigratable, Reason: "short codes, alphanumeric senders and channel senders in a sender pool have no VoiceML counterpart; its phone numbers are migrated"},
		{Resource: "a2p-registrations", Status: CovUnmigratable, Reason: "VoiceML has no counterpart for a Messaging Service's US A2P 10DLC registration"},
		{Resource: "trunk-inbound-regions", Status: CovUnmigratable, Reason: "VoiceML has no counterpart for the Routes v2 Trunks resource; the regions of phone numbers and SIP domains are migrated"},
		{Resource: "default-recording-configuration", Status: CovUnmigratable, Reason: "VoiceML has no endpoint for the account's default recording configuration"},
		{Resource: "conversation-credentials", Status: CovUnmigratable, Reason: "Twilio never returns the certificate or key of a push credential, and only Apple or Google can issue another"},
		{Resource: "conversation-bindings", Status: CovUnmigratable, Reason: "push registrations of people's devices; they appear when an app registers and neither API can create one"},
		{Resource: "assistants-segment-credentials", Status: CovUnmigratable, Reason: "Twilio never returns the Segment API key or write key"},
		{Resource: "assistants-policies", Status: CovUnmigratable, Reason: "voiceml-go-sdk can only list the access policies of tools and knowledge"},
		{Resource: "assistants-sessions", Status: CovUnmigratable, Reason: "sessions, their messages and feedback cannot be imported: posting a message runs the assistant again"},
	}
}
