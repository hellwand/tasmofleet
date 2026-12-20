// Package sysconfig is the runtime configuration behind the system settings
// page. Configuration has two tiers:
//
//   - Bootstrap and security settings (authentication, listeners, TLS, keys,
//     trusted proxies, the data directory, ...) come from the environment or
//     the env file only. The page lists them read-only; no web session can
//     change them, so a stolen session can never weaken authentication.
//   - Operational settings (the Fields below) may be edited by an admin and are
//     stored in SQLite. Two kinds, set by the tag in package config. A ui:"true"
//     setting is no longer read from the environment: a value still set there is
//     imported once at the first start (importLegacy) and then ignored. A
//     ui:"lock" setting (the sign-in settings, LOG_LEVEL, UI_MODE, METRICS_TOKEN,
//     MQTT_CA) applies from the environment when the operator set it there, which
//     wins over a stored value and locks the field; otherwise the page edits it.
//
// Validation is the validation of package config (the same parsers and the
// same cross-field checks as at start), so the UI and the environment cannot
// disagree. Changes that widen the network reach or touch credentials need a
// step-up. Every change is audited with old and new value, secrets redacted.
package sysconfig

import (
	"slices"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/schedule"
)

// Mode says how a change takes effect.
type Mode int

// Apply modes.
const (
	// Live: subscribers pick the new value up without a restart.
	Live Mode = iota
	// Restart: the running component read the value at start; the page shows
	// "restart required" until the process runs with the stored value.
	Restart
)

// StepUpRule says when a change needs a fresh confirmation of the admin.
type StepUpRule int

// Step-up rules.
const (
	StepUpNever StepUpRule = iota
	// StepUpAlways: any change. The settings that decide who signs in or with which rights, and BUILDER_URL, which
	// decides where the builder token and build secrets go.
	StepUpAlways
)

// Group is the section of the page a field is shown in.
type Group string

// Groups, in page order.
const (
	GroupNetwork   Group = "Device networks"
	GroupFirmware  Group = "Firmware"
	GroupOTA       Group = "Updates (OTA)"
	GroupBackup    Group = "Backups"
	GroupSnapshot  Group = "Database snapshots"
	GroupHealth    Group = "Health"
	GroupMQTT      Group = "MQTT broker"
	GroupDiscovery Group = "Discovery"
	GroupAudit     Group = "Audit"
	GroupMetrics   Group = "Metrics"
	GroupLogging   Group = "Logging"
	GroupNotify    Group = "Notifications"
	GroupSignIn    Group = "Single sign-on (OIDC)"
	GroupView      Group = "View"
)

// Field is one operational setting that the page may edit.
type Field struct {
	Key    string
	Group  Group
	Label  string
	Help   string
	Secret bool // write-only: never shown, empty input keeps the stored value
	Apply  Mode
	StepUp StepUpRule
	// Choices, if set, are the only valid list entries (checkboxes).
	Choices []string
	// Enum, if set, lists the only valid values (shown as a select).
	Enum []string
	// Multiline marks lists shown in a textarea: the posted text is split on newline, comma and space.
	Multiline bool
	// Verbatim marks a text shown in a textarea and kept as typed (line ends LF, the ends trimmed, never split): a
	// PEM bundle, where a space or a comma is part of the text.
	Verbatim bool
	// Bool marks true/false settings (shown as a select).
	Bool bool
	// Noun is the name the audit summaries use instead of Label, set only where the Label is a sentence start that
	// ends in "every", "for", "when" or "to" and reads broken in a list ("Keep audit entries for and 2 more", #1698).
	Noun string
}

