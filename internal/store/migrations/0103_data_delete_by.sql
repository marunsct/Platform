-- SPDX-License-Identifier: Apache-2.0
-- Who deletes a retiring binding's data, and since when its deletion is held (ADR 0012 §22, the review of W7 and W8).
--
-- data_delete_by is what the service's data map said (`delete.by`: app, matura or agent; app without a map) when the
-- organisation's deletion began. It decides who deletes until the deletion ends: a manifest that changes `delete.by`
-- in the middle no longer moves a deletion from one runner to another. NULL on a binding that is not retiring, and on
-- one an older maturad retired during a rolling upgrade, which the provisioner fills in at its next round.
--
-- data_held_at is when a deletion by Matura itself was first held (a turn that did not end deleted); it is cleared
-- when the deletion goes on. The metric of the longest hold reads it instead of updated_at, which a password change
-- moves.
--
-- Two nullable columns: an older maturad never names them and works beside them during a rolling upgrade.

-- row-level security is forced on the bindings, for the owner too
SELECT set_config('matura.scope', 'operator', true);

ALTER TABLE binding ADD COLUMN data_delete_by text;
ALTER TABLE binding ADD COLUMN data_held_at timestamptz;

-- deletions under way: what the manifest says now is what was in force until now
UPDATE binding b SET data_delete_by = coalesce(a.manifest #>> ARRAY['data', 'services', b.service, 'delete', 'by'], 'app')
    FROM app a WHERE a.id = b.app_id AND b.state = 'retiring';

SELECT set_config('matura.scope', '', true);
