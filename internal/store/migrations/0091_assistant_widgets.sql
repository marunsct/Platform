-- SPDX-License-Identifier: Apache-2.0
-- The assistant's turn protocol, second version (docs/review/2026-11-30-assistant-ux.md §5.1, §5.2, §5.5).
--
-- role widget: what the server drew in a conversation besides text (a question with its options, a button to a page,
-- next steps), so that a conversation opened again shows them. Its content is a JSON object with a type, sealed with
-- the organisation's key like any message, since options name people. Widgets are never sent to the model.
--
-- origin quoted: a user message that quotes a card the server wrote from a proposal ("Propose it again" sends the
-- card's title). A card's title holds the values the model proposed, so the message is not the person's own words.
--
-- steps: what an answer checked (labels of documentation sections and API operations, no tenant data), so that
-- "Checked 3 things" is still there after a reload.
--
-- The checks are replaced, not dropped: a maturad from before this migration writes none of the new values, and its
-- reads ignore the new role and column, so it keeps working beside this schema during a rolling upgrade. They are
-- found by what they check, not by name: Postgres named the origin check after the table, since it reads two columns.
-- The new checks are added NOT VALID, which holds every write from now on without scanning the table under this
-- file's lock; 0092 validates them. The new column is nullable without a default (no table rewrite).
DO $$
DECLARE c text;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint WHERE conrelid = 'assistant_message'::regclass AND contype = 'c'
            AND (pg_get_constraintdef(oid) LIKE '%origin%' OR pg_get_constraintdef(oid) LIKE '%''outcome''%') LOOP
        EXECUTE format('ALTER TABLE assistant_message DROP CONSTRAINT %I', c);
    END LOOP;
END $$;
ALTER TABLE assistant_message ADD CONSTRAINT assistant_message_role_check
    CHECK (role IN ('user', 'assistant', 'tool', 'outcome', 'widget')) NOT VALID;
ALTER TABLE assistant_message ADD CONSTRAINT assistant_message_origin_check
    CHECK (origin IS NULL OR (origin IN ('typed', 'choice', 'quoted') AND role = 'user')) NOT VALID;

ALTER TABLE assistant_message ADD COLUMN steps jsonb
    CHECK (steps IS NULL OR (role = 'assistant' AND jsonb_typeof(steps) = 'array'));
