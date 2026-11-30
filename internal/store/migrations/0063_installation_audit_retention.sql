-- SPDX-License-Identifier: Apache-2.0
-- Retention for the installation's own audit chain (tenant_id NULL), set by MATURA_INSTALLATION_AUDIT_RETENTION
-- (docs/spec/02-technical-specification.md §14.4). Unset, the chain is kept for ever, as before. The tenant function,
-- matura_audit_purge, keeps refusing the installation chain: this one is separate, so that a tenant transaction
-- can never reach it.

-- The owner's DELETE policy covered tenant chains only. The functions below decide what may go; the runtime role
-- still has no DELETE on audit_event.
ALTER POLICY audit_retention_purge ON audit_event USING (true);

-- Deletes the longest prefix of the installation chain older than p_days (at least 400), at most p_limit events at a
-- time, and moves the chain's anchor to the last one deleted. Operator scope only.
CREATE FUNCTION matura_audit_purge_installation(p_days integer, p_limit integer)
RETURNS TABLE (purged bigint, anchor_seq bigint, anchor_hash bytea)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    v_chain  constant uuid := '00000000-0000-0000-0000-000000000000';
    v_head   bigint;
    v_anchor bigint;
    v_first  bigint;
    v_upto   bigint;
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
    -- only a prefix: stop before the first event still inside the retention period
    SELECT min(e.seq) INTO v_first FROM audit_event e
        WHERE e.tenant_id IS NULL AND e.time >= now() - make_interval(days => p_days);
    v_upto := least(coalesce(v_first - 1, v_head), v_anchor + p_limit);
    SELECT e.hash INTO v_hash FROM audit_event e WHERE e.tenant_id IS NULL AND e.seq = v_upto;
    IF v_hash IS NULL THEN  -- nothing older than the retention period is left
        RETURN QUERY SELECT 0::bigint, NULL::bigint, NULL::bytea;
        RETURN;
    END IF;
    DELETE FROM audit_event e WHERE e.tenant_id IS NULL AND e.seq <= v_upto;
    GET DIAGNOSTICS v_n = ROW_COUNT;
    UPDATE audit_chain c SET anchor_seq = v_upto, anchor_hash = v_hash WHERE c.chain = v_chain;
    RETURN QUERY SELECT v_n, v_upto, v_hash;
END $$;
REVOKE ALL ON FUNCTION matura_audit_purge_installation(integer, integer) FROM PUBLIC;
