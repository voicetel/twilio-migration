package migrate

import "testing"

func TestVoiceMLDomainName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"whitespace", "   ", ""},
		{"base twilio form", "acme.sip.twilio.com", "acme.vml.voice.tel"},
		{"edge form", "acme.sip.ashburn.twilio.com", "acme.vml.voice.tel"},
		{"legacy region form", "acme.sip.us1.twilio.com", "acme.vml.voice.tel"},
		{"hyphenated label", "my-office-1.sip.sydney.twilio.com", "my-office-1.vml.voice.tel"},
		{"already voiceML", "acme.vml.voice.tel", "acme.vml.voice.tel"},
		{"trim spaces", " acme.sip.twilio.com ", "acme.vml.voice.tel"},
		{"unrelated passthrough", "example.com", "example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := voiceMLDomainName(tc.in); got != tc.want {
				t.Errorf("voiceMLDomainName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
