package migrate

import "strings"

// voiceMLDomainName translates a Twilio SIP domain name into the name of the
// matching VoiceML customer domain. Twilio returns domains as
// <label>.sip.twilio.com, including localized edge forms such as
// <label>.sip.ashburn.twilio.com (and legacy region forms); VoiceML serves and
// accepts customer domains as <label>.vml.voice.tel. Names already in the
// VoiceML form are returned unchanged.
func voiceMLDomainName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasSuffix(lower, ".vml.voice.tel") {
		return trimmed
	}
	if idx := strings.Index(lower, ".sip."); idx > 0 && strings.HasSuffix(lower, ".twilio.com") {
		return trimmed[:idx] + ".vml.voice.tel"
	}
	return trimmed
}
