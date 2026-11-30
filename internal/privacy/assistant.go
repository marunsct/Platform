// SPDX-License-Identifier: Apache-2.0

package privacy

import "context"

// Assistant applies the in-product assistant's retention (docs/review/2026-11-29-assistant.md §8.2): conversations
// past their expiry go with their messages and actions, proposals past their time are marked expired, and old usage
// counters are removed. Each conversation's expiry was set from MATURA_ASSISTANT_RETENTION_DAYS when it last changed.
func (w *Worker) Assistant(ctx context.Context) error {
	w.defaults()
	p, err := w.Store.PurgeAssistant(ctx)
	if err != nil {
		return err
	}
	if p.Conversations > 0 || p.Expired > 0 {
		w.Log.Info("assistant retention", "conversations", p.Conversations, "expired_actions", p.Expired,
			"usage_rows", p.UsageRows)
	}
	return nil
}
