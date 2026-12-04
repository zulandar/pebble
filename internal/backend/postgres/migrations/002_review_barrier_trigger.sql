-- 002_review_barrier_trigger.sql
-- Automatic parallel review fan-in barrier trigger.
-- Runs as SECURITY DEFINER (table owner) with locked search_path = pg_catalog, public so
-- lower-privileged roles (svc-qa, svc-security, svc-builder) cannot hijack execution via
-- pg_temp shadowing and never need UPDATE privileges on issues.
-- Strictly guards against stale reviews: only fires when issues.status = 'in_review',
-- issues.active_head_sha IS NOT NULL, and NEW.head_sha = issues.active_head_sha.

CREATE OR REPLACE FUNCTION pebble_apply_review_barrier()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
    v_project_id      BIGINT;
    v_project_slug    TEXT;
    v_issue_key       TEXT;
    v_issue_status    TEXT;
    v_active_head_sha TEXT;
    v_required        TEXT[];
    v_missing_cnt     INT;
    v_reject_cnt      INT;
    v_new_status      TEXT;
BEGIN
    IF NEW.verdict = 'comment' THEN
        RETURN NEW;
    END IF;

    SELECT i.project_id, p.slug, i.issue_key, i.status, i.active_head_sha, p.required_reviewers
    INTO v_project_id, v_project_slug, v_issue_key, v_issue_status, v_active_head_sha, v_required
    FROM public.issues i
    JOIN public.projects p ON p.id = i.project_id
    WHERE i.id = NEW.issue_id
    FOR UPDATE OF i;

    -- Stale-SHA & state guard: late reviews from prior turns/SHAs must never clobber current issue state.
    IF v_issue_status IS NULL
       OR v_issue_status <> 'in_review'
       OR v_active_head_sha IS NULL
       OR v_active_head_sha = ''
       OR NEW.head_sha IS NULL
       OR NEW.head_sha <> v_active_head_sha THEN
        RETURN NEW;
    END IF;

    IF v_required IS NULL OR cardinality(v_required) = 0 THEN
        RETURN NEW;
    END IF;

    SELECT COUNT(*)
    INTO v_missing_cnt
    FROM unnest(v_required) AS req(role_name)
    WHERE NOT EXISTS (
        SELECT 1
        FROM public.issue_reviews r
        WHERE r.issue_id = NEW.issue_id
          AND r.turn_number = NEW.turn_number
          AND r.head_sha = NEW.head_sha
          AND r.reviewer_role = req.role_name
          AND r.verdict IN ('approved', 'changes_requested')
    );

    IF v_missing_cnt > 0 THEN
        RETURN NEW;
    END IF;

    SELECT COUNT(*)
    INTO v_reject_cnt
    FROM public.issue_reviews r
    WHERE r.issue_id = NEW.issue_id
      AND r.turn_number = NEW.turn_number
      AND r.head_sha = NEW.head_sha
      AND r.reviewer_role = ANY(v_required)
      AND r.verdict = 'changes_requested';

    IF v_reject_cnt > 0 THEN
        v_new_status := 'changes_requested';
    ELSE
        v_new_status := 'approved';
    END IF;

    UPDATE public.issues
    SET status = v_new_status,
        updated_at = NOW()
    WHERE id = NEW.issue_id;

    PERFORM pg_catalog.pg_notify(
        'pebble_events',
        pg_catalog.json_build_object(
            'type', 'review.barrier_complete',
            'project', v_project_slug,
            'issue_key', v_issue_key,
            'status', v_new_status,
            'turn_number', NEW.turn_number,
            'head_sha', NEW.head_sha,
            'verdict', v_new_status,
            'timestamp', pg_catalog.to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
        )::text
    );

    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS trg_pebble_review_barrier ON public.issue_reviews;
CREATE TRIGGER trg_pebble_review_barrier
    AFTER INSERT OR UPDATE OF verdict ON public.issue_reviews
    FOR EACH ROW
    EXECUTE FUNCTION public.pebble_apply_review_barrier();
