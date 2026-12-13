CREATE TABLE orders (amount numeric(12,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW b_bridge AS SELECT amount FROM a_totals;
CREATE VIEW report AS SELECT amount, 1 AS extra FROM b_bridge;
CREATE FUNCTION add_extra(state numeric, v numeric) RETURNS numeric
LANGUAGE sql
BEGIN ATOMIC
  SELECT state + v + max(r.extra) FROM report r, a_totals t;
END;
CREATE AGGREGATE sum_extra(numeric) (SFUNC = add_extra, STYPE = numeric, INITCOND = '0');
CREATE FUNCTION total_extra() RETURNS numeric
LANGUAGE sql
BEGIN ATOMIC
  SELECT sum_extra(t.amount) FROM a_totals t;
END;
