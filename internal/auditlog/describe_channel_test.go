package auditlog

import (
	"testing"

	"github.com/culiops/culibox/internal/channel"
)

func TestDescribeChannel(t *testing.T) {
	for _, c := range []struct{ action, detail, want string }{
		{channel.AuditConnected, "", "Telegram connected"},
		{channel.AuditPaired, "", "Telegram paired with a person"},
		{channel.AuditPaused, "", "Telegram paused"},
		{channel.AuditResumed, "", "Telegram turned on again"},
		{channel.AuditDisconnected, "", "Telegram disconnected"},
		{channel.AuditLevel, "culibox answer", "Level of project culibox set to Read and answer in Telegram"},
		{channel.AuditLevel, "my project off", "Level of project my project set to Off in Telegram"},
		{channel.AuditLevel, "culibox", "Level of a project changed in Telegram · culibox"},
		{channel.AuditHost, "on", "Answers to Host sessions allowed in Telegram"},
		{channel.AuditHost, "off", "Answers to Host sessions turned off in Telegram"},
		{channel.AuditSwitch, "web/1cost on", "News of app 1cost of project web turned on in Telegram"},
		{channel.AuditAddress, "https://culibox.example", "Address for the links in Telegram set to https://culibox.example"},
		{channel.AuditSent, "finished culibox-12", "Message sent to Telegram for session culibox-12 · finished"},
		{channel.AuditSent, "notice 0a1b2c3d", "Message sent to Telegram for app 0a1b2c3d · notice"},
		{channel.AuditSent, "summary", "Message sent to Telegram · summary"},
		{channel.AuditAnswered, "finished culibox-12 text", "Answer from Telegram taken for session culibox-12 · text"},
		{channel.AuditAnswered, "permission culibox-12 allow", "Answer from Telegram taken for session culibox-12 · allowed once"},
		{channel.AuditRefused, "message_changed culibox-12", "Answer from Telegram refused for culibox-12 · message changed"},
		{channel.AuditRefused, "paused", "Answer from Telegram refused · paused"},
		{channel.AuditStrangers, "1", "1 message from somebody who is not paired ignored in Telegram"},
		{channel.AuditStrangers, "7", "7 messages from somebody who is not paired ignored in Telegram"},
	} {
		ev := describe(rawRow{src: srcCred, a: c.action, b: "channel", c: "telegram", d: "telegram:12345678", e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings || ev.Actor != "telegram:12345678" {
			t.Errorf("%s %q:\n got %q (%s, by %s)\nwant %q", c.action, c.detail, ev.What, ev.Kind, ev.Actor, c.want)
		}
	}
	// One this build does not know is shown as it was recorded.
	if ev := describe(rawRow{src: srcCred, a: "channel_other", b: "channel", c: "telegram", d: "web"}); ev.What != "channel telegram channel other" || ev.Actor != "you" {
		t.Errorf("%q by %s", ev.What, ev.Actor)
	}
}