var fields = []Field{
	{Key: "UI_MODE", Group: GroupView, Label: "Simple or Full mode", Apply: Live, Enum: config.UIModes(),
		Help: "simple hides Policy, GPIO templates, Locations, the firmware Builder, TasmoFleet backup, the Audit log and the Sign-in and Advanced settings tabs; full shows everything. It only hides: every page and check works the same."},
	{Key: "DEVICE_NETWORKS", Group: GroupNetwork, Label: "Device networks", Apply: Live, Multiline: true,
		Help: "Address ranges the devices live in, such as 192.168.1.0/24, one per line or comma separated. Nothing outside is ever contacted. "},
	{Key: "DEVICE_DEFAULT_PASSWORD", Group: GroupNetwork, Label: "Default web password", Apply: Live, Secret: true,
		Help: "Stored, never shown. Prefills the web password when a device is added or a discovered device is accepted (user admin); each device keeps its own copy."},

	{Key: "FIRMWARE_BASE_URL", Group: GroupFirmware, Label: "Firmware base URL", Apply: Restart,
		Help: "Plain http:// URL devices use to fetch firmware, e.g. http://192.168.1.10 (the container address). Required for updates; needs a restart."},
	{Key: "FIRMWARE_SOURCES", Group: GroupFirmware, Label: "Firmware sources", Apply: Restart, Choices: config.KnownFirmwareSources(),
		Help: "Where firmware is fetched from. Two sources let TasmoFleet check a file against the other."},
	{Key: "FIRMWARE_ALLOW_SINGLE_SOURCE", Bool: true, Group: GroupFirmware, Label: "Accept single-source files", Apply: Restart,
		Help: "Off (recommended): a file must be offered by two sources (cross-check)."},
	{Key: "FIRMWARE_REFRESH_INTERVAL", Group: GroupFirmware, Label: "Check for new firmware every", Noun: "Firmware check interval", Apply: Restart,
		Help: "How often the sources are asked for new versions in the background, e.g. 6h. 0 = only when TasmoFleet starts."},
	{Key: "FIRMWARE_KEEP_RELEASES", Group: GroupFirmware, Label: "Keep the newest firmware versions", Apply: Live,
		Help: "After each check for new versions and once a day, cached firmware older than the newest this many versions is deleted. Files a queued or running update needs and uploads stay. 0 = keep all."},
	{Key: "BUILDER_URL", Group: GroupFirmware, Label: "Firmware builder address", Apply: Live, StepUp: StepUpAlways,
		Help: "Optional. Address of a tasmofleet-builder container, e.g. http://tasmofleet-builder:8095 or http://192.168.1.20:8095. Plain http:// only to a local builder: a single name such as a Docker service, localhost, or a private, loopback or link-local IP address; any other host, a name with a dot included, needs https:// (a TLS proxy in front of the builder). Build profiles, with their Wi-Fi and MQTT passwords, are sent here. Empty = off."},
	{Key: "BUILDER_TOKEN", Group: GroupFirmware, Label: "Firmware builder token", Apply: Live, Secret: true,
		Help: "Write-only. The builder's TASMOFLEET_BUILDER_TOKEN. Sent only to the address it was entered for; change the address and it must be entered again."},

	{Key: "OTA_PARALLEL", Group: GroupOTA, Label: "Devices updating at the same time", Apply: Live, Help: "Applies to the whole fleet."},
	{Key: "OTA_RESTORE_OTAURL", Bool: true, Group: GroupOTA, Label: "Give devices their old update address back", Apply: Live,
		Help: "After an update the device gets its own previous update address back, not the address of this server."},

	{Key: "BACKUP_KEEP", Group: GroupBackup, Label: "Backups kept per device", Apply: Live,
		Help: "Lowering this can delete the oldest backups."},
	{Key: "BACKUP_MAX_AGE", Group: GroupBackup, Label: "Keep every backup at least", Noun: "Minimum backup age", Apply: Live,
		Help: "Younger backups are never deleted, even above the count per device. Whole days, e.g. 30."},
	{Key: "BACKUP_DAYS", Group: GroupBackup, Label: "Scheduled backup days", Apply: Live, Choices: schedule.DayNames(),
		Help: "The weekdays all devices are backed up. None = manual only."},
	{Key: "BACKUP_TIME", Group: GroupBackup, Label: "Scheduled backup time", Apply: Live,
		Help: "Time of day, HH:MM, on the server's clock (TZ). A run missed while TasmoFleet was down starts late within 60 minutes, else it is skipped."},

	{Key: "SNAPSHOT_DAYS", Group: GroupSnapshot, Label: "Scheduled snapshot days", Apply: Live, Choices: schedule.DayNames(),
		Help: "The weekdays TasmoFleet writes a consistent copy of its own database to the snapshots folder of the data directory. None = off."},
	{Key: "SNAPSHOT_TIME", Group: GroupSnapshot, Label: "Scheduled snapshot time", Apply: Live,
		Help: "Time of day, HH:MM, on the server's clock (TZ). A snapshot missed while TasmoFleet was down is taken late within 60 minutes, else it is skipped."},
	{Key: "SNAPSHOT_KEEP", Group: GroupSnapshot, Label: "Snapshots kept", Apply: Live,
		Help: "How many scheduled snapshots stay; the oldest are deleted first."},

	{Key: "CR_WARN_PERCENT", Group: GroupHealth, Label: "Warn when device settings are", Noun: "Settings memory warning level", Apply: Live,
		Help: "A device's Identity card warns when the memory for its settings text is fuller than this percentage, 50 to 100."},
	{Key: "POLL_INTERVAL", Group: GroupHealth, Label: "Check devices over HTTP every", Noun: "HTTP check interval", Apply: Live, Help: "Only for devices without MQTT, at least 1s."},
	{Key: "POLICY_LIVE_INTERVAL", Group: GroupHealth, Label: "Reread device settings every", Noun: "Device settings reread interval", Apply: Live,
		Help: "How often each device is read in the background for the policy view (spread out, nothing is changed), e.g. 1h. 0 = never; MQTT updates and the manual check stay."},
	{Key: "TELEPERIOD", Group: GroupHealth, Label: "Devices report every", Noun: "Device report interval", Apply: Live, Help: "A device counts as offline after twice this time plus a minute without a report."},

	{Key: "MQTT_URL", Group: GroupMQTT, Label: "Broker URL", Apply: Live,
		Help: "tcp://host:1883 or ssl://host:8883 (TLS). Empty turns MQTT off; changes apply at once. Put the user name and password in the fields below, not in the URL."},
	{Key: "MQTT_CA", Group: GroupMQTT, Label: "CA certificate", Apply: Live, Verbatim: true,
		Help: "Only needed when the broker's certificate comes from your own CA. Paste that CA's certificate (BEGIN CERTIFICATE), never its key. Public CAs are always trusted. A value set in the environment locks this field."},
	{Key: "MQTT_USER", Group: GroupMQTT, Label: "User", Apply: Live, Help: "Leave empty if the broker needs no login."},
	{Key: "MQTT_PASSWORD", Group: GroupMQTT, Label: "Password", Apply: Live, Secret: true,
		Help: "Write-only. Leave empty to keep the stored password."},
	{Key: "MQTT_ACL_WARNING_HIDDEN", Group: GroupMQTT, Label: "Hide the broker ACL warning", Apply: Live,
		Help: "Every client of this broker can read device backups, passwords included. The warning comes back when you change the broker."},
	{Key: "MQTT_FULLTOPIC", Group: GroupMQTT, Label: "Topic pattern", Apply: Live, Help: "Must contain %prefix% and %topic% once each."},
	{Key: "MQTT_PASSWORD_FROM_BACKUPS", Bool: true, Group: GroupMQTT, Label: "Take device MQTT passwords from backups", Apply: Live,
		Help: "On by default. Each device's MqttPassword is read from its newest decoded backup, after every backup; a password typed after that backup stays. Off: nothing more is learned, learned passwords stay."},

	{Key: "DISCOVERY_MQTT", Bool: true, Group: GroupDiscovery, Label: "Discover devices from MQTT", Apply: Live, Help: "Needs MQTT. Finds are proposals; an admin accepts them."},
	{Key: "DISCOVERY_SCAN", Bool: true, Group: GroupDiscovery, Label: "Scheduled network scan", Apply: Live, Help: "Off by default. Probes the CIDRs below on a schedule."},
	{Key: "DISCOVERY_SCAN_INTERVAL", Group: GroupDiscovery, Label: "Scan interval", Apply: Live, Help: "At least 1h."},
	{Key: "DISCOVERY_SCAN_CIDRS", Group: GroupDiscovery, Label: "Scan networks", Apply: Live, Multiline: true,
		Help: "CIDRs inside the device networks, at most 1024 addresses (/22) each."},

	{Key: "AUTH_MODE", Group: GroupSignIn, Label: "Sign-in mode", Apply: Restart, StepUp: StepUpAlways, Enum: []string{"local", "oidc"},
		Help: "local: accounts of this server. oidc: single sign-on through your identity provider; local accounts always remain as break-glass access. Needs TASMOFLEET_PUBLIC_URL in the container configuration."},
	{Key: "OIDC_ISSUER", Group: GroupSignIn, Label: "Sign-in provider address", Apply: Restart, StepUp: StepUpAlways, Help: "Exactly the issuer your identity provider publishes in its discovery document. Authentik's ends with a slash, e.g. https://auth.example/application/o/tasmofleet/."},
	{Key: "OIDC_CLIENT_ID", Group: GroupSignIn, Label: "Client ID", Apply: Restart, StepUp: StepUpAlways, Help: "The client ID registered for tasmofleet at your identity provider."},
	{Key: "OIDC_CLIENT_SECRET", Group: GroupSignIn, Label: "Client secret", Apply: Restart, StepUp: StepUpAlways, Secret: true, Help: "Write-only. Sent only to the issuer it was entered for; change the issuer and it must be entered again."},
	{Key: "OIDC_SCOPES", Group: GroupSignIn, Label: "Scopes", Apply: Restart, Help: "Comma separated, default openid,profile,email."},
	{Key: "OIDC_GROUPS_CLAIM", Group: GroupSignIn, Label: "Groups claim", Apply: Restart, StepUp: StepUpAlways, Help: "Claim in the ID token that lists the user's groups. Default: groups."},
	{Key: "OIDC_USERNAME_CLAIM", Group: GroupSignIn, Label: "User name claim", Apply: Restart, StepUp: StepUpAlways, Help: "Claim shown as the user name. Default: preferred_username."},
	{Key: "OIDC_NAME_CLAIM", Group: GroupSignIn, Label: "Display name claim", Apply: Restart, Help: "Claim with the person's full name, shown in the header and the user lists instead of the user name. Default: name."},
	{Key: "OIDC_DISPLAY_NAME", Group: GroupSignIn, Label: "Button name", Apply: Restart,
		Help: "Name of your identity provider on the login page: the button reads \"Sign in with <name>\". Default: Single sign-on."},
	{Key: "ADMIN_GROUPS", Group: GroupSignIn, Label: "Groups that are admins", Apply: Restart, StepUp: StepUpAlways, Help: "Comma separated groups from your identity provider that get the admin role."},
	{Key: "OPERATOR_GROUPS", Group: GroupSignIn, Label: "Groups that are operators", Apply: Restart, StepUp: StepUpAlways, Help: "Comma separated groups from your identity provider that get the operator role."},

	{Key: "METRICS_ENABLED", Group: GroupMetrics, Label: "Metrics for Prometheus", Bool: true, Apply: Live, Help: "Turns on /metrics for a Prometheus server."},
	{Key: "METRICS_TOKEN", Group: GroupMetrics, Label: "Prometheus access token", Apply: Live, Secret: true,
		Help: "Stored, never shown. The bearer token a Prometheus on another machine sends (Authorization: Bearer ...). Empty: only a Prometheus on this host, not behind a proxy, is served. Applies at once; a value set by the environment locks this field."},
	{Key: "METRICS_DEVICE_LABELS", Group: GroupMetrics, Label: "Device names in the metrics", Bool: true, Apply: Live, Help: "Off by default: the metrics then carry counts only."},
	{Key: "AUDIT_RETENTION", Group: GroupAudit, Label: "Keep audit entries for", Noun: "Audit entry age limit", Apply: Live,
		Help: "How long audit events and finished jobs (with their logs) are kept, at least 1 day (24h); a running job is never removed. The page takes whole days; the environment takes hours, e.g. 8760h is 365 days."},
	{Key: "LOG_LEVEL", Group: GroupLogging, Label: "Log level", Apply: Live, Enum: config.LogLevels(),
		Help: "How much the server logs. debug is verbose; changes apply at once."},

	{Key: "NOTIFY_UPDATE", Bool: true, Group: GroupNotify, Label: "Update finished", Apply: Live,
		Help: "One message per update, not per device."},
	{Key: "NOTIFY_UPDATE_WHEN", Group: GroupNotify, Label: "Send when", Noun: "Update notice filter", Apply: Live, Enum: config.NotifyChoices("NOTIFY_UPDATE_WHEN"),
		Help: "any: every finished update. problems: only failed or partial ones, and a scheduled update that was not started."},
	{Key: "NOTIFY_BACKUP", Bool: true, Group: GroupNotify, Label: "Scheduled device backup failed", Apply: Live,
		Help: "One message per scheduled run, listing the devices that failed."},
	{Key: "NOTIFY_SNAPSHOT", Bool: true, Group: GroupNotify, Label: "Database snapshot failed", Apply: Live,
		Help: "The scheduled SQLite snapshot."},
	{Key: "NOTIFY_WEBHOOK", Bool: true, Group: GroupNotify, Label: "Send to a webhook", Apply: Live,
		Help: "POST a message when an event above happens."},
	{Key: "NOTIFY_WEBHOOK_FORMAT", Group: GroupNotify, Label: "Format", Apply: Live, Enum: config.NotifyChoices("NOTIFY_WEBHOOK_FORMAT"),
		Help: "json: generic JSON. homeassistant: the same JSON for a Home Assistant webhook trigger. ntfy: plain text with title, link and priority. gotify: JSON for the Gotify message API."},
	{Key: "NOTIFY_WEBHOOK_URL", Group: GroupNotify, Label: "Webhook URL", Apply: Live,
		Help: "http or https. Local addresses are fine. A Home Assistant webhook id in the address is a secret: it is not shown in messages or logs."},
	{Key: "NOTIFY_WEBHOOK_AUTH", Group: GroupNotify, Label: "Authentication", Apply: Live, Enum: config.NotifyChoices("NOTIFY_WEBHOOK_AUTH"),
		Help: "none, or one secret header such as a bearer token."},
	{Key: "NOTIFY_WEBHOOK_HEADER", Group: GroupNotify, Label: "Header name", Apply: Live, Help: "Name of the secret header, e.g. Authorization."},
	{Key: "NOTIFY_WEBHOOK_SECRET", Group: GroupNotify, Label: "Header value", Apply: Live, Secret: true,
		Help: "Write-only. Empty keeps the stored value."},
	{Key: "NOTIFY_SMTP", Bool: true, Group: GroupNotify, Label: "Send by e-mail", Apply: Live, Help: "One message per event."},
	{Key: "NOTIFY_SMTP_HOST", Group: GroupNotify, Label: "SMTP host", Apply: Live, Help: "Host name of the mail server."},
	{Key: "NOTIFY_SMTP_PORT", Group: GroupNotify, Label: "Port", Apply: Live, Help: "Usually 587 (STARTTLS), 465 (TLS) or 25 (none)."},
	{Key: "NOTIFY_SMTP_SECURITY", Group: GroupNotify, Label: "Security", Apply: Live, Enum: config.NotifyChoices("NOTIFY_SMTP_SECURITY"),
		Help: "starttls, tls (from the first byte) or none (clear text)."},
	{Key: "NOTIFY_SMTP_USER", Group: GroupNotify, Label: "User", Apply: Live, Help: "Empty if the server needs no login."},
	{Key: "NOTIFY_SMTP_PASSWORD", Group: GroupNotify, Label: "Password", Apply: Live, Secret: true, Help: "Write-only. Empty keeps the stored password."},
	{Key: "NOTIFY_SMTP_FROM", Group: GroupNotify, Label: "Sender", Apply: Live, Help: "Sender address, e.g. TasmoFleet <tasmofleet@example.com>."},
	{Key: "NOTIFY_SMTP_TO", Group: GroupNotify, Label: "Send to", Noun: "E-mail recipients", Apply: Live, Help: "One or more addresses, comma separated."},
}

// Fields returns the editable fields in page order.
func Fields() []Field { return slices.Clone(fields) }

// Lookup finds an editable field by key.
func Lookup(key string) (Field, bool) {
	for _, f := range fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}
