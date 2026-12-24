-- SPDX-License-Identifier: Apache-2.0
-- Audit retention reads what it deletes and one event more, not everything that is kept.
--
-- The hourly run asks for every organisation's chain. Both functions (0022, 0063) keep their signatures, their checks
-- and their results; what changes is how they find events: from the oldest one onwards by id, on the index
-- audit_event_tenant. A chain's events have ids in the order of their seq, since the writer holds the chain's head row
-- when it takes both (store/audit.go). seq still decides what goes. The index on the chain and seq cannot serve these
-- statements: they run under row-level security, where Postgres takes coalesce() in a condition for one that may leak.
-- The conditions and orders name (tenant_id, id) together so that only that index fits them: given tenant_id = and an
-- id, Postgres may walk the primary key instead, over every other organisation's older events.
-- An earlier maturad calls the functions as before.

CREATE OR REPLACE FUNCTION matura_audit_purge(p_tenant uuid) RETURNS TABLE (purged bigint, anchor_seq bigint, anchor_hash bytea)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    v_days  integer;
    v_hold  boolean;
    v_head  bigint;
    v_first bigint;
    v_next  bigint;  -- the id of v_first's event
    v_upto  bigint;
    v_last  bigint;  -- the id of v_upto's event
    v_hash  bytea;
    v_n     bigint;
BEGIN
    IF p_tenant IS NULL OR p_tenant IS DISTINCT FROM matura_current_tenant() THEN
        RAISE EXCEPTION 'matura_audit_purge: the tenant must be the transaction''s tenant' USING ERRCODE = '42501';
    END IF;
    SELECT r.retention_days, r.legal_hold INTO v_days, v_hold FROM audit_retention r WHERE r.tenant_id = p_tenant;
    v_days := coalesce(v_days, 400);
    -- a tenant with AI agents keeps at least six months (EU AI Act Art. 26(6), §20.6)
    IF EXISTS (SELECT 1 FROM agent a WHERE a.tenant_id = p_tenant AND a.status <> 'deleted') THEN
        v_days := greatest(v_days, 183);
    END IF;
    IF coalesce(v_hold, false) THEN
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    SELECT c.seq INTO v_head FROM audit_chain c WHERE c.chain = p_tenant FOR UPDATE;
    IF v_head IS NULL THEN
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    IF (SELECT e.time FROM audit_event e
        WHERE (e.tenant_id, e.id) >= (p_tenant, 0) AND (e.tenant_id, e.id) <= (p_tenant, 9223372036854775807)
        ORDER BY e.tenant_id, e.id LIMIT 1) >= now() - make_interval(days => v_days) THEN
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;  -- the usual case: the oldest event is not due
        RETURN;
    END IF;
    -- only a prefix: stop before the first event still inside the retention period
    SELECT e.seq, e.id INTO v_first, v_next FROM audit_event e
        WHERE (e.tenant_id, e.id) >= (p_tenant, 0) AND (e.tenant_id, e.id) <= (p_tenant, 9223372036854775807)
          AND e.time >= now() - make_interval(days => v_days)
        ORDER BY e.tenant_id, e.id LIMIT 1;
    v_upto := coalesce(v_first - 1, v_head);
    SELECT e.hash, e.id INTO v_hash, v_last FROM audit_event e
        WHERE (e.tenant_id, e.id) >= (p_tenant, 0)
          AND (e.tenant_id, e.id) < (p_tenant, coalesce(v_next, 9223372036854775807)) AND e.seq = v_upto
        ORDER BY e.tenant_id, e.id LIMIT 1;
    IF v_hash IS NULL THEN  -- nothing older than the retention period is left
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    DELETE FROM audit_event e
        WHERE (e.tenant_id, e.id) >= (p_tenant, 0) AND (e.tenant_id, e.id) <= (p_tenant, v_last) AND e.seq <= v_upto;
    GET DIAGNOSTICS v_n = ROW_COUNT;
    UPDATE audit_chain c SET anchor_seq = v_upto, anchor_hash = v_hash WHERE c.chain = p_tenant;
    RETURN QUERY SELECT v_n, v_upto, v_hash;
END $$;

CREATE OR REPLACE FUNCTION matura_audit_purge_installation(p_days integer, p_limit integer)
RETURNS TABLE (purged bigint, anchor_seq bigint, anchor_hash bytea)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    v_chain  constant uuid := '00000000-0000-0000-0000-000000000000';
    v_head   bigint;
    v_anchor bigint;
    v_first  bigint;
    v_next   bigint;  -- the id of v_first's event
    v_upto   bigint;
    v_last   bigint;  -- the id of v_upto's event
    v_hash   bytea;
    v_n      bigint;
BEGIN
    IF NOT matura_is_operator() THEN
        RAISE EXCEPTION 'matura_audit_purge_installation: operator scope only' USING ERRCODE = '42501';
    END IF;
    IF p_days IS NULL OR p_days < 400 THEN
        RAISE EXCEPTION 'matura_audit_purge_installation: the installation log is kept at least 400 days'
            USING ERRCODE = '22023';
    END IF;
    IF p_limit IS NULL OR p_limit < 1 OR p_limit > 100000 THEN
        RAISE EXCEPTION 'matura_audit_purge_installation: p_limit must be from 1 to 100000' USING ERRCODE = '22023';
    END IF;
    SELECT c.seq, c.anchor_seq INTO v_head, v_anchor FROM audit_chain c WHERE c.chain = v_chain FOR UPDATE;
    IF v_head IS NULL THEN
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    IF (SELECT e.time FROM audit_event e WHERE e.tenant_id IS NULL ORDER BY e.tenant_id, e.id LIMIT 1)
        >= now() - make_interval(days => p_days) THEN  -- the usual case: the oldest event is not due
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    -- only a prefix: stop before the first event still inside the retention period. One further on than this batch
    -- reaches changes nothing, so it is not looked for
    SELECT o.seq, o.id INTO v_first, v_next
        FROM (SELECT e.tenant_id, e.seq, e.id, e.time FROM audit_event e
            WHERE e.tenant_id IS NULL ORDER BY e.tenant_id, e.id LIMIT p_limit) o
        WHERE o.time >= now() - make_interval(days => p_days)
        ORDER BY o.tenant_id, o.id LIMIT 1;
    v_upto := least(coalesce(v_first - 1, v_head), v_anchor + p_limit);
    SELECT e.hash, e.id INTO v_hash, v_last FROM audit_event e
        WHERE e.tenant_id IS NULL AND e.seq = v_upto AND e.id < coalesce(v_next, 9223372036854775807)
        ORDER BY e.tenant_id, e.id LIMIT 1;
    IF v_hash IS NULL THEN  -- nothing older than the retention period is left
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    DELETE FROM audit_event e WHERE e.tenant_id IS NULL AND e.id <= v_last AND e.seq <= v_upto;
    GET DIAGNOSTICS v_n = ROW_COUNT;
    UPDATE audit_chain c SET anchor_seq = v_upto, anchor_hash = v_hash WHERE c.chain = v_chain;
    RETURN QUERY SELECT v_n, v_upto, v_hash;
END $$;
