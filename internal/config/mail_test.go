// SPDX-License-Identifier: Apache-2.0

package config

import (
	"testing"
	"time"
)

// TestMailAndInvitationSettings: the sender may have a display name, EHLO is the public host unless set, and the
// limits on invitations and on an outage have defaults and bounds.
func TestMailAndInvitationSettings(t *testing.T) {
	for k, v := range map[string]string{"MATURA_ENV": "development", "MATURA_AUTH": "dev",
		"MATURA_DATABASE_URL": "postgres://app@db/matura", "MATURA_PUBLIC_URL": "https://id.example.com:8443",
		"MATURA_SMTP_ADDR": "relay.example.com:25", "MATURA_SMTP_FROM": "Acme ID <no-reply@acme.com>",
		"MATURA_SMTP_HELO": "", "MATURA_MAIL_GIVE_UP": "", "MATURA_INVITATIONS_PER_DAY": "",
		"MATURA_INVITATIONS_PER_DAY_UNVERIFIED": "", "MATURA_PENDING_INVITATIONS": ""} {
		t.Setenv(k, v)
	}
	c, err := FromEnv()
	if err != nil || c.Validate() != nil || c.SMTPHelo != "id.example.com" || c.MailGiveUp != 72*time.Hour ||
		c.InvitationsPerDay != 200 || c.InvitationsPerDayUnverified != 50 || c.PendingInvitations != 500 {
		t.Fatalf("defaults: %q %s %d %d %d, %v %v", c.SMTPHelo, c.MailGiveUp, c.InvitationsPerDay,
			c.InvitationsPerDayUnverified, c.PendingInvitations, err, c.Validate())
	}
	t.Setenv("MATURA_SMTP_HELO", "mail.acme.com")
	t.Setenv("MATURA_INVITATIONS_PER_DAY", "20")
	if c, err = FromEnv(); err != nil || c.SMTPHelo != "mail.acme.com" || c.InvitationsPerDayUnverified != 20 {
		t.Fatalf("set: %q %d, %v", c.SMTPHelo, c.InvitationsPerDayUnverified, err)
	}
	t.Setenv("MATURA_INVITATIONS_PER_DAY", "0")
	if c, err = FromEnv(); err != nil || c.InvitationsPerDay != 0 || c.InvitationsPerDayUnverified != 50 {
		t.Fatalf("no limit: %d %d, %v", c.InvitationsPerDay, c.InvitationsPerDayUnverified, err)
	}
	for name, bad := range map[string][]string{
		"MATURA_SMTP_FROM":                      {"no-reply", "Acme no-reply@acme.com>", "a@x.test, b@x.test"},
		"MATURA_SMTP_HELO":                      {"two words", "a\r\nb"},
		"MATURA_MAIL_GIVE_UP":                   {"10m", "3d", "721h"},
		"MATURA_INVITATIONS_PER_DAY":            {"-1", "many"},
		"MATURA_INVITATIONS_PER_DAY_UNVERIFIED": {"-1"},
		"MATURA_PENDING_INVITATIONS":            {"-1"},
	} {
		for _, v := range bad {
			t.Run(name+"="+v, func(t *testing.T) {
				t.Setenv(name, v)
				if c, err := FromEnv(); err == nil && c.Validate() == nil {
					t.Error("accepted")
				}
			})
		}
	}
	for in, want := range map[string]string{"http://localhost:6001": "localhost", "https://10.0.0.5": "[10.0.0.5]",
		"https://[fd00::5]:8443": "[IPv6:fd00::5]", "": "localhost"} {
		if got := heloName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
