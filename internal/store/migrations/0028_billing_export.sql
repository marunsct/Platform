-- Billing export order (technical specification §22.3). usage_event.seq is drawn when a row is inserted, not when its
-- transaction commits, so a cursor over it passed rows that committed late. export_seq is assigned by the exporter's
-- sequencer to rows it sees committed, as the outbox's seq is (0004), and the export cursor counts in it.
ALTER TABLE usage_event ADD COLUMN export_seq bigint;
CREATE SEQUENCE usage_export_seq;

SELECT set_config('matura.scope', 'operator', true); -- the policies apply to the owner too
-- Existing rows keep their number, so the cursors stay where they are.
UPDATE usage_event SET export_seq = seq;
SELECT setval('usage_export_seq', greatest((SELECT max(seq) FROM usage_event), (SELECT max(cursor) FROM billing_export), 1));
SELECT set_config('matura.scope', '', true);

CREATE UNIQUE INDEX usage_event_export ON usage_event (export_seq);
CREATE INDEX usage_event_unsequenced ON usage_event (seq) WHERE export_seq IS NULL;
