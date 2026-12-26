CREATE TABLE sales (id integer, city text, region text, amount numeric);

CREATE MATERIALIZED VIEW sales_by_region AS
    SELECT city, region, count(*) AS orders FROM sales GROUP BY city, region;
CREATE STATISTICS sales_by_region_kept ON city, region FROM sales_by_region;
CREATE STATISTICS sales_by_region_kinds (ndistinct, dependencies) ON region, orders FROM sales_by_region;
CREATE STATISTICS sales_by_region_target ON city, region, orders FROM sales_by_region;
ALTER STATISTICS sales_by_region_target SET STATISTICS 300;
COMMENT ON STATISTICS sales_by_region_target IS 'more samples';
CREATE STATISTICS sales_by_region_added (mcv) ON lower(city), region FROM sales_by_region;

CREATE MATERIALIZED VIEW sales_by_city AS
    SELECT city, sum(amount) AS amount_sum, count(*) AS orders FROM sales GROUP BY city;
CREATE STATISTICS sales_by_city_stats ON city, amount_sum FROM sales_by_city;
ALTER STATISTICS sales_by_city_stats SET STATISTICS 250;
COMMENT ON STATISTICS sales_by_city_stats IS 'kept across the rebuild';

CREATE MATERIALIZED VIEW sales_by_city_top AS
    SELECT city, amount_sum FROM sales_by_city WHERE amount_sum > 1000;
CREATE STATISTICS sales_by_city_top_stats ON city, amount_sum FROM sales_by_city_top;

CREATE MATERIALIZED VIEW sales_largest AS
    SELECT region, max(amount) AS largest FROM sales GROUP BY region;
CREATE STATISTICS sales_largest_stats ON region, largest FROM sales_largest;
