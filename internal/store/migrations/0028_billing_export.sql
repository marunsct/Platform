-- SPDX-License-Identifier: Apache-2.0
-- Billing export order (technical specification §22.3). usage_event.seq is drawn when a row is inserted, not when its
-- transaction commits, so a cursor over it passed rows that committed late. export_seq is assigned by the exporter's
-- sequencer to rows it sees committed, as the outbox's seq is (0004), and the export cursor counts in it.
-- usage_event is new in this release (0020), so the backfill and the index builds below have next to nothing to do on
-- an upgrade from the previous one.
ALTER TABLE usage_event ADD COLUMN export_seq bigint;
CREATE SEQUENCE usage_export_seq;

SELECT set_config('matura.scope', 'operator', true); -- the policies apply to the owner too
-- Existing rows keep their number, so the cursors stay where they are.
UPDATE usage_event SET export_seq = seq;
SELECT setval('usage_export_seq', greatest((SELECT max(seq) FROM usage_event), (SELECT max(cursor) FROM billing_export), 1));
SELECT set_config('matura.scope', '', true);

CREATE UNIQUE INDEX usage_event_export ON usage_event (export_seq);
CREATE INDEX usage_event_unsequenced ON usage_event (seq) WHERE export_seq IS NULL;

-- Usage a provider refused for good: the cursor moved past it, and an operator can replay it. Operators only.
CREATE TABLE billing_dead_letter (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider    text NOT NULL,
    tenant_id   uuid NOT NULL,
    app_id      uuid NOT NULL,
    event_id    text NOT NULL,
    status      integer NOT NULL,               -- the provider's HTTP status
    error       text NOT NULL,
    failed_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider, tenant_id, app_id, event_id),
    FOREIGN KEY (tenant_id, app_id, event_id) REFERENCES usage_event ON DELETE CASCADE
);
CREATE INDEX billing_dead_letter_usage ON billing_dead_letter (tenant_id, app_id, event_id);

ALTER TABLE billing_dead_letter ENABLE ROW LEVEL SECURITY;
ALTER TABLE billing_dead_letter FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON billing_dead_letter
    USING (matura_is_operator()) WITH CHECK (matura_is_operator());
