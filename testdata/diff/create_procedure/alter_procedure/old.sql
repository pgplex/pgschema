CREATE PROCEDURE process_payment(
    order_id integer,
    amount numeric
)
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE orders 
    SET status = 'paid', payment_amount = amount 
    WHERE id = order_id;
    
    COMMIT;
END;
$$;
COMMENT ON PROCEDURE process_payment(integer, numeric) IS 'Marks an order as paid';

-- Issue #677: removing a parameter default requires DROP + CREATE.
-- The unchanged comment must be re-emitted afterwards.
CREATE PROCEDURE log_event(message text DEFAULT '')
LANGUAGE plpgsql
SECURITY DEFINER
AS $$
BEGIN
    INSERT INTO event_log (message) VALUES (message);
END;
$$;
COMMENT ON PROCEDURE log_event(text) IS 'Appends a message to event_log';
REVOKE EXECUTE ON PROCEDURE log_event(text) FROM PUBLIC;
GRANT EXECUTE ON PROCEDURE log_event(text) TO pg_monitor;

-- Issue #793: changes to procedure settings with an unchanged body.
CREATE PROCEDURE refresh_cache()
LANGUAGE plpgsql
SET work_mem = '4MB'
AS $$
BEGIN
    NULL;
END;
$$;

CREATE PROCEDURE run_job()
LANGUAGE plpgsql
SECURITY DEFINER
AS $$
BEGIN
    NULL;
END;
$$;
REVOKE EXECUTE ON PROCEDURE run_job() FROM PUBLIC;

-- A body edit must preserve the revoked EXECUTE privilege.
CREATE PROCEDURE restricted_job()
LANGUAGE sql
SECURITY DEFINER
AS $$
    SELECT 1;
$$;
REVOKE EXECUTE ON PROCEDURE restricted_job() FROM PUBLIC;
