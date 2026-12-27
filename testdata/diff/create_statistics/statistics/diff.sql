DROP STATISTICS IF EXISTS orders_dropped;

DROP STATISTICS IF EXISTS orders_kinds;

DROP STATISTICS IF EXISTS orders_legacy;

DROP STATISTICS IF EXISTS orders_targets;

DROP STATISTICS IF EXISTS orders_total;

CREATE TABLE IF NOT EXISTS shipments (
    id integer,
    origin text,
    destination text
);

CREATE STATISTICS IF NOT EXISTS shipments_route (dependencies, mcv) ON origin, destination FROM shipments;

ALTER STATISTICS shipments_route SET STATISTICS 1000;

COMMENT ON STATISTICS shipments_route IS 'origin and destination are correlated';

ALTER TABLE orders DROP COLUMN legacy_code;

ALTER TABLE orders DROP COLUMN total;

ALTER TABLE orders ADD COLUMN total numeric GENERATED ALWAYS AS ((amount * (2)::numeric)) STORED;

CREATE STATISTICS IF NOT EXISTS orders_city_length ON length(city) FROM orders;

CREATE STATISTICS IF NOT EXISTS orders_expressions (dependencies) ON lower(city), (zip || region) FROM orders;

CREATE STATISTICS IF NOT EXISTS orders_kinds (ndistinct, mcv) ON city, region FROM orders;

CREATE STATISTICS IF NOT EXISTS orders_targets ON city, region FROM orders;

CREATE STATISTICS IF NOT EXISTS orders_total ON amount, total FROM orders;

COMMENT ON STATISTICS orders_comment_added IS 'added comment';

COMMENT ON STATISTICS orders_comment_changed IS 'new comment';

COMMENT ON STATISTICS orders_comment_removed IS NULL;

ALTER STATISTICS orders_target_reset SET STATISTICS -1;

ALTER STATISTICS orders_target_set SET STATISTICS 500;
