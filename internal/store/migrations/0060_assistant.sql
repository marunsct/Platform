-- SPDX-License-Identifier: Apache-2.0
-- The in-product assistant (docs/review/2026-11-29-assistant.md §5.3, §7, §8.2, §9, §11.4, §12.2): the installation's
-- model configuration, conversations, their messages, pending actions, usage counters and the per-person turn lease,
-- the "via" mark on audit events and an organisation's own on/off setting.
--
-- Nothing is dropped or rewritten: the two new columns on existing tables are nullable without a default (no table
-- rewrite), and a maturad from before this migration never names the new tables or columns, so it keeps working
-- beside this schema during a rolling upgrade. Audit events it writes have no via, as before.

-- The installation's model configuration (§11.4): one row, set on Installation › Assistant. The API key is sealed with
-- the installation's key ring under the associated data 'assistant_settings:api_key:' || key_origin, never under a
-- tenant key; keys:rewrap re-seals it. Operator scope only: nobody else reads it, not even what is public of it.
CREATE TABLE assistant_settings (
    id                smallint PRIMARY KEY CHECK (id = 1),
    enabled           boolean NOT NULL DEFAULT false,
    provider          text NOT NULL DEFAULT '',
    base_url          text NOT NULL DEFAULT '' CHECK (length(base_url) <= 2048),
    model             text NOT NULL DEFAULT '' CHECK (length(model) <= 200),
    effort            text NOT NULL DEFAULT '',
    label             text NOT NULL DEFAULT '' CHECK (length(label) <= 300),
    level             text NOT NULL DEFAULT '' CHECK (level IN ('', 'answers', 'read', 'all')),
    tenant_default    text NOT NULL DEFAULT '' CHECK (tenant_default IN ('', 'on', 'off')),
    max_output_tokens integer NOT NULL DEFAULT 0 CHECK (max_output_tokens BETWEEN 0 AND 128000),
    refusal_fallback  boolean,
    key_sealed        bytea,
    key_fingerprint   text,
    key_origin        text,
    key_set_at        timestamptz,
    updated_at        timestamptz,
    updated_by        uuid,
    version           integer NOT NULL DEFAULT 0,
    CHECK ((key_sealed IS NULL) = (key_origin IS NULL))
);
INSERT INTO assistant_settings (id) VALUES (1);
ALTER TABLE assistant_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON assistant_settings USING (matura_is_operator()) WITH CHECK (matura_is_operator());

-- A conversation belongs to one person in one organisation (§7). Its title is sealed with the organisation's key, as
-- message content is. Row-level security adds the person to the usual tenant rule, so that even a bug in a query
-- cannot show one member another's conversation; maturad's own work (retention, purge, erasure) runs in operator
-- scope.
CREATE TABLE assistant_conversation (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenant(id),
    user_id      uuid NOT NULL REFERENCES app_user(id),
    title_sealed bytea,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    UNIQUE (tenant_id, id)
);
CREATE INDEX assistant_conversation_user ON assistant_conversation (tenant_id, user_id, updated_at DESC);
CREATE INDEX assistant_conversation_expiry ON assistant_conversation (expires_at);

