DROP STATISTICS IF EXISTS sales_by_region_dropped;

DROP STATISTICS IF EXISTS sales_by_region_kinds;

DROP MATERIALIZED VIEW sales_retired RESTRICT;

CREATE MATERIALIZED VIEW IF NOT EXISTS sales_largest AS
 SELECT region,
    max(amount) AS largest
   FROM sales
  GROUP BY region;

CREATE STATISTICS IF NOT EXISTS sales_largest_stats ON region, largest FROM sales_largest;

DROP MATERIALIZED VIEW IF EXISTS sales_by_city_top RESTRICT;

DROP MATERIALIZED VIEW sales_by_city RESTRICT;

CREATE MATERIALIZED VIEW IF NOT EXISTS sales_by_city AS
 SELECT city,
    sum(amount) AS amount_sum,
    count(*) AS orders
   FROM sales
  GROUP BY city;

CREATE STATISTICS IF NOT EXISTS sales_by_city_stats ON city, amount_sum FROM sales_by_city;

ALTER STATISTICS sales_by_city_stats SET STATISTICS 250;

COMMENT ON STATISTICS sales_by_city_stats IS 'kept across the rebuild';

CREATE STATISTICS IF NOT EXISTS sales_by_region_added (mcv) ON region, lower(city) FROM sales_by_region;

CREATE STATISTICS IF NOT EXISTS sales_by_region_kinds (ndistinct, dependencies) ON region, orders FROM sales_by_region;

ALTER STATISTICS sales_by_region_target SET STATISTICS 300;

COMMENT ON STATISTICS sales_by_region_target IS 'more samples';

CREATE MATERIALIZED VIEW IF NOT EXISTS sales_by_city_top AS
 SELECT city,
    amount_sum
   FROM sales_by_city
  WHERE amount_sum > 1000::numeric;

CREATE STATISTICS IF NOT EXISTS sales_by_city_top_stats ON city, amount_sum FROM sales_by_city_top;
