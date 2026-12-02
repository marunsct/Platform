-- SPDX-License-Identifier: Apache-2.0
-- Where a person's message to the assistant came from (docs/review/2026-11-30-assistant-ux.md, finding F7).
--
-- A choice the assistant offered and the person clicked is sent as an ordinary message, but its words are the model's.
-- Only what the person typed may count as naming what a proposal in a tainted turn acts on. origin says which a user
-- message was: typed, or the text of a choice offered earlier in the conversation. The choices an answer offered are
-- kept with it, sealed like its content, so that the server recognises a clicked choice itself instead of trusting
-- the browser to say so.
--
-- Numbered 0090: the numbers between 0068 and it are kept for work already planned.
--
-- Both columns are nullable without a default: no table rewrite, and a maturad from before this migration never names
-- them, so it keeps working beside this schema during a rolling upgrade. A user message without an origin (written
-- before, or by such a maturad) does not count as typed.
ALTER TABLE assistant_message ADD COLUMN origin text
    CHECK (origin IS NULL OR (origin IN ('typed', 'choice') AND role = 'user'));
ALTER TABLE assistant_message ADD COLUMN choices_sealed bytea CHECK (choices_sealed IS NULL OR role = 'assistant');
