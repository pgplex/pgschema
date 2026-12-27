CREATE FUNCTION normalize_zip(zip text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT upper(btrim(zip)) $$;

CREATE TABLE orders (
    id integer,
    city text,
    zip text,
    region text,
    status text,
    legacy_code text,
    amount numeric,
    total numeric
);

CREATE STATISTICS orders_kept ON city, normalize_zip(zip) FROM orders;
CREATE STATISTICS orders_dropped ON city, status FROM orders;
CREATE STATISTICS orders_kinds (ndistinct) ON city, region FROM orders;
CREATE STATISTICS orders_targets ON city, zip FROM orders;
CREATE STATISTICS orders_target_set ON zip, region FROM orders;
CREATE STATISTICS orders_target_reset ON region, status FROM orders;
ALTER STATISTICS orders_target_reset SET STATISTICS 200;
CREATE STATISTICS orders_legacy ON legacy_code, status FROM orders;
CREATE STATISTICS orders_total ON amount, total FROM orders;
CREATE STATISTICS orders_comment_added ON id, city FROM orders;
CREATE STATISTICS orders_comment_changed ON id, zip FROM orders;
COMMENT ON STATISTICS orders_comment_changed IS 'old comment';
CREATE STATISTICS orders_comment_removed ON id, region FROM orders;
COMMENT ON STATISTICS orders_comment_removed IS 'to remove';
