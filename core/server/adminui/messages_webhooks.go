package adminui

// Messages of the outbound webhooks (specs/081-outbound-webhooks). Merged into the catalogue at
// start-up.
func init() {
	for k, v := range map[string]string{
		"nav.webhooks": "Webhooks",

		"wh.title":          "Outbound webhooks",
		"wh.help":           "Send a signed notice of company events to an address outside this server. Only the event types and fields listed here can be sent: no names, email addresses, titles or other typed text. Record numbers and invoice amounts are included. At most %d webhooks.",
		"wh.list":           "Webhooks",
		"wh.none":           "No webhooks.",
		"wh.col_name":       "Name",
		"wh.col_url":        "Address",
		"wh.col_events":     "Events",
		"wh.col_state":      "State",
		"wh.col_last":       "Last delivery",
		"wh.col_actions":    "Actions",
		"wh.never":          "None yet",
		"wh.ok_at":          "Delivered",
		"wh.failed_at":      "Failed",
		"wh.dropped":        "%d events not sent because the queue was full",
		"wh.state_on":       "On",
		"wh.state_failing":  "On, failing (%d in a row)",
		"wh.state_off":      "Switched off",
		"wh.state_failures": "Switched off after repeated failures",
		"wh.state_secret":   "Switched off: the secret cannot be opened. Make a new one, then switch it on",
		"wh.state_restore":  "Switched off by a restore: check that it is still wanted, then switch it on. On a new server, first make a new secret and give it to the receiver",
		"wh.rotate":         "New secret",
		"wh.enable":         "Switch on",
		"wh.disable":        "Switch off",
		"wh.delete":         "Delete",
		"wh.action_label":   "%s: %s",
		"wh.secret_title":   "Signing secret",
		"wh.secret_once":    "Copy it now. It is shown only this once.",
		"wh.secret_for":     "Secret of %s. Requests carry X-Can-Signature: v1= and the hex HMAC-SHA256, keyed with this whole secret, of the X-Can-Timestamp value, a dot and the body. Refuse old timestamps and repeated X-Can-Event-Id values.",
		"wh.add":            "Add a webhook",
		"wh.name":           "Name",
		"wh.url":            "Address",
		"wh.url_help":       "https on port 443, with a public host name. Redirects are not followed.",
		"wh.events":         "Events to send",
		"wh.fields":         "sends: %s",
		"wh.submit":         "Add webhook",
		"wh.disable_note":   "A webhook is switched off after %d failed attempts in a row. Deliveries are listed under Events, and kept for 7 days.",

		"wh.backup_hint": "If this server was set up by an older can, rewrite its backup script before adding a webhook: run can up with the --backup-* flags, or on the server can backup install --kit <kit file> --enable. An older script copies the key that seals the signing secrets into the backup.",

		"wh.key_title":  "Sealing key",
		"wh.key_help":   "If a backup ran under an older script while a webhook existed, it holds the sealing key. Rewrite the script, replace the key here, then make a new secret for each webhook (New secret), give it to the receiver and switch the webhook on. A new secret alone is sealed with the same key.",
		"wh.key_submit": "Replace sealing key (switches every webhook off)",

		"wh.err_name":   "Give a name of 1 to 60 characters.",
		"wh.err_url":    "The address must be https on port 443, with a public host name and no user name or password.",
		"wh.err_events": "Choose at least one event type.",
		"wh.err_many":   "There are already as many webhooks as are allowed. Delete one first.",

		"att.webhooks": "Outbound webhooks",
		"att.webhook":  "Webhook %s",

		"flash.webhook_key_replaced": "The sealing key was replaced and every webhook is off. For each: make a new secret, give it to the receiver, then switch it on.",

		"flash.webhook_enabled":  "The webhook was switched on.",
		"flash.webhook_disabled": "The webhook was switched off.",
		"flash.webhook_deleted":  "The webhook was deleted.",
	} {
		messagesEN[k] = v
	}
}
