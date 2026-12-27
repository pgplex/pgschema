CREATE FUNCTION normalize_zip(zip text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT upper(btrim(zip)) $$;

CREATE TABLE orders (
    id integer,
    city text,
    zip text,
    region text,
    status text,
    amount numeric,
    total numeric GENERATED ALWAYS AS (amount * 2) STORED
);

CREATE STATISTICS orders_kept ON city, normalize_zip(zip) FROM orders;
CREATE STATISTICS orders_kinds (ndistinct, mcv) ON city, region FROM orders;
CREATE STATISTICS orders_targets ON city, region FROM orders;
CREATE STATISTICS orders_target_set ON zip, region FROM orders;
ALTER STATISTICS orders_target_set SET STATISTICS 500;
CREATE STATISTICS orders_target_reset ON region, status FROM orders;
CREATE STATISTICS orders_total ON amount, total FROM orders;
CREATE STATISTICS orders_comment_added ON id, city FROM orders;
COMMENT ON STATISTICS orders_comment_added IS 'added comment';
CREATE STATISTICS orders_comment_changed ON id, zip FROM orders;
COMMENT ON STATISTICS orders_comment_changed IS 'new comment';
CREATE STATISTICS orders_comment_removed ON id, region FROM orders;
CREATE STATISTICS orders_expressions (dependencies) ON lower(city), (zip || region) FROM orders;
CREATE STATISTICS orders_city_length ON (length(city)) FROM orders;

CREATE TABLE shipments (
    id integer,
    origin text,
    destination text
);

CREATE STATISTICS shipments_route (dependencies, mcv) ON origin, destination FROM shipments;
ALTER STATISTICS shipments_route SET STATISTICS 1000;
COMMENT ON STATISTICS shipments_route IS 'origin and destination are correlated';