-- role: user (what the person typed), assistant (the model's answer), tool (a compact summary of what a tool did, no
-- tenant data, so that the next turn knows what happened), outcome (a confirmed action's redacted result).
CREATE TABLE assistant_message (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL,
    user_id         uuid NOT NULL,
    conversation_id uuid NOT NULL,
    seq             integer NOT NULL CHECK (seq > 0),
    role            text NOT NULL CHECK (role IN ('user', 'assistant', 'tool', 'outcome')),
    content_sealed  bytea NOT NULL,
    citations       jsonb NOT NULL DEFAULT '[]',
    model           text NOT NULL DEFAULT '',
    input_tokens    integer NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens   integer NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    tainted         boolean NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES assistant_conversation (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (conversation_id, seq)
);
CREATE INDEX assistant_message_tenant ON assistant_message (tenant_id);

-- A change the assistant proposed, waiting for the person's confirmation (§5.3). The exact request is stored: method,
-- path and body, the body sealed with the organisation's key, and the SHA-256 of all three, which the confirmation
-- checks. The card (what the person is shown, written by the server from the stored call) is sealed too, since it
-- names people. Going from proposed to executing is one conditional update, which makes confirming single-use.
CREATE TABLE assistant_action (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL,
    user_id         uuid NOT NULL,
    conversation_id uuid NOT NULL,
    turn_seq        integer NOT NULL,
    operation_id    text NOT NULL,
    class           text NOT NULL CHECK (class IN ('change', 'sensitive')),
    method          text NOT NULL CHECK (method IN ('POST', 'PUT', 'PATCH', 'DELETE')),
    path            text NOT NULL CHECK (path LIKE '/v1/%'),
    body_sealed     bytea,
    call_sha256     bytea NOT NULL,
    card_sealed     bytea NOT NULL,
    confirm_word    text NOT NULL DEFAULT '',
    tainted         boolean NOT NULL DEFAULT false,
    state           text NOT NULL DEFAULT 'proposed'
                    CHECK (state IN ('proposed', 'executing', 'done', 'failed', 'cancelled', 'expired', 'refused')),
    expires_at      timestamptz NOT NULL,
    result_status   integer,
    request_id      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    decided_at      timestamptz,
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES assistant_conversation (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX assistant_action_conversation ON assistant_action (conversation_id, created_at);
CREATE INDEX assistant_action_tenant ON assistant_action (tenant_id);

-- Usage per person and day (§9, §10): turns, tool calls and tokens, for the limits and the operator's page. Counters
-- are updated atomically, so they hold across replicas.
CREATE TABLE assistant_usage (
    tenant_id     uuid NOT NULL REFERENCES tenant(id),
    user_id       uuid NOT NULL,
    day           date NOT NULL,
    turns         integer NOT NULL DEFAULT 0,
    tool_calls    integer NOT NULL DEFAULT 0,
    input_tokens  bigint NOT NULL DEFAULT 0,
    output_tokens bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, user_id, day)
);
CREATE INDEX assistant_usage_day ON assistant_usage (day);

-- One turn at a time per person and organisation (§10), across replicas. A lease that is not released (a replica
-- that stopped mid-turn) runs out by itself.
CREATE TABLE assistant_turn_lease (
    tenant_id       uuid NOT NULL REFERENCES tenant(id),
    user_id         uuid NOT NULL,
    conversation_id uuid NOT NULL,
    token           uuid NOT NULL,
    until           timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, user_id)
);

ALTER TABLE assistant_conversation ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_conversation FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assistant_conversation
    USING ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator())
    WITH CHECK ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator());
ALTER TABLE assistant_message ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_message FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assistant_message
    USING ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator())
    WITH CHECK ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator());
ALTER TABLE assistant_action ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_action FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assistant_action
    USING ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator())
    WITH CHECK ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator());
-- usage is summed for the organisation's monthly limit, so it is the organisation's, not only the person's
ALTER TABLE assistant_usage ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_usage FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assistant_usage
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());
ALTER TABLE assistant_turn_lease ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_turn_lease FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assistant_turn_lease
    USING ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator())
    WITH CHECK ((tenant_id = matura_current_tenant() AND user_id = matura_current_user()) OR matura_is_operator());

-- A change made through the assistant is the same API call as from the portal; its audit event gains
-- {"kind": "assistant", "conversation": "<id>", "action": "<id>"} (§9). The hash covers it only when set, so events
-- written before, and by older replicas, hash and verify as before.
ALTER TABLE audit_event ADD COLUMN via jsonb;

-- An organisation's own setting: true on, false off, null the installation's default (§8.2, owner decision A2).
ALTER TABLE tenant ADD COLUMN assistant boolean;
